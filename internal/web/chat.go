package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/flow"
	"github.com/cnjack/jcode/internal/handler"
	"github.com/cnjack/jcode/internal/hooks"
	"github.com/cnjack/jcode/internal/runner"
	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/worktree"
)

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	if s.needsSetup {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "setup required: please configure a provider first"})
		return
	}

	var req chatRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 20<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "message is required"})
		return
	}

	receipt, ok := s.checkDelivery(w, &req)
	if !ok {
		return
	}
	// Pin the legacy foreground for the duration of the write. A focus
	// change must not route the submission around another session's lease.
	var pinned *Engine
	sid := req.SessionID
	if sid == "" {
		pinned = s.resolveEngine("")
		if pinned != nil {
			sid = pinned.taskID
		}
	}
	endWrite := s.sessionWrite(w, r, sid)
	if endWrite == nil {
		return
	}
	defer endWrite()
	if req.Citation != nil && (receipt == nil || req.Source != "") {
		historyUnavailable(w)
		return
	}
	if req.ReviewRevision != "" && (receipt == nil || req.Steer || req.Source != "" || req.Citation != nil || len(req.Files) != 0 || len(req.Images) != 0) {
		staleReview(w)
		return
	}
	if req.Steer {
		s.offerSupplement(w, r, &req, receipt)
		return
	}
	restoring := receipt != nil && s.resolveEngine(req.SessionID) == nil
	if restoring {
		// Never recreate a forgotten draft in whichever project is now active.
		if meta, err := session.FindSessionMeta(req.SessionID); err != nil || meta == nil {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "unavailable", "error": "original conversation is unavailable"})
			return
		}
	}
	modeStr := req.Mode
	if modeStr == "" {
		modeStr = s.activeMode()
	}

	// Resolve (or lazily create) the engine for this task. Different tasks run
	// concurrently; the per-task running flag only blocks double-running the SAME
	// task.
	eng := pinned
	var err error
	if eng == nil {
		eng, err = s.engineForChatContext(r.Context(), req.SessionID, modeStr)
		if err == nil && eng.taskID != sid {
			end := s.engineWrite(w, r, eng)
			if end == nil {
				return
			}
			defer end()
		}
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if receipt != nil {
		// Native drops reference paths. Browser uploads are staged only once the
		// original engine is idle. Never silently omit a deleted attachment.
		for _, path := range req.Files {
			if eng.env == nil || eng.env.Exec == nil || path == "" {
				writeJSON(w, http.StatusConflict, map[string]string{"code": "attachment_missing", "error": "attachment unavailable"})
				return
			}
			if info, err := eng.env.Exec.Stat(r.Context(), eng.env.ResolvePath(path)); err != nil || info == nil || !info.Exists {
				writeJSON(w, http.StatusConflict, map[string]string{"code": "attachment_missing", "error": "cannot access attachment in original workspace"})
				return
			}
		}
	}
	admission := s.admitChat(eng)
	if admission == nil {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "this task is already processing a request",
			"code":  "busy",
		})
		return
	}

	// The running turn takes ownership of the context after submission.
	defer admission.releaseIfPending(eng)
	// Deletion and run admission are serialized by the engine lock. Check
	// the destination again after winning it, including for a lazy restore.
	if receipt != nil {
		unavailable := eng.deleted.Load()
		if restoring {
			meta, err := session.FindSessionMeta(req.SessionID)
			unavailable = unavailable || err != nil || meta == nil
		}
		if unavailable {
			eng.running.Store(false)
			writeJSON(w, http.StatusConflict, map[string]string{"code": "unavailable", "error": "original conversation is unavailable"})
			return
		}
	}
	if req.ReviewRevision != "" {
		stop := context.AfterFunc(r.Context(), admission.cancel)
		valid := eng.reviewCurrent(admission.ctx, req.ReviewRevision)
		stop()
		if !valid || admission.ctx.Err() != nil || r.Context().Err() != nil {
			eng.running.Store(false)
			staleReview(w)
			return
		}
	}
	opts := submitMessageOptions{Receipt: receipt, MessageID: req.MessageID, Admission: admission}
	if req.Citation != nil {
		stop := context.AfterFunc(r.Context(), admission.cancel)
		opts.Excerpt, err = eng.readCitation(admission.ctx, req.SessionID, *req.Citation)
		stop()
		if admission.ctx.Err() != nil || r.Context().Err() != nil {
			eng.running.Store(false)
			writeJSON(w, http.StatusConflict, map[string]string{"code": "stopped", "error": "turn stopped before sending"})
			return
		}
		if err != nil {
			eng.running.Store(false)
			historyUnavailable(w)
			return
		}
		receipt.Citation = req.Citation
	}
	sessionID, err := s.submitMessageWithOptions(eng, req.Message, modeStr, req.Source, req.SessionID, req.Images, opts)
	if errors.Is(err, session.ErrMessageAccepted) {
		writeDeliveryAccepted(w, req.SessionID, false)
		return
	}
	if errors.Is(err, session.ErrMessageMismatch) {
		writeDeliveryConflict(w)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "processing", "session_id": sessionID})
}

