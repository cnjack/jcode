package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	internalagent "github.com/cnjack/jcode/internal/agent"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/handler"
	"github.com/cnjack/jcode/internal/hooks"
	internalmodel "github.com/cnjack/jcode/internal/model"
	"github.com/cnjack/jcode/internal/model/responsemeta"
	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/telemetry"
	"github.com/cnjack/jcode/internal/toolpolicy"
	"github.com/cnjack/jcode/internal/tools"
	"github.com/cnjack/jcode/internal/usage"
)

// RunResult is the agent-generated, persistable output of one user turn.
// Response preserves the flattened assistant text used by UI-only consumers,
// while Messages carries the structured assistant/tool transcript that must be
// appended to live conversation history for the next turn. Err reports an
// interrupted or failed turn so callers do not treat a partial response as a
// completed artifact such as an approval-ready plan. Internal continuation
// prompts are deliberately excluded from Messages, matching the session
// transcript reconstructed after a restart.
type RunResult struct {
	// Checkpoint replaces the input prefix only after a successful commit.
	Checkpoint []adk.Message
	Response   string
	Messages   []adk.Message
	Err        error
}

// AppendTo synchronizes the exact state used by the model with each transport.
func (r RunResult) AppendTo(history []adk.Message) []adk.Message {
	if r.Checkpoint != nil {
		history = r.Checkpoint
	}
	return append(history, r.Messages...)
}

