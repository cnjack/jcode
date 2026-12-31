package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/middlewares/summarization"
	einomodel "github.com/cloudwego/eino/components/model"

	internalmodel "github.com/cnjack/jcode/internal/model"
	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/usage"
)

type turnHistoryKey struct{}

// TurnHistory binds a proposed history change to the root runner invocation.
// Middleware objects can be reused by different sessions. A separate capture
// per invocation prevents a late or nested run from replacing another history.
type TurnHistory struct {
	mu        sync.Mutex
	original  []adk.Message
	recorder  *session.Recorder
	compacted []adk.Message
	attempted bool
	finished  bool
}

func WithTurnHistory(ctx context.Context, messages []adk.Message, rec *session.Recorder) (context.Context, *TurnHistory) {
	t := &TurnHistory{original: messages, recorder: rec}
	return context.WithValue(ctx, turnHistoryKey{}, t), t
}

// Replacement is nil when no checkpoint was committed. A canceled stream
// can return before its middleware, so close the commit window on exit.
func (t *TurnHistory) Replacement(finish bool) []adk.Message {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.finished = t.finished || finish
	return t.compacted
}

type checkpointMiddleware struct {
	*adk.BaseChatModelAgentMiddleware
	model     einomodel.BaseChatModel
	limit     int
	threshold float64
	notify    func()
}

func NewCheckpointMiddleware(cm einomodel.BaseChatModel, limit int, threshold float64, notify func()) adk.ChatModelAgentMiddleware {
	return &checkpointMiddleware{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, model: cm, limit: limit, threshold: threshold, notify: notify}
}

func historyTokens(msgs []adk.Message) int {
	n, _ := internalmodel.NewCalibratedCounter(nil).Count(context.Background(), msgs, nil)
	return int(n)
}