// A supplement is plain user text. An attached file, slash command or a turn
// without a safe model boundary keeps its place for the next ordinary send.
func (s *Server) offerSupplement(w http.ResponseWriter, r *http.Request, req *chatRequest, receipt *session.MessageReceipt) {
	next := func() {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "next_turn", "error": runner.ErrNextTurn.Error()})
	}
	eng := s.resolveEngine(req.SessionID)
	if receipt == nil || eng == nil || req.Citation != nil || len(req.Images) != 0 || len(req.Files) != 0 || req.Source != "" || strings.HasPrefix(strings.TrimSpace(req.Message), "/") {
		next()
		return
	}
	eng.emu.Lock()
	inbox, rec := eng.turnInbox, eng.recorder
	eng.emu.Unlock()
	if inbox == nil || rec == nil || rec.UUID() != req.SessionID {
		next()
		return
	}
	receipt.Steered = true
	err := inbox.Offer(r.Context(), req.Message, func() error {
		if err := rec.RecordUserOnce(*receipt, req.Message); err != nil {
			return err
		}
		eng.handler.Emit("user_message", map[string]any{"content": req.Message, "source": "steer", "message_id": req.MessageID, "receipt_key": receipt.Key})
		return nil
	})
	switch {
	case err == nil || errors.Is(err, session.ErrMessageAccepted):
		writeDeliveryAccepted(w, req.SessionID, true)
	case errors.Is(err, session.ErrMessageMismatch):
		writeDeliveryConflict(w)
	case errors.Is(err, runner.ErrNextTurn):
		next()
	default:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "could not confirm supplement"})
	}
}

// engineForChat resolves the engine a chat request targets. An empty task id (or
// one matching the active task) uses the active engine; a known live task uses
// its engine; an unknown id lazily spins up a fresh engine for it (a new task or
// the first message of a not-yet-live task), rooted at the active task's pwd.
func (s *Server) engineForChat(taskID, modeStr string) (*Engine, error) {
	return s.engineForChatContext(context.Background(), taskID, modeStr)
}

func (s *Server) engineForChatContext(ctx context.Context, taskID, modeStr string) (*Engine, error) {
	if taskID != "" {
		meta, err := session.FindSessionMeta(taskID)
		if err != nil {
			return nil, fmt.Errorf("load conversation metadata: %w", err)
		}
		if meta != nil {
			result, err := s.ensureConversation(ctx, taskID, "")
			if err != nil {
				return nil, err
			}
			eng := s.resolveEngine(result.SessionID)
			if eng == nil {
				return nil, fmt.Errorf("activated task %s is unavailable", result.SessionID)
			}
			return eng, nil
		}
	}
	if eng := s.resolveEngine(taskID); eng != nil {
		return eng, nil
	}
	// The first two requests for an explicit client-provided task ID can arrive
	// concurrently. Re-check under a creation mutex so exactly one canonical
	// Engine (and therefore one running flag/Recorder/usage ledger) is published.
	if taskID != "" {
		s.taskCreateMu.Lock()
		defer s.taskCreateMu.Unlock()
		if eng := s.resolveEngine(taskID); eng != nil {
			return eng, nil
		}
	}
	active := s.activeEngine()
	project := engineProject(active)
	workspaceKind := session.WorkspaceProject
	if active != nil {
		workspaceKind = session.NormalizeWorkspaceKind(active.workspaceKind)
	}
	if project == "" {
		// Setup-focused tests and embedders may have a bootstrap engine without a
		// workspace yet. This branch is only for a genuinely new, non-indexed task;
		// persisted remote ids were resolved above and can never reach it.
		if s.newEngine == nil {
			return nil, fmt.Errorf("task creation is not supported")
		}
		eng, err := s.assembleLocalEngine(taskID, "", modeStr, s.newEngine)
		if err != nil {
			return nil, err
		}
		if err := s.publishEngineCandidate(eng, nil); err != nil {
			eng.teardown()
			return nil, err
		}
		return eng, nil
	}
	target, err := parseConversationTarget(project)
	if err != nil {
		return nil, fmt.Errorf("resolve active conversation target: %w", err)
	}
	eng, err := s.assembleConversationEngine(ctx, taskID, target, modeStr, workspaceKind)
	if err != nil {
		return nil, err
	}
	if err := s.publishEngineCandidate(eng, nil); err != nil {
		eng.teardown()
		return nil, err
	}
	return eng, nil
}