// Run executes the agent for a single turn, wrapping the response with a
// Langfuse trace when a tracer is present, enforcing todo-completion guards,
// and sending token-usage updates to the handler when done.
func Run(
	ctx context.Context,
	ag *adk.ChatModelAgent,
	messages []adk.Message,
	h handler.AgentEventHandler,
	rec *session.Recorder,
	todoStore *tools.TodoStore,
	goalStore *tools.GoalStore,
	tracer *telemetry.LangfuseTracer,
	tokenUsage *internalmodel.TokenUsage,
) (result RunResult) {
	ctx, stopTurn := tools.WithTakeoverStop(ctx)
	defer stopTurn()
	ctx = toolpolicy.WithRunID(ctx, nextRunID(rec))
	if rec != nil {
		if id := rec.UUID(); id != "" {
			ledger := rec.UsageLedgerFor(id)
			if ledger == nil {
				return RunResult{Err: fmt.Errorf("start run: session changed while preparing model usage")}
			}
			ctx = internalmodel.WithProviderSessionID(ctx, id)
			ctx = usage.WithLedger(ctx, ledger, toolpolicy.RunIDFromContext(ctx), goalStore.BindTokenRecorder)
		}
	}
	if tracer != nil {
		ctx = tracer.WithNewTrace(ctx, "coding_agent", messages)
		defer func() {
			tracer.EndTrace(ctx, result.Response)
		}()
	}
	if rec != nil {
		ctx = internalagent.WithToolObservationSink(ctx, func(observation internalagent.ToolObservation) {
			rec.RecordToolObservation(session.ToolObservation{
				Kind:                 string(observation.Kind),
				ModelRequestSeq:      observation.ModelRequestSeq,
				VisibleNames:         observation.VisibleNames,
				VisibleCount:         observation.VisibleCount,
				SchemaBytes:          observation.SchemaBytes,
				SchemaTokensEstimate: observation.SchemaTokensEstimate,
				NewlyVisibleDeferred: observation.NewlyVisibleDeferred,
				ToolCallID:           observation.ToolCallID,
				QueryMode:            observation.QueryMode,
				QueryBytes:           observation.QueryBytes,
				TermCount:            observation.TermCount,
				RequiredTermCount:    observation.RequiredTermCount,
				MaxResults:           observation.MaxResults,
				ValidatedSelectNames: observation.ValidatedSelectNames,
				UnknownSelectCount:   observation.UnknownSelectCount,
				MatchNames:           observation.MatchNames,
				NewMatchNames:        observation.NewMatchNames,
				RepeatedQuery:        observation.RepeatedQuery,
				Redundant:            observation.Redundant,
				Success:              observation.Success,
				ToolName:             observation.ToolName,
				Reason:               observation.Reason,
			})
		})
	}
	// Per-run approval meter: the approval path (blocked inside tool execution)
	// records wait time + denied verdicts into it via ctx, and runInner's
	// result emission folds them back out (pause-during-approval + denied flag).
	ctx = withApprovalMeter(ctx, newApprovalMeter())
	if tokenUsage != nil {
		ctx = internalmodel.WithTokenTracker(ctx, tokenUsage)
	}
	// Snapshot cumulative usage so we can record this turn's delta on completion,
	// and mark the per-turn baseline so the budget middleware measures THIS turn.
	var startSnap internalmodel.TokenUsageDetail
	if tokenUsage != nil {
		startSnap = tokenUsage.GetFull()
		tokenUsage.BeginTurn()
	}
	// Persist this turn's token delta on EVERY exit path — success, user
	// cancellation, or a model error — so a turn that already made billable calls
	// before stopping is not dropped from the usage log. recordUsageTurn is
	// nil-tracker and zero-delta guarded, so a no-op turn records nothing.
	turnModel, _ := ctx.Value(turnModelKey{}).(config.ModelRef)
	if !usage.HasLedger(ctx) {
		defer recordUsageTurn(tokenUsage, startSnap, rec, turnModel.Model)
	}
	// Resolve the context limit once (config + registry lookup) and reuse it for
	// every live update below.
	ctxLimit := modelContextLimit(turnModel)
	// Real-time token display: push a fresh snapshot after every LLM call (not
	// just at turn end) so the UI's context indicator ticks up live during a run.
	if tokenUsage != nil {
		ctx = internalmodel.WithUsageNotifier(ctx, func() {
			h.OnTokenUpdate(buildTokenUsage(tokenUsage, ctxLimit))
		})
	}
	modelRetryObserver := internalmodel.NewRetryObserver(func(event internalmodel.RetryBackoffEvent) {
		handler.EmitModelRetry(h, handler.ModelRetryEvent{
			Status: handler.ModelRetryWaiting, Attempt: event.Attempt,
			MaxAttempts: event.MaxAttempts, RetryIn: event.Delay,
		})
	})
	ctx = internalmodel.WithRetryObserver(ctx, modelRetryObserver)
	defer modelRetryObserver.Clear()
	h.OnAgentStart()

	// Continuations need the exact structured output of the previous lap, but
	// must not mutate the caller's backing slice while assembling that context.
	runMessages := append([]adk.Message(nil), messages...)
	ctx, view := internalagent.WithTurnHistory(ctx, runMessages, rec)
	lap, done := runInner(ctx, ag, runMessages, h, rec)
	result.Checkpoint = view.Replacement(true)
	if result.Checkpoint != nil {
		runMessages = append([]adk.Message(nil), result.Checkpoint...)
	}
	result.Response = lap.Response
	result.Messages = append(result.Messages, lap.Messages...)
	result.Err = lap.Err
	if done {
		// runInner already signaled completion (cancellation or a real error).
		return result
	}
	runMessages = append(runMessages, lap.Messages...)

	// Unified continuation pipeline. Three mechanisms can keep the agent going
	// after it stops calling tools — incomplete-todo guard, active-goal guard, and
	// a user-configured Stop hook. They share ONE loop, ONE umbrella budget, and
	// ONE cancellation check so they can't compound into an unbounded run or
	// silently bypass each other. Precedence: todo → goal → Stop hook. The Stop
	// hook only fires once the internal guards are quiet (the agent would truly
	// stop), and carries stop_hook_active so a script can stop forcing laps.
	const (
		maxTodoRetries = 3 // sub-cap so incomplete todos can't hog the budget
		// Umbrella budget shared by todo/goal/Stop. Sized as the goal's original
		// 25 plus the todo sub-cap of 3, so merging the loops does not shrink the
		// goal's effective continuation budget.
		maxContinuations = 25 + maxTodoRetries
	)
	disp := hooks.DispatcherFromContext(ctx)
	todoUsed := 0
	stopHookActive := false
continuationLoop:
	for i := 0; i < maxContinuations; i++ {
		// User cancellation is a one-vote veto over every continuation mechanism.
		select {
		case <-ctx.Done():
			config.Logger().Printf("[runner] continuation cancelled")
			result.Err = turnStopReason(ctx)
			h.OnAgentDone(result.Err)
			return result
		default:
		}

		todoIncomplete := todoStore != nil && todoStore.HasIncomplete()
		goalPrompt := ""
		if goalStore != nil && goalStore.IsActive() {
			goalPrompt = goalStore.ContinuationPrompt()
		}
		goalActive := goalPrompt != ""

		// Only consult the Stop hook when the internal guards are quiet, so it sees
		// the true end of the turn rather than a half-finished state.
		todoWantsMore := todoIncomplete && todoUsed < maxTodoRetries
		var stopBlock bool
		var stopReason string
		if !todoWantsMore && !goalActive && disp.Configured(hooks.Stop) {
			dec := disp.Fire(ctx, hooks.Stop, hooks.Payload{StopHookActive: stopHookActive})
			stopBlock = dec.Block
			stopReason = dec.Reason
		}

		var reason, banner string
		switch continuationSource(todoIncomplete, todoUsed, maxTodoRetries, goalActive, stopBlock) {
		case "todo":
			reason = todoStore.IncompleteSummary()
			banner = "\n⚠️ Incomplete todos detected, continuing...\n"
			todoUsed++
		case "goal":
			reason = goalPrompt
			banner = "\n🎯 Goal active — continuing toward objective...\n"
		case "stop":
			reason = stopReason
			if reason == "" {
				reason = "A Stop hook requested that you keep working before finishing."
			}
			banner = "\n🛑 Stop hook active — continuing...\n"
			stopHookActive = true
		default:
			break continuationLoop // nothing wants to continue → truly done
		}

		h.OnAgentText(banner)
		// Continuation prompts are internal control messages. They are included in
		// the next lap's context, but not returned as user-visible turn history or
		// persisted as user messages in the session transcript.
		runMessages = append(runMessages, schema.UserMessage(reason))
		extra, done := runInner(ctx, ag, runMessages, h, rec)
		result.Response += extra.Response
		result.Messages = append(result.Messages, extra.Messages...)
		result.Err = extra.Err
		runMessages = append(runMessages, extra.Messages...)
		if done {
			return result
		}
	}

	// Send a final token usage update before signalling done. Prefer the
	// context-local tracker (per-agent) and fall back to the passed-in one.
	tracker := tokenUsage
	if local := internalmodel.TokenTrackerFromContext(ctx); local != nil {
		tracker = local
	}
	h.OnTokenUpdate(buildTokenUsage(tracker, ctxLimit))

	// This turn's token delta is persisted by the deferred recordUsageTurn, which
	// also covers the early-return (cancel/error) paths above.
	result.Err = completionChecks(ctx, disp, h, rec)
	h.OnAgentDone(result.Err)
	return result
}