// Always retain the initial request and recent full turns. Also retain source
// messages with explicit limits and corrections, in their original role and
// order. Quoted content stays user data, never a replacement system prompt.
var explicitLimit = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])(?:only|must|never|do not|don't|instead|correction|restrict|forbid|scope|avoid)\b|只(?:能|许|允許|允许|改|修改|读|讀|在|处理)|仅(?:可|限|允许|修改)|僅(?:可|限|允許|修改)|禁止|不得|不要|必须|必須|修正|更正|限制|范围|範圍|厳禁|しないで|금지`)

func checkpointPlan(history []adk.Message, limit int) (session.HistoryCheckpoint, int, bool) {
	users := session.CheckpointUsers(history)
	if len(users) < 5 {
		return session.HistoryCheckpoint{}, 0, false
	}
	covered := len(users) - 2
	c := session.HistoryCheckpoint{
		Version: 1, Users: len(users), Covered: covered, Preserved: []int{0},
		Window: limit, Reserved: limit - internalmodel.EffectiveContextLimit(limit),
	}
	for i := 1; i < covered; i++ {
		m := history[users[i]]
		if explicitLimit.MatchString(m.Content) || len(m.UserInputMultiContent) > 0 {
			c.Preserved = append(c.Preserved, i)
		}
	}

	c.Source = session.CheckpointSource(history)
	c.Before = historyTokens(history)
	return c, users[covered], true
}

func generateCheckpoint(ctx context.Context, cm einomodel.BaseChatModel, history []adk.Message, limit int) ([]adk.Message, session.HistoryCheckpoint, string, int, error) {
	c, split, ok := checkpointPlan(history, limit)
	if !ok {
		return history, c, "", 0, nil
	}
	if err := ctx.Err(); err != nil {
		return history, c, "", 0, err
	}
	if !session.CompleteToolGroups(history[:split]) {
		return history, c, "", 0, errors.New("an earlier tool call has no matching result, original history retained")
	}
	if limit > 0 && historyTokens(history[:split]) > limit {
		return history, c, "", 0, windowError("Earlier messages alone exceed the summary model window", historyTokens(history[:split]), limit)
	}
	// Eino still owns the summary request and provider options. Only completed
	// history is passed to the summarizer. The next question is never rewritten.
	mw, err := summarization.New(ctx, &summarization.Config{
		Model:   cm,
		Trigger: &summarization.TriggerCondition{ContextTokens: 1},
		Finalize: func(_ context.Context, _ []adk.Message, summary adk.Message) ([]adk.Message, error) {
			return []adk.Message{summary}, nil
		},
	})
	if err != nil {
		return history, c, "", 0, fmt.Errorf("initialize history summary: %w", err)
	}
	_, out, err := mw.BeforeModelRewriteState(internalmodel.WithProviderAgentInitiated(usage.WithSource(ctx, "summary", "")), &adk.ChatModelAgentState{Messages: history[:split]}, nil)
	if err != nil {
		return history, c, "", 0, fmt.Errorf("summarize earlier conversation: %w", err)
	}
	if out == nil || len(out.Messages) != 1 || out.Messages[0] == nil || len(out.Messages[0].ToolCalls) > 0 || strings.TrimSpace(out.Messages[0].Content) == "" {
		return history, c, "", 0, errors.New("incomplete summary, original history retained")
	}
	if err := ctx.Err(); err != nil {
		return history, c, "", 0, err
	}
	if meta := out.Messages[0].ResponseMeta; meta != nil {
		switch strings.ToLower(meta.FinishReason) {
		case "", "stop", "end_turn", "completed":
		default:
			return history, c, "", 0, fmt.Errorf("summary ended with %q, original history retained", meta.FinishReason)
		}
	}
	summary := strings.TrimSpace(out.Messages[0].Content)
	c.After = historyTokens(history[split:]) + historyTokens([]adk.Message{session.SummaryFrom(history[:split], summary)})
	users := session.CheckpointUsers(history)
	for _, i := range c.Preserved {
		c.After += historyTokens(history[users[i] : users[i]+1])
	}
	if c.After >= c.Before {
		return history, c, "", 0, fmt.Errorf("summary would use %d tokens instead of %d. Shorten the input or start a new conversation with the current constraints", c.After, c.Before)
	}
	next, ok := c.Apply(history, summary)
	if !ok {
		return history, c, "", 0, errors.New("cannot safely pair the earlier tool calls, original history retained")
	}
	return next, c, summary, split, nil
}

func windowError(reason string, input, limit int) error {
	return &internalmodel.LocalContextError{Detail: fmt.Sprintf("%s. Estimated input %d, output reserve %d, available input %d, window %d tokens. Shorten the request, reduce tools or switch to a larger model", reason, input, limit-internalmodel.EffectiveContextLimit(limit), internalmodel.EffectiveContextLimit(limit), limit)}
}

func (m *checkpointMiddleware) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	t, _ := ctx.Value(turnHistoryKey{}).(*TurnHistory)
	if t == nil || state == nil || m.limit <= 0 || m.model == nil {
		return ctx, state, nil
	}
	effective := internalmodel.EffectiveContextLimit(m.limit)
	t.mu.Lock()
	if t.finished || t.attempted || len(t.original) == 0 {
		t.mu.Unlock()
		return ctx, state, nil
	}
	t.attempted = true
	original := t.original
	t.mu.Unlock()
	before := historyTokens(state.Messages)
	// Include the actual visible schemas when checking headroom. Avoid
	// folding every short turn just because a large catalog is always present.
	toolBytes, _ := json.Marshal(state.ToolInfos)
	tools := 0
	if len(state.ToolInfos) > 0 {
		tools = usage.EstimateBytes(len(toolBytes))
	}
	if before <= int(float64(effective)*m.threshold) && before+tools <= effective {
		return ctx, state, nil
	}
	// The agent may prepend its own instructions. Match the user sequence
	// before touching anything, and keep those system instructions verbatim.
	start := len(state.Messages) - len(original)
	if start < 0 || session.CheckpointSource(state.Messages[start:]) != session.CheckpointSource(original) {
		return ctx, state, nil
	}
	fixed := historyTokens(state.Messages[:start]) + tools
	if fixed >= effective {
		return ctx, state, windowError("Instructions and tools leave no estimated room for conversation", before+tools, m.limit)
	}
	next, c, summary, split, err := generateCheckpoint(ctx, m.model, original, m.limit)
	if err != nil {
		return ctx, state, err
	}
	if split == 0 {
		if before+tools > effective {
			return ctx, state, windowError("No complete earlier turns can be reduced", before+tools, m.limit)
		}
		return ctx, state, nil
	}
	if fixed+c.After > effective {
		return ctx, state, windowError("Even the summary and retained instructions may not fit", fixed+c.After, m.limit)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished || ctx.Err() != nil {
		return ctx, state, ctx.Err()
	}
	if t.recorder != nil {
		if err := t.recorder.RecordCheckpoint(c, summary, split, len(original)-split); err != nil {
			return ctx, state, fmt.Errorf("save history checkpoint: %w", err)
		}
	}
	t.compacted = next
	result := *state
	result.Messages = append(append([]adk.Message(nil), state.Messages[:start]...), next...)
	if m.notify != nil {
		m.notify()
	}
	return ctx, &result, nil
}

// CompactHistory commits a manual request through the same protocol as the
// automatic middleware. Failure leaves both the journal and live view intact.
func CompactHistory(ctx context.Context, cm einomodel.BaseChatModel, history []adk.Message, rec *session.Recorder, limit int) ([]adk.Message, int, int, error) {
	next, c, summary, split, err := generateCheckpoint(ctx, cm, history, limit)
	if err != nil {
		return history, 0, 0, err
	}
	if split == 0 {
		return history, 0, 0, errors.New("no earlier turns to summarize yet")
	}
	if rec != nil {
		if err := rec.RecordCheckpoint(c, summary, split, len(history)-split); err != nil {
			return history, 0, 0, err
		}
	}
	return next, c.Before, c.After, nil
}