// chatImage represents a base64-encoded image in a chat request.
type chatImage struct {
	Data     string `json:"data"`       // base64 data (without data: prefix)
	MimeType string `json:"media_type"` // e.g. "image/png", "image/jpeg"
}

// SubmitMessage submits a message for agent processing from an external source
// (e.g. WeChat inbound message). accepted is false only when no active engine is
// available or the targeted engine is already busy; agent recovery failures are
// returned separately so channel callers can surface the real error.
func (s *Server) SubmitMessage(message, source string) (accepted bool, err error) {
	eng := s.activeEngine()
	if eng == nil {
		return false, nil
	}
	endWrite := s.controls.begin(eng.taskID, "", "")
	if endWrite == nil {
		return false, errControlChanged
	}
	defer endWrite()
	if !s.tryStartEngine(eng) {
		return false, nil
	}
	_, err = s.submitMessage(eng, message, eng.curMode(), source, "", nil)
	if err != nil {
		return false, err
	}
	return true, nil
}

// submitMessage is the shared implementation for starting an agent run.
// source is an optional label (e.g. "wechat") for the user_message event.
// sessionID is an optional session identifier from the client to ensure
// continuity — if the current recorder has a different UUID, resume the
// correct session instead of creating a new one.
// images is an optional list of base64-encoded images to include in the message.
// The caller must have already set eng.running to true (via CompareAndSwap).
// Returns the session_id of the recorder used. If a degraded Engine is
// still unavailable, agent construction is retried before any history or
// recorder mutation and the caller's running claim is released.
func (s *Server) submitMessage(eng *Engine, message, mode, source, sessionID string, images []chatImage) (string, error) {
	return s.submitMessageWithOptions(eng, message, mode, source, sessionID, images, submitMessageOptions{})
}

type chatAdmission struct {
	ctx    context.Context
	cancel context.CancelFunc
	gen    uint64
}

func (s *Server) admitChat(eng *Engine) *chatAdmission {
	if eng == nil {
		return nil
	}
	eng.admissionMu.Lock()
	defer eng.admissionMu.Unlock()
	if !s.tryStartEngine(eng) {
		return nil
	}
	base := s.rootCtx()
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	eng.emu.Lock()
	defer eng.emu.Unlock()
	eng.runGen++
	eng.runCancel = cancel
	return &chatAdmission{ctx: ctx, cancel: cancel, gen: eng.runGen}
}

// A failed preparation must never clear a newer run's cancellation handle.
func (a *chatAdmission) releaseIfPending(eng *Engine) {
	eng.emu.Lock()
	defer eng.emu.Unlock()
	if eng.runGen == a.gen {
		a.cancel()
		eng.runCancel = nil
	}
}

type submitMessageOptions struct {
	Grant        *flow.Grant
	Admission    *chatAdmission
	Excerpt      []adk.Message
	MessageID    string
	Receipt      *session.MessageReceipt
	Model        config.ModelRef
	Agent        *adk.ChatModelAgent
	EventHandler handler.AgentEventHandler
}