var runSeq atomic.Int64
var runEpoch = time.Now().UnixMilli()

func nextRunID(rec *session.Recorder) string {
	sessionID := "ephemeral"
	if rec != nil && rec.UUID() != "" {
		sessionID = rec.UUID()
	}
	return fmt.Sprintf("%s:r%d-%d", sessionID, runEpoch, runSeq.Add(1))
}

// continuationSource picks which mechanism drives the next continuation lap,
// encoding the precedence todo → goal → Stop hook and the todo sub-cap. It is a
// pure function so the precedence and bounding are unit-testable without a live
// agent. Returns "" when nothing should continue (the turn is truly done).
func continuationSource(todoIncomplete bool, todoUsed, todoCap int, goalActive, stopBlock bool) string {
	if todoIncomplete && todoUsed < todoCap {
		return "todo"
	}
	if goalActive {
		return "goal"
	}
	if stopBlock {
		return "stop"
	}
	return ""
}

// batchSeq issues process-wide sequence numbers for tool-call batch IDs.
// batchEpoch (process start, unix ms) is baked into every ID so batches
// recorded into the same session file across restarts can never collide.
var batchSeq atomic.Int64
var batchEpoch = time.Now().UnixMilli()

// nextBatchID returns a fresh batch ID. One assistant message = one batch.
func nextBatchID() string {
	return fmt.Sprintf("b%d-%d", batchEpoch, batchSeq.Add(1))
}

// toolMessageText returns the human/model-readable portion of a tool result.
// Enhanced tools place text next to image parts in UserInputMultiContent and
// leave Content empty; the UI and session recorder must still receive the text
// marker (for example image_ref) without ever persisting the Base64 image.
func toolMessageText(msg *schema.Message) string {
	if msg == nil {
		return ""
	}
	if msg.Content != "" {
		return msg.Content
	}
	var parts []string
	for _, part := range msg.UserInputMultiContent {
		if part.Type == schema.ChatMessagePartTypeText && part.Text != "" {
			parts = append(parts, part.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func runInner(
	ctx context.Context,
	ag *adk.ChatModelAgent,
	messages []adk.Message,
	h handler.AgentEventHandler,
	rec *session.Recorder,
) (RunResult, bool) {
	ctx, boundary := withModelBoundary(ctx)
	input := &adk.AgentInput{
		Messages:        messages,
		EnableStreaming: true,
	}

	var result RunResult
	var responseText strings.Builder
	finish := func(done bool, runErr error) (RunResult, bool) {
		result.Messages = boundary.finish(result.Messages)
		result.Response = responseText.String()
		result.Err = runErr
		return result, done
	}

	// toolStarts records when each tool call was announced so results can
	// carry a call→result latency. The event loop below is the only reader
	// and writer (single goroutine), so no locking is needed.
	type toolStart struct {
		at    time.Time
		name  string
		order int
	}
	toolStarts := make(map[string]toolStart)
	nextToolOrder := 0
	// meter carries approval wait/denied outcomes from the approval path (see
	// Run) so the emitted Duration is pure execution time and denied calls are
	// flagged. emitToolResult also owns session recording so the persisted
	// entry matches the emitted event exactly (denied + adjusted duration).
	meter := approvalMeterFrom(ctx)
	emitToolResult := func(name, output, toolCallID string, err error) error {
		ev := handler.ToolResultEvent{Name: name, Output: output, ToolCallID: toolCallID, Err: err}
		if started, ok := toolStarts[toolCallID]; ok {
			ev.Duration = time.Since(started.at)
			delete(toolStarts, toolCallID)
		}
		applyApprovalOutcome(&ev, meter)
		decorateToolResultEvent(&ev)
		h.OnToolResult(ev)
		historyOutput := output
		if rec != nil {
			var persistErr error
			artifactIDs := make([]string, 0, len(ev.Artifacts))
			for _, artifactRef := range ev.Artifacts {
				if artifactRef.ID != "" {
					artifactIDs = append(artifactIDs, artifactRef.ID)
				}
			}
			historyOutput, persistErr = rec.RecordToolResultWithDetails(
				name, output, toolCallID, ev.Err, ev.Denied, ev.Duration,
				session.ToolResultDetails{
					OperationID: ev.OperationID, Outcome: string(ev.Outcome),
					ErrorCode: ev.ErrorCode, Provider: ev.Provider, Model: ev.Model,
					ArtifactIDs: artifactIDs,
				},
			)
			if persistErr != nil {
				// ReconstructState repairs an on-disk call without a result using
				// this same placeholder. Keep live history valid and replay-equivalent,
				// but stop the turn instead of claiming the real output was durable.
				result.Messages = append(result.Messages, schema.ToolMessage(
					session.InterruptedToolOutput,
					toolCallID,
					schema.WithToolName(name),
				))
				return persistErr
			}
		}
		result.Messages = append(result.Messages, schema.ToolMessage(
			historyOutput,
			toolCallID,
			schema.WithToolName(name),
		))
		boundary.recorded(toolCallID, len(result.Messages))
		return nil
	}

	// A streaming tool event carries the call ID only in its chunks. If the
	// first receive fails, defer pairing the failure until the remaining
	// announced calls identify the only possible ID. This also handles parallel
	// same-name calls without assigning a failure to whichever map entry happens
	// to be visited first.
	pendingToolFailures := make(map[string][]error)
	matchingToolCallIDs := func(name string) []string {
		ids := make([]string, 0)
		for id, started := range toolStarts {
			if started.name == name {
				ids = append(ids, id)
			}
		}
		sort.Slice(ids, func(i, j int) bool {
			return toolStarts[ids[i]].order < toolStarts[ids[j]].order
		})
		return ids
	}
	resolvePendingToolFailures := func(name string, force bool) error {
		failures := pendingToolFailures[name]
		if len(failures) == 0 {
			return nil
		}
		ids := matchingToolCallIDs(name)
		if !force && len(ids) > len(failures) {
			return nil
		}
		count := min(len(ids), len(failures))
		var firstErr error
		for i := 0; i < count; i++ {
			if persistErr := emitToolResult(name, "", ids[i], failures[i]); persistErr != nil && firstErr == nil {
				firstErr = persistErr
			}
		}
		if count == len(failures) {
			delete(pendingToolFailures, name)
		} else {
			pendingToolFailures[name] = failures[count:]
		}
		return firstErr
	}
	// drainDanglingToolResults backfills a result for every announced tool
	// call that never produced one (user stop, fatal tool-node failure). The
	// session must never persist a tool_call without its tool_result: the next
	// resume would reconstruct a history the model API rejects ("assistant
	// message with 'tool_calls' must be followed by tool messages..."). The
	// backfill carries no error: an interrupted call is not a failed call, and
	// a non-nil Err would paint every front-end's tool row red (raw
	// "context.Canceled" text) right next to the calm stop notice.
	drainDanglingToolResults := func() error {
		var firstErr error
		names := make([]string, 0, len(pendingToolFailures))
		for name := range pendingToolFailures {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if persistErr := resolvePendingToolFailures(name, true); persistErr != nil && firstErr == nil {
				firstErr = persistErr
			}
		}

		ids := make([]string, 0, len(toolStarts))
		for id := range toolStarts {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			return toolStarts[ids[i]].order < toolStarts[ids[j]].order
		})
		for _, id := range ids {
			started := toolStarts[id]
			if persistErr := emitToolResult(started.name, session.InterruptedToolOutput, id, nil); persistErr != nil && firstErr == nil {
				firstErr = persistErr
			}
		}
		return firstErr
	}

	config.Logger().Printf("[runner] runInner start, messages=%d", len(messages))
	iterator := ag.Run(ctx, input)
	eventCount := 0
	for {
		// Check context cancellation before each iteration so user
		// interrupts and timeouts are respected promptly.
		select {
		case <-ctx.Done():
			// Cancellation (e.g. user stop): report the clean context error so
			// the TUI shows its cancel notice and the web classifies it as a
			// calm "Stopped". runInner owns this OnAgentDone (returns done=true),
			// so Run does not emit a second one.
			config.Logger().Printf("[runner] context cancelled, stopping iteration")
			runErr := turnStopReason(ctx)
			if persistErr := drainDanglingToolResults(); persistErr != nil {
				runErr = errors.Join(runErr, persistErr)
			}
			h.OnAgentDone(runErr)
			return finish(true, runErr)
		default:
		}

		event, ok := iterator.Next()
		if !ok {
			config.Logger().Printf("[runner] iterator done after %d events", eventCount)
			break
		}
		eventCount++
		if event.Err != nil {
			var willRetry *adk.WillRetryError
			if errors.As(event.Err, &willRetry) {
				config.Logger().Printf("[runner] model call will retry: %v", event.Err)
				continue
			}
			// If the run was canceled, the stream error is just fallout from the
			// cancellation (e.g. "[NodeRunError] context canceled"), not a real
			// failure — report a clean stop instead of surfacing the noise.
			if ctx.Err() != nil {
				// The stream error is just fallout from cancellation (e.g.
				// "[NodeRunError] context canceled"); report the clean context
				// error instead of the noisy wrapped one.
				config.Logger().Printf("[runner] event error during cancellation: %v", event.Err)
				runErr := turnStopReason(ctx)
				if persistErr := drainDanglingToolResults(); persistErr != nil {
					runErr = errors.Join(runErr, persistErr)
				}
				h.OnAgentDone(runErr)
				return finish(true, runErr)
			}
			// Log the provider's raw payload, hand the frontends a sentence a
			// human can act on. This is the single choke point for model errors,
			// so wrapping here fixes the display in the TUI, the web UI and ACP
			// at once — and stops the next frontend from having to remember.
			config.Logger().Printf("[runner] event error: %v", event.Err)
			runErr := wrapRunError(event.Err, "", "")
			if persistErr := drainDanglingToolResults(); persistErr != nil {
				runErr = errors.Join(runErr, persistErr)
			}
			h.OnAgentDone(runErr)
			return finish(true, runErr)
		}
		if event.Output == nil || event.Output.MessageOutput == nil {
			config.Logger().Printf("[runner] event #%d: nil output", eventCount)
			continue
		}

		mo := event.Output.MessageOutput
		config.Logger().Printf("[runner] event #%d: role=%s, streaming=%v, hasMessage=%v", eventCount, mo.Role, mo.IsStreaming, mo.Message != nil)

		if mo.Role == schema.Tool {
			toolName := mo.ToolName
			if !mo.IsStreaming && mo.Message != nil {
				output := toolMessageText(mo.Message)
				persistErr := emitToolResult(toolName, output, mo.Message.ToolCallID, nil)
				if pendingErr := resolvePendingToolFailures(toolName, false); pendingErr != nil {
					persistErr = errors.Join(persistErr, pendingErr)
				}
				if persistErr != nil {
					if drainErr := drainDanglingToolResults(); drainErr != nil {
						persistErr = errors.Join(persistErr, drainErr)
					}
					h.OnAgentDone(persistErr)
					return finish(true, persistErr)
				}
				if toolName == "todowrite" || toolName == "todoread" {
					h.OnTodoUpdate()
				}
			} else if mo.IsStreaming {
				var sb strings.Builder
				var toolErr error
				var persistErr error
				var toolCallID string
				for {
					chunk, err := mo.MessageStream.Recv()
					if err == io.EOF {
						break
					}
					if err != nil {
						toolErr = err
						if toolCallID == "" {
							pendingToolFailures[toolName] = append(pendingToolFailures[toolName], err)
						} else if writeErr := emitToolResult(toolName, "", toolCallID, err); writeErr != nil {
							persistErr = errors.Join(persistErr, writeErr)
						}
						break
					}
					if chunk != nil {
						sb.WriteString(toolMessageText(chunk))
						if toolCallID == "" && chunk.ToolCallID != "" {
							toolCallID = chunk.ToolCallID
						}
					}
				}
				if toolErr == nil {
					if writeErr := emitToolResult(toolName, sb.String(), toolCallID, nil); writeErr != nil {
						persistErr = errors.Join(persistErr, writeErr)
					}
					if toolName == "todowrite" || toolName == "todoread" {
						h.OnTodoUpdate()
					}
				}
				if pendingErr := resolvePendingToolFailures(toolName, false); pendingErr != nil {
					persistErr = errors.Join(persistErr, pendingErr)
				}
				// A tool execution error is model-visible and normally non-fatal;
				// only a recorder failure (joined above) terminates the runner. The
				// pending first-receive failure remains paired and persisted, then the
				// ADK decides whether the agent can continue.
				if persistErr != nil {
					if drainErr := drainDanglingToolResults(); drainErr != nil {
						persistErr = errors.Join(persistErr, drainErr)
					}
					h.OnAgentDone(persistErr)
					return finish(true, persistErr)
				}
			}
			continue
		}

		if mo.Role != schema.Assistant {
			continue
		}

		if mo.IsStreaming {
			var messageText strings.Builder
			var reasoningText strings.Builder
			var messageExtra map[string]any
			var streamErr error
			// Accumulate streaming tool call names, args, and IDs across chunks.
			type pendingTC struct {
				name string
				id   string
				typ  string
				args strings.Builder
			}
			pending := make(map[int]*pendingTC)
			for {
				chunk, err := mo.MessageStream.Recv()
				if err == io.EOF {
					break
				}
				if err != nil {
					streamErr = err
					break
				}
				if chunk == nil {
					continue
				}
				for _, tc := range chunk.ToolCalls {
					idx := 0
					if tc.Index != nil {
						idx = *tc.Index
					}
					if tc.Function.Name != "" {
						p := &pendingTC{name: tc.Function.Name, id: tc.ID, typ: tc.Type}
						p.args.WriteString(tc.Function.Arguments)
						pending[idx] = p
					} else if p, ok := pending[idx]; ok {
						p.args.WriteString(tc.Function.Arguments)
					}
				}
				if chunk.Content != "" {
					messageText.WriteString(chunk.Content)
					responseText.WriteString(chunk.Content)
					h.OnAgentText(chunk.Content)
				}
				if chunk.ReasoningContent != "" {
					reasoningText.WriteString(chunk.ReasoningContent)
				}
				messageExtra = mergeAssistantExtra(messageExtra, chunk.Extra)
			}
			if streamErr != nil {
				var willRetry *adk.WillRetryError
				if errors.As(streamErr, &willRetry) {
					if messageText.Len() == 0 && reasoningText.Len() == 0 && len(pending) == 0 && len(messageExtra) == 0 {
						config.Logger().Printf("[runner] model stream will retry: %v", streamErr)
						continue
					}
					// Shared retry configs reject mid-stream retries, but keep this
					// boundary defensive for custom agents: never append a fresh
					// attempt after text already emitted to append-only handlers.
					config.Logger().Printf("[runner] refusing model retry after partial stream: %v", streamErr)
					if underlying := errors.Unwrap(streamErr); underlying != nil {
						streamErr = underlying
					}
				}
				// A failed stream may contain only a prefix of tool-call arguments.
				// Preserve text already shown to the user, but never persist or
				// expose incomplete calls as executable conversation history.
				// A reasoning-only prefix is not a valid assistant turn for
				// OpenAI-compatible chat APIs (DeepSeek requires content or
				// tool_calls). It also was never shown by the handler, so retaining
				// it would only poison the next request after a user stop.
				if messageText.Len() > 0 {
					partial := &schema.Message{
						Role: schema.Assistant, Content: messageText.String(),
						ReasoningContent: reasoningText.String(), Extra: messageExtra,
					}
					if rec != nil {
						rec.RecordAssistantMessage(partial)
					}
					result.Messages = append(result.Messages, partial)
				}
				if ctx.Err() != nil {
					config.Logger().Printf("[runner] assistant stream cancelled: %v", streamErr)
					runErr := turnStopReason(ctx)
					if persistErr := drainDanglingToolResults(); persistErr != nil {
						runErr = errors.Join(runErr, persistErr)
					}
					h.OnAgentDone(runErr)
					return finish(true, runErr)
				}
				config.Logger().Printf("[runner] assistant stream error: %v", streamErr)
				runErr := wrapRunError(streamErr, "", "")
				if persistErr := drainDanglingToolResults(); persistErr != nil {
					runErr = errors.Join(runErr, persistErr)
				}
				h.OnAgentDone(runErr)
				return finish(true, runErr)
			}
			resolveModelRetry(ctx, h)
			// Notify and record accumulated tool calls in index order.
			// All tool calls from this assistant message form one batch.
			indices := make([]int, 0, len(pending))
			for idx := range pending {
				indices = append(indices, idx)
			}
			sort.Ints(indices)
			var toolCalls []schema.ToolCall
			if len(indices) > 0 {
				toolCalls = make([]schema.ToolCall, 0, len(indices))
			}
			for _, idx := range indices {
				p := pending[idx]
				toolCalls = append(toolCalls, schema.ToolCall{
					ID:       p.id,
					Type:     p.typ,
					Function: schema.FunctionCall{Name: p.name, Arguments: p.args.String()},
				})
			}
			if messageText.Len() > 0 || reasoningText.Len() > 0 || len(toolCalls) > 0 || len(messageExtra) > 0 {
				assistantMessage := &schema.Message{
					Role:             schema.Assistant,
					Content:          messageText.String(),
					ReasoningContent: reasoningText.String(),
					ToolCalls:        toolCalls,
					Extra:            messageExtra,
				}
				// Flush each complete assistant turn before its tool-call entries
				// so replay preserves interleaving. Passing ToolCalls lets the
				// recorder retain opaque reasoning for a tool-only turn while
				// rejecting standalone opaque metadata.
				if rec != nil {
					rec.RecordAssistantMessage(assistantMessage)
				}
				result.Messages = append(result.Messages, assistantMessage)
			}
			if len(indices) > 0 {
				batchID := nextBatchID()
				startedAt := time.Now()
				for i, idx := range indices {
					p := pending[idx]
					toolStarts[p.id] = toolStart{at: startedAt, name: p.name, order: nextToolOrder}
					nextToolOrder++
					event := handler.ToolCallEvent{
						Name:       p.name,
						Args:       p.args.String(),
						ToolCallID: p.id,
						BatchID:    batchID,
						BatchIndex: i,
						BatchSize:  len(indices),
						StartedAt:  startedAt,
					}
					decorateToolCallEvent(&event)
					h.OnToolCall(event)
					if rec != nil {
						rec.RecordToolCall(p.name, p.args.String(), p.id, batchID, i, len(indices))
					}
				}
			}
		} else if mo.Message != nil {
			resolveModelRetry(ctx, h)
			if mo.Message.Content != "" || mo.Message.ReasoningContent != "" || len(mo.Message.ToolCalls) > 0 || len(mo.Message.Extra) > 0 {
				var toolCalls []schema.ToolCall
				if len(mo.Message.ToolCalls) > 0 {
					toolCalls = append(toolCalls, mo.Message.ToolCalls...)
				}
				result.Messages = append(result.Messages, &schema.Message{
					Role:             schema.Assistant,
					Content:          mo.Message.Content,
					ReasoningContent: mo.Message.ReasoningContent,
					ToolCalls:        toolCalls,
					Extra:            mergeAssistantExtra(nil, mo.Message.Extra),
				})
			}
			if len(mo.Message.ToolCalls) > 0 {
				batchID := nextBatchID()
				startedAt := time.Now()
				size := len(mo.Message.ToolCalls)
				for i, tc := range mo.Message.ToolCalls {
					toolStarts[tc.ID] = toolStart{at: startedAt, name: tc.Function.Name, order: nextToolOrder}
					nextToolOrder++
					event := handler.ToolCallEvent{
						Name:       tc.Function.Name,
						Args:       tc.Function.Arguments,
						ToolCallID: tc.ID,
						BatchID:    batchID,
						BatchIndex: i,
						BatchSize:  size,
						StartedAt:  startedAt,
					}
					decorateToolCallEvent(&event)
					h.OnToolCall(event)
					if rec != nil {
						rec.RecordToolCall(tc.Function.Name, tc.Function.Arguments, tc.ID, batchID, i, size)
					}
				}
			}
			if mo.Message.Content != "" {
				responseText.WriteString(mo.Message.Content)
				h.OnAgentText(mo.Message.Content)
			}
			// Flush non-streaming assistant text immediately so each assistant
			// message is a distinct session entry with its surrounding tool calls.
			if rec != nil && (mo.Message.Content != "" || len(mo.Message.Extra) > 0) {
				rec.RecordAssistantMessage(mo.Message)
			}
		}
	}

	// Clean completion: pair any framework-abandoned tool streams before Run
	// emits the single final OnAgentDone(nil).
	if persistErr := drainDanglingToolResults(); persistErr != nil {
		h.OnAgentDone(persistErr)
		return finish(true, persistErr)
	}
	return finish(false, nil)
}

func resolveModelRetry(ctx context.Context, h handler.AgentEventHandler) {
	observer := internalmodel.RetryObserverFromContext(ctx)
	if observer == nil {
		return
	}
	resolved, maxAttempts := observer.Resolve()
	if !resolved {
		return
	}
	handler.EmitModelRetry(h, handler.ModelRetryEvent{
		Status: handler.ModelRetryReady, MaxAttempts: maxAttempts,
	})
}

func mergeAssistantExtra(dst, src map[string]any) map[string]any {
	if len(src) == 0 {
		return dst
	}
	for key, value := range src {
		// Eino attaches a per-dispatch correlation id to model messages. It is
		// framework-ephemeral (and intentionally absent from session replay), so
		// do not leak it into persistable conversation history.
		if key == "_eino_msg_id" {
			continue
		}
		if dst == nil {
			dst = make(map[string]any, len(src))
		}
		if key == responsemeta.OpaqueItemsExtraKey {
			items := append(responsemeta.FromExtra(dst), responsemeta.FromExtra(src)...)
			if normalized := responsemeta.Normalize(items); len(normalized) > 0 {
				dst[key] = normalized
			}
			continue
		}
		dst[key] = value
	}
	return dst
}

func decorateToolCallEvent(event *handler.ToolCallEvent) {
	if event == nil || event.Name != "generate_image" {
		return
	}
	event.Surface = handler.ToolSurfaceStandalone
	event.Phase = handler.ToolPhaseQueued
}

// Nonfatal tool failures are returned to the model as text. Restore the
// outcome on both the live event and the persisted receipt. Restrict this
// classification to mutation tools, never data read from a file or command.
func decorateMutationResult(ev *handler.ToolResultEvent) {
	if ev.Denied {
		return
	}
	message := strings.TrimPrefix(ev.Output, "Tool execution failed: ")
	switch {
	case ev.Output == session.InterruptedToolOutput:
		ev.Phase, ev.Outcome = handler.ToolPhaseUncertain, handler.ToolOutcomeUncertain
		ev.ErrorCode = "write_interrupted"
	case strings.HasPrefix(message, "conflict: file "):
		ev.Phase, ev.Outcome = handler.ToolPhaseFailed, handler.ToolOutcomeFailed
		ev.ErrorCode = "file_conflict"
	case ev.Err != nil || message != ev.Output || strings.HasPrefix(message, "Tool execution panicked:") || strings.HasPrefix(message, "Tool approval error:"):
		ev.Phase, ev.Outcome = handler.ToolPhaseFailed, handler.ToolOutcomeFailed
		ev.ErrorCode = "file_mutation_failed"
	default:
		return
	}
	if ev.Err == nil {
		ev.Err = errors.New(message)
	}
}

func decorateToolResultEvent(event *handler.ToolResultEvent) {
	if event == nil {
		return
	}
	if event.Name == "edit" || event.Name == "write" {
		decorateMutationResult(event)
		return
	}
	if event.Name != "generate_image" {
		return
	}
	event.Surface = handler.ToolSurfaceStandalone
	event.OperationID = event.ToolCallID
	if event.Denied {
		event.Phase = handler.ToolPhaseCancelled
		event.Outcome = handler.ToolOutcomeCancelled
		event.ErrorCode = "approval_denied"
		return
	}
	output, ok := tools.ParseGenerateImageOutput(event.Output)
	if !ok {
		event.Phase = handler.ToolPhaseFailed
		event.Outcome = handler.ToolOutcomeFailed
		event.ErrorCode = "invalid_tool_result"
		return
	}
	event.OperationID = output.OperationID
	event.ErrorCode = output.ErrorCode
	event.Provider = output.Provider
	event.Model = output.Model
	switch output.Outcome {
	case string(handler.ToolOutcomeSucceeded):
		event.Phase, event.Outcome = handler.ToolPhaseSucceeded, handler.ToolOutcomeSucceeded
	case string(handler.ToolOutcomeCancelled):
		event.Phase, event.Outcome = handler.ToolPhaseCancelled, handler.ToolOutcomeCancelled
	case string(handler.ToolOutcomeUncertain):
		event.Phase, event.Outcome = handler.ToolPhaseUncertain, handler.ToolOutcomeUncertain
	default:
		event.Phase, event.Outcome = handler.ToolPhaseFailed, handler.ToolOutcomeFailed
	}
	if output.Artifact != nil {
		event.Artifacts = []handler.ArtifactRef{{
			ID: output.Artifact.ID, Storage: string(output.Artifact.StorageKind),
			Key:   output.Artifact.RelativeKey,
			Title: output.Artifact.Title, Kind: string(output.Artifact.Kind),
			MediaType: output.Artifact.MediaType, Size: output.Artifact.Size,
			Width: output.Artifact.Width, Height: output.Artifact.Height,
			Provider: output.Artifact.ProviderID, Model: output.Artifact.ModelID,
			OperationID: output.Artifact.OperationID, ToolCallID: output.Artifact.ToolCallID,
			Shareable: output.Artifact.Shareable,
		}}
	}
}

// buildTokenUsage snapshots a tracker into a handler.TokenUsage. TotalTokens is
// the last call's total (current context occupancy); the rest are cumulative.
// Safe to call from any goroutine (the tracker uses atomics).
func buildTokenUsage(tracker *internalmodel.TokenUsage, ctxLimit int) handler.TokenUsage {
	tu := handler.TokenUsage{ModelContextLimit: ctxLimit}
	if tracker != nil {
		full := tracker.GetFull()
		tu.TotalTokens = tracker.GetLastTotal()
		tu.PromptTokens = int64(full.PromptTokens)
		tu.CompletionTokens = int64(full.CompletionTokens)
		tu.CachedTokens = int64(full.CachedTokens)
		tu.ReasoningTokens = int64(full.ReasoningTokens)
		tu.CacheWriteTokens = int64(full.CacheWriteTokens)
		tu.CallCount = int64(full.CallCount)
		tu.CacheHitRate = tracker.CacheHitRate()
		tu.CacheSupported = tracker.CacheObserved()
	}
	return tu
}

type turnModelKey struct{}

// WithTurnModel attributes a one-turn override without changing the owner's
// recorder or the model used by its next interactive message.
func WithTurnModel(ctx context.Context, ref config.ModelRef) context.Context {
	return context.WithValue(ctx, turnModelKey{}, ref)
}

func modelContextLimit(ref config.ModelRef) int {
	cfg, err := config.LoadConfig()
	if err != nil {
		return 0
	}
	if ref.Model == "" {
		ref.Provider, ref.Model = cfg.GetProviderModel()
	}
	registry := internalmodel.NewModelRegistryWithConfig(cfg)
	return internalmodel.ResolveContextLimit(registry, cfg, ref.Provider, ref.Model)
}

// recordUsageTurn appends this turn's token delta (cumulative-now minus the
// start-of-turn snapshot) to the global usage log. Best-effort: a nil tracker,
// an empty delta, or a write error never affects the run.
func recordUsageTurn(tracker *internalmodel.TokenUsage, start internalmodel.TokenUsageDetail, rec *session.Recorder, turnModel string) {
	if tracker == nil {
		return
	}
	delta := tracker.GetFull().Minus(start)
	if delta.TotalTokens <= 0 && delta.PromptTokens <= 0 {
		return
	}
	ev := usage.Event{
		Prompt:     delta.PromptTokens,
		Completion: delta.CompletionTokens,
		Cached:     delta.CachedTokens,
		Reasoning:  delta.ReasoningTokens,
		CacheWrite: delta.CacheWriteTokens,
		Total:      delta.TotalTokens,
		Calls:      delta.CallCount,
		// Record cache *support* (details object seen), not just a positive hit, so
		// the stats page can show "—" vs a real 0% even on a cold-cache turn.
		CacheSeen: tracker.CacheObserved(),
	}
	if rec != nil {
		ev.Session = rec.UUID()
		ev.Project = rec.Project()
		ev.Model = rec.Model()
	}
	if turnModel != "" {
		ev.Model = turnModel
	}
	usage.RecordEvent(ev)
}

func turnStopReason(ctx context.Context) error {
	if errors.Is(context.Cause(ctx), tools.ErrTakeover) {
		return tools.ErrTakeover
	}
	return ctx.Err()
}