// submitMessageWithOptions is the task-runner seam used by conversation-bound
// automations. Overrides affect only this turn: the interactive Engine's agent,
// mode selection, and handler remain unchanged.
func (s *Server) submitMessageWithOptions(
	eng *Engine,
	message, mode, source, sessionID string,
	images []chatImage,
	opts submitMessageOptions,
) (string, error) {
	if opts.Admission != nil && opts.Admission.ctx.Err() != nil {
		eng.running.Store(false)
		return "", opts.Admission.ctx.Err()
	}
	// Bind managed trees to this turn before accepting any user content.
	var treeRelease func()
	if eng.env != nil && !eng.env.IsRemote() {
		base := s.rootCtx()
		if base == nil {
			base = context.Background()
		}
		var err error
		treeRelease, err = worktree.Default().AcquirePath(base, eng.pwd)
		if err != nil {
			eng.running.Store(false)
			return "", err
		}
	}
	handedOff := false
	defer func() {
		if !handedOff && treeRelease != nil {
			treeRelease()
		}
	}()

	if opts.Agent == nil {
		if err := eng.ensureAgentAvailable(); err != nil {
			eng.running.Store(false)
			return "", err
		}
	}

	// Slash command rewrite: if the original message starts with "/", check for
	// skill slash commands and rewrite to load_skill instruction (same pattern as
	// ACP/TUI). This must happen BEFORE the plan-mode prefix is applied, otherwise
	// HasPrefix("/"…) would fail against the prefixed string.
	agentMsg := message
	if strings.HasPrefix(message, "/") {
		cmd := strings.TrimPrefix(message, "/")
		parts := strings.SplitN(cmd, " ", 2)
		cmdName := parts[0]
		userInput := ""
		if len(parts) > 1 {
			userInput = parts[1]
		}
		matchedSkill := false
		if s.skillLoader != nil {
			if sk := s.skillLoader.GetBySlash("/" + cmdName); sk != nil {
				var sb strings.Builder
				fmt.Fprintf(&sb, "Use the load_skill tool with name=%q and follow its instructions.", sk.Name)
				if userInput != "" {
					sb.WriteString("\n\nAdditional context: ")
					sb.WriteString(userInput)
				}
				agentMsg = sb.String()
				matchedSkill = true
			}
		}
		// Otherwise check workflow slash commands (e.g. /repo-audit) against this
		// task's project loader so its .jcode/workflows resolve.
		if fl := s.flowLoaderFor(eng); !matchedSkill && fl != nil {
			if wf, ok := fl.GetBySlash("/" + cmdName); ok {
				agentMsg = flow.SlashRunPrompt(wf.Meta.Name, userInput)
			}
		}
	}

	// Plan mode no longer needs an inline prompt prefix: the agent is rebuilt with
	// the read-only plan system prompt + tool set on mode switch (handleSwitchMode),
	// matching TUI/ACP. The mode arg is retained for the recorder/event context.
	_ = mode

	// M19: stamp the receiving session's sync opt-in BEFORE the user_message
	// Emit below — the connector's event pump gates uploads on the opt-in, so
	// a cloud-originated first message would otherwise race uplink and be
	// dropped (J8-S3: user_message missing from the durable log). Keyed on
	// eng.taskID, the WS event task_id the gate checks; it coincides with the
	// recorder UUID for local engines, and the recorder-based stamp below
	// covers the resume/replace branch. SetIfAbsent makes repeat stamps
	// (every message lands here) harmless.
	s.stampCloudSync(eng.taskID, source, sessionID == "")

	// Every durable user turn is emitted so the Cloud event mirror cannot miss
	// messages composed on Desktop. Desktop already renders its own optimistic
	// message, so local_echo lets that frontend ignore only this echoed event;
	// remote/channel messages carry their source and render normally. One call
	// emits exactly once, including Cloud-originated turns.
	userEvent := map[string]any{"content": message, "source": source}
	if opts.MessageID != "" {
		userEvent["message_id"] = opts.MessageID
		if opts.Receipt != nil {
			userEvent["receipt_key"] = opts.Receipt.Key
			if opts.Receipt.Citation != nil {
				userEvent["citation"] = opts.Receipt.Citation
			}
		}
	} else if source == "" {
		userEvent["local_echo"] = true
	}

	// Ensure a recorder exists (lazy creation on first message).
	// If the client provided a session_id and the current recorder differs,
	// resume the client's session to prevent creating a duplicate.
	// stampNew captures whether THIS call minted the recording session (for
	// the M19 sync stamp below; the store write happens after eng.emu is
	// released).
	var stampNew bool
	eng.toolOverrideMu.Lock()
	eng.emu.Lock()
	if eng.recorder == nil {
		rec, err := session.NewRecorder(eng.pwd, eng.providerName, eng.modelName)
		if err != nil {
			eng.emu.Unlock()
			eng.toolOverrideMu.Unlock()
			eng.running.Store(false)
			return "", fmt.Errorf("create session recorder: %w", err)
		}
		if rec == nil {
			eng.emu.Unlock()
			eng.toolOverrideMu.Unlock()
			eng.running.Store(false)
			return "", fmt.Errorf("create session recorder: returned nil recorder")
		}
		rec.SetWorkspaceKind(eng.workspaceKind)
		rec.SetAgent(eng.agentRole)
		if sessionID != "" {
			rec.SetUUID(sessionID)
		}
		if eng.recorderInit != nil {
			eng.recorderInit(rec)
		}
		eng.recorder = rec
		// sessionID == "" means the recorder just minted a new UUID.
		stampNew = sessionID == ""
	} else if sessionID != "" && eng.recorder.UUID() != sessionID {
		// Client is continuing a session that doesn't match the current recorder.
		// Build the replacement before closing the current recorder so a creation
		// failure cannot discard the live session.
		rec, err := session.NewRecorder(eng.pwd, eng.providerName, eng.modelName)
		if err != nil {
			eng.emu.Unlock()
			eng.toolOverrideMu.Unlock()
			eng.running.Store(false)
			return "", fmt.Errorf("create recorder for session %s: %w", sessionID, err)
		}
		if rec == nil {
			eng.emu.Unlock()
			eng.toolOverrideMu.Unlock()
			eng.running.Store(false)
			return "", fmt.Errorf("create recorder for session %s: returned nil recorder", sessionID)
		}
		rec.SetWorkspaceKind(eng.workspaceKind)
		rec.SetAgent(eng.agentRole)
		rec.SetUUID(sessionID)
		if eng.recorderInit != nil {
			eng.recorderInit(rec)
		}
		eng.recorder.Close()
		eng.recorder = rec
	}
	recorder := eng.recorder
	eng.emu.Unlock()
	eng.toolOverrideMu.Unlock()
	// M19: stamp the receiving session's initial cloud-sync state on EVERY
	// submitted message, not only when this call created the recorder — the
	// bootstrap engine already has a recorder at startup, and a cloud
	// chat.send landing on it (the J8 regression) must still opt the session
	// in. stampCloudSync is a no-op for local sources unless the session is
	// brand-new (then cloud.sync_default applies), and never overwrites an
	// explicit user toggle.
	if recorder != nil {
		s.stampCloudSync(recorder.UUID(), source, stampNew)
	}

	// Record user message.
	if recorder != nil {
		var entryImages []session.EntryImage
		for _, img := range images {
			entryImages = append(entryImages, session.EntryImage{
				MimeType: img.MimeType,
				Data:     img.Data,
			})
		}
		if source == "automation" {
			// Keep the local truncated title. Never forward an unattended
			// prompt to the global small model for title refinement.
			recorder.SetTitleRefiner(nil)
		}
		if opts.Receipt != nil {
			if err := recorder.RecordUserOnce(*opts.Receipt, agentMsg, entryImages...); err != nil {
				eng.running.Store(false)
				return "", fmt.Errorf("record user message: %w", err)
			}
		} else {
			recorder.RecordUser(agentMsg, entryImages...)
		}
		if recorder.HasRecording() {
			session.SaveLastSession(engineProject(eng), recorder.UUID())
		}
	}

	eng.handler.Emit("user_message", userEvent)

	// Build the user message — include images as multimodal content if provided.
	var userMsg *schema.Message
	if len(images) > 0 {
		parts := make([]schema.MessageInputPart, 0, len(images)+1)
		parts = append(parts, schema.MessageInputPart{
			Type: schema.ChatMessagePartTypeText,
			Text: agentMsg,
		})
		for _, img := range images {
			data := img.Data
			parts = append(parts, schema.MessageInputPart{
				Type: schema.ChatMessagePartTypeImageURL,
				Image: &schema.MessageInputImage{
					MessagePartCommon: schema.MessagePartCommon{
						MIMEType:   img.MimeType,
						Base64Data: &data,
					},
				},
			})
		}
		userMsg = &schema.Message{
			Role:                  schema.User,
			Content:               agentMsg,
			UserInputMultiContent: parts,
		}
	} else {
		userMsg = schema.UserMessage(agentMsg)
	}

	eng.emu.Lock()
	eng.history = append(eng.history, userMsg)
	history := make([]adk.Message, len(eng.history))
	copy(history, eng.history)
	history = append(history, opts.Excerpt...)
	agent := eng.agent
	eventHandler := eng.eventHandler
	if opts.Agent != nil {
		agent = opts.Agent
	}
	if opts.EventHandler != nil {
		eventHandler = opts.EventHandler
	}
	eng.emu.Unlock()

	// Reset the per-turn approval-reviewer denial breaker.
	if eng.approvalState != nil {
		eng.approvalState.OnTurnStart()
	}

	// Stream response via WebSocket — run agent in background. Each task derives
	// its own cancellable context so /stop cancels only that task. Fall back to
	// Background if a run is somehow submitted before Start set the root context.
	var runCtx context.Context
	var runCancel context.CancelFunc
	if a := opts.Admission; a != nil {
		runCtx, runCancel = a.ctx, a.cancel
	} else {
		base := s.rootCtx()
		if base == nil {
			base = context.Background()
		}
		runCtx, runCancel = context.WithCancel(base)
	}
	var inbox *runner.TurnInbox
	runCtx = flow.WithGrant(runCtx, opts.Grant)
	if source == "" && opts.Agent == nil {
		runCtx, inbox = runner.WithTurnInbox(runCtx)
	}
	if opts.Model.Model != "" {
		runCtx = runner.WithTurnModel(runCtx, opts.Model)
	}
	eng.emu.Lock()
	eng.runGen++
	gen := eng.runGen
	eng.runCancel = runCancel
	eng.turnInbox = inbox
	eng.emu.Unlock()

	handedOff = true
	go func() {
		defer runCancel()
		s.setTaskStatus(eng, true)
		defer func() {
			if inbox != nil {
				inbox.Close()
			}
			// Release before publishing idle or admitting a follow-up turn.
			if treeRelease != nil {
				treeRelease()
			}
			// Tear down only if this run is still the current one. If a newer turn
			// on the same engine has already taken over (runGen advanced) it now
			// owns running/runCancel — leave them so /stop still reaches the live
			// run and we don't broadcast a spurious idle for it. Releasing running
			// inside the same emu section that clears runCancel also closes the
			// gate↔cancel interleave window the run-start CAS relies on.
			eng.emu.Lock()
			superseded := eng.runGen != gen
			if !superseded {
				eng.runCancel = nil
				eng.turnInbox = nil
				eng.running.Store(false)
			}
			eng.emu.Unlock()
			if !superseded {
				s.setTaskStatus(eng, false)
			}
		}()

		// Take a git snapshot before the agent run for session diff tracking.
		s.takeSessionSnapshot(eng)

		// Inject the hook dispatcher so PreToolUse/PostToolUse/Stop hooks run on the
		// Web surface too (parity with the TUI); reloaded per turn for hot-apply.
		hookCtx := hooks.WithDispatcher(runner.WithExecutionEnv(runCtx, eng.env), hooks.NewSessionDispatcher(config.ConfigDir(), eng.env.Pwd(), recorder.UUID(), config.Logger().Printf))
		result := runner.Run(hookCtx, agent, history, eventHandler, recorder, eng.todoStore, eng.env.GoalStore, s.tracer, eng.tokenUsage)
		if len(result.Messages) > 0 || result.Checkpoint != nil {
			eng.emu.Lock()
			eng.history = result.AppendTo(eng.history)
			eng.emu.Unlock()
		}
	}()

	return recorder.UUID(), nil
}

// --- Stop handler ---

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	// Cancel only the targeted task. task_id comes via query or JSON body; absent,
	// fall back to the active task (legacy clients).
	taskID := r.URL.Query().Get("task_id")
	if taskID == "" {
		var req struct {
			TaskID string `json:"task_id"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
		taskID = req.TaskID
	}

	eng := s.resolveEngine(taskID)
	endWrite := s.engineWrite(w, r, eng)
	if endWrite == nil {
		return
	}
	defer endWrite()
	if eng == nil {
		writeJSON(w, http.StatusOK, map[string]string{"status": "not_running"})
		return
	}

	eng.admissionMu.Lock()
	eng.emu.Lock()
	cancel := eng.runCancel
	running := eng.running.Load()
	eng.emu.Unlock()
	eng.admissionMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if eng.env != nil && eng.env.Subagents != nil {
		running = running || eng.env.Subagents.RunningCount() > 0
		eng.env.Subagents.StopAll()
	}
	if !running {
		writeJSON(w, http.StatusOK, map[string]string{"status": "not_running"})
		return
	}

	// The runner owns the run lifecycle: it observes the cancellation and emits
	// the single OnAgentDone(context.Canceled), which the web handler surfaces
	// as a calm "stopped" notice. Emitting one here too would double-report.

	writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
}
