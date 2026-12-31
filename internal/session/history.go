package session

import (
	"encoding/json"
	"slices"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
	"github.com/cnjack/jcode/internal/model/responsemeta"
)

// entryToUserMessage converts a session Entry into a schema.Message,
// restoring multimodal content (images) when present.
func entryToUserMessage(e Entry) *schema.Message {
	if len(e.Images) == 0 {
		return schema.UserMessage(e.Content)
	}
	parts := make([]schema.MessageInputPart, 0, len(e.Images)+1)
	if e.Content != "" {
		parts = append(parts, schema.MessageInputPart{
			Type: schema.ChatMessagePartTypeText,
			Text: e.Content,
		})
	}
	for _, img := range e.Images {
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
	return &schema.Message{
		Role:                  schema.User,
		Content:               e.Content,
		UserInputMultiContent: parts,
	}
}

// toolPlaceholders maps tool names to actionable placeholder messages.
// These tell the model what happened and how to recover the data.
var toolPlaceholders = map[string]string{
	"read":                "[File was read previously. Use the read tool again if needed.]",
	"grep":                "[Search was performed. Run grep again for current results.]",
	"execute":             "[Command was executed. Run it again if you need fresh output.]",
	"computer_screenshot": "[Screenshot was captured previously. Run computer_screenshot again for current visual state.]",
}

// defaultPlaceholder is used for tools not in the map above.
const defaultPlaceholder = "[Old tool output cleared. Re-run the tool if needed.]"

// PruneOldToolOutputs replaces old tool result outputs with actionable
// placeholders, protecting the most recent turns from pruning.
// This implements the Tier 1.5 "placeholder compression" strategy:
// recent tool outputs are preserved verbatim; older ones are replaced
// with hints telling the model how to recover the data.
//
// protectTurns is the number of recent user turns to protect (default 2).
// Returns the pruned messages slice (same backing array, modified in place).
func PruneOldToolOutputs(msgs []adk.Message, protectTurns int) []adk.Message {
	if protectTurns <= 0 {
		protectTurns = 2
	}

	// Find the protection boundary by counting user messages backwards.
	userCount := 0
	protectFrom := len(msgs) // index from which messages are protected
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == schema.User {
			userCount++
			if userCount >= protectTurns {
				protectFrom = i
				break
			}
		}
	}

	// Replace old tool outputs with placeholders.
	for i := 0; i < protectFrom; i++ {
		msg := msgs[i]
		if msg.Role != schema.Tool {
			continue
		}
		toolName := msg.ToolName
		if toolName == "" {
			// Extract from MultiContent if available.
			for _, tc := range msg.ToolCalls {
				toolName = tc.Function.Name
			}
		}
		placeholder, ok := toolPlaceholders[toolName]
		if !ok {
			placeholder = defaultPlaceholder
		}
		msg.Content = placeholder
		// Enhanced tool outputs may carry Base64 images here. Once an old
		// result is replaced, clear every multimodal part as well; otherwise
		// the pixels survive the placeholder and are resent indefinitely.
		msg.UserInputMultiContent = nil
	}

	return msgs
}

// PlanSnapshot holds the last known plan state from a session.
type PlanSnapshot struct {
	Status   string
	Title    string
	Content  string
	Feedback string
}

// GoalSnapshot is the recoverable state of a session goal.
type GoalSnapshot struct {
	Objective  string
	Status     string
	TokensUsed int64
	CreatedAt  int64
	UpdatedAt  int64
}

// SessionState is the full recoverable state from a session file, including
// conversation history, plan, todos, mode, and environment.
type SessionState struct {
	Checkpoint   *CheckpointView
	History      []adk.Message
	Plan         *PlanSnapshot      // nil if no plan events found
	Todos        []TodoSnapshotItem // last todo snapshot, nil if none
	Goal         *GoalSnapshot      // nil if no goal events or last event cleared it
	Mode         string             // last unified session mode (approval/plan/full_access); empty = approval
	Agent        string             // selected top-level custom agent; empty = default
	EnvTarget    string             // last environment (local/ssh alias)
	SystemPrompt string             // recorded system prompt for KV-cache-friendly resume
	EnvInfo      string             // environment snapshot at recording time
}

// ReconstructState rebuilds the full session state from recorded entries.
// It is compact-aware: if a compact entry is found, messages before it are
// replaced with the compact summary.
//
// Subagent marker entries (subagent_start/result/async) carry no conversation
// content and are skipped — but entries BETWEEN them are NOT skipped: subagent
// internal tool calls are never persisted (only the main runner records
// tool_call/tool_result), so entries in that window are the main agent's own
// parallel tool calls and must be kept.
func ReconstructState(entries []Entry) *SessionState {
	state := &SessionState{
		EnvTarget: "local",
	}

	var msgs []adk.Message
	var lastTarget string
	var userTurns []int
	userCount := 0

	for _, e := range entries {
		// Subagent boundary markers are informational (TUI replay) only.
		switch e.Type {
		case EntrySubagentStart, EntrySubagentResult, EntrySubagentAsync:
			continue
		}

		switch e.Type {
		case EntrySessionStart:
			state.Agent = e.Agent

		case EntryUser:
			userCount++
			userTurns = append(userTurns, userCount)
			msgs = append(msgs, entryToUserMessage(e))

		case EntryAssistant:
			opaqueItems := responsemeta.Normalize(e.OpaqueResponseItems)
			if e.Content != "" || len(opaqueItems) > 0 {
				extra := responsemeta.Extra(opaqueItems)
				// Merge into preceding assistant message that has tool calls
				// but empty content (runner records text after tool calls).
				if n := len(msgs); n > 0 {
					if last := msgs[n-1]; last.Role == schema.Assistant && last.Content == "" && len(last.ToolCalls) > 0 {
						last.Content = e.Content
						mergeOpaqueResponseExtra(last, extra)
						continue
					}
				}
				msgs = append(msgs, &schema.Message{Role: schema.Assistant, Content: e.Content, Extra: extra})
			}

		case EntryToolCall:
			tc := schema.ToolCall{
				ID:       e.ToolCallID,
				Function: schema.FunctionCall{Name: e.Name, Arguments: e.Args},
			}
			merged := false
			if n := len(msgs); n > 0 {
				if last := msgs[n-1]; last.Role == schema.Assistant {
					last.ToolCalls = append(last.ToolCalls, tc)
					merged = true
				}
			}
			if !merged {
				msgs = append(msgs, &schema.Message{Role: schema.Assistant, ToolCalls: []schema.ToolCall{tc}})
			}
			if e.Name == "switch_env" {
				type args struct {
					Target string `json:"target"`
				}
				var a args
				if err := json.Unmarshal([]byte(e.Args), &a); err == nil {
					lastTarget = a.Target
				}
			}

		case EntryToolResult:
			msgs = append(msgs, schema.ToolMessage(e.Output, e.ToolCallID, schema.WithToolName(e.Name)))
			if e.Name == "switch_env" {
				if e.Error == "" && lastTarget != "" {
					state.EnvTarget = lastTarget
				}
			}

		case EntryCompact:
			if e.Checkpoint != nil {
				if next, ok := e.Checkpoint.Apply(msgs, e.Summary); ok && len(userTurns) == e.Checkpoint.Users {
					cp := e.Checkpoint
					view := &CheckpointView{Through: userTurns[cp.Covered-1], Before: cp.Before, After: cp.After}
					for _, n := range cp.Preserved {
						view.Preserved = append(view.Preserved, userTurns[n])
					}
					userTurns = append(append([]int(nil), view.Preserved...), userTurns[cp.Covered:]...)
					state.Checkpoint = view
					msgs = next
				}
				continue
			}
			// Replace accumulated history with the compact summary plus the
			// KeptN trailing messages the live agent kept verbatim (the tail
			// entries precede the compact event on disk, so they are already
			// in msgs). Legacy entries have KeptN==0 and keep nothing.
			keep := e.KeptN
			if keep < 0 {
				keep = 0
			}
			if keep > len(msgs) {
				keep = len(msgs)
			}
			tailStart := len(msgs) - keep
			// Don't orphan tool results: walk back so the assistant message
			// carrying the corresponding tool calls is kept too (mirrors
			// agent.findToolBoundary).
			for tailStart > 0 && tailStart < len(msgs) && msgs[tailStart].Role == schema.Tool {
				tailStart--
			}
			remaining := len(CheckpointUsers(msgs[tailStart:]))
			userTurns = userTurns[len(userTurns)-remaining:]
			state.Checkpoint = nil
			msgs = append([]adk.Message{
				&schema.Message{Role: schema.System, Content: e.Summary},
			}, msgs[tailStart:]...)

		case EntryPlanUpdate:
			if state.Plan == nil {
				state.Plan = &PlanSnapshot{}
			}
			state.Plan.Status = e.PlanStatus
			if e.PlanTitle != "" {
				state.Plan.Title = e.PlanTitle
			}
			if e.PlanContent != "" {
				state.Plan.Content = e.PlanContent
			}
			state.Plan.Feedback = e.Feedback

		case EntryTodoSnapshot:
			state.Todos = e.Todos

		case EntryGoalUpdate:
			if e.GoalStatus == "cleared" {
				state.Goal = nil
			} else {
				state.Goal = &GoalSnapshot{
					Objective:  e.GoalObjective,
					Status:     e.GoalStatus,
					TokensUsed: e.GoalTokensUsed,
					CreatedAt:  e.GoalCreatedAt,
					UpdatedAt:  e.GoalUpdatedAt,
				}
			}

		case EntryModeChange:
			state.Mode = e.Mode

		case EntryAgentChange:
			state.Agent = e.Agent

		case EntrySystemPrompt:
			state.SystemPrompt = e.Content
			state.EnvInfo = e.EnvInfo
		}
	}

	state.History = repairDanglingToolCalls(dropOrphanOpaqueAssistantMessages(msgs))
	return state
}

func dropOrphanOpaqueAssistantMessages(messages []adk.Message) []adk.Message {
	filtered := make([]adk.Message, 0, len(messages))
	for _, message := range messages {
		if message != nil && message.Role == schema.Assistant && message.Content == "" &&
			len(message.ToolCalls) == 0 && len(responsemeta.FromExtra(message.Extra)) > 0 {
			continue
		}
		filtered = append(filtered, message)
	}
	return filtered
}

func mergeOpaqueResponseExtra(message *schema.Message, extra map[string]any) {
	if message == nil || len(extra) == 0 {
		return
	}
	items := append(responsemeta.FromExtra(message.Extra), responsemeta.FromExtra(extra)...)
	if normalized := responsemeta.Normalize(items); len(normalized) > 0 {
		if message.Extra == nil {
			message.Extra = make(map[string]any, 1)
		}
		message.Extra[responsemeta.OpaqueItemsExtraKey] = normalized
	}
}

// InterruptedToolOutput is the placeholder content backfilled for tool calls
// whose result never made it to disk (user stop, process kill, or a recording
// gap). It tells the model what happened instead of fabricating an output.
// The runner records the same marker for interrupted calls so live sessions
// and reconstructed history stay identical.
const InterruptedToolOutput = "[Interrupted before result was recorded]"

// repairDanglingToolCalls returns msgs with placeholder tool messages inserted
// so every assistant tool_call is answered by a matching tool message. A
// session recorded mid-run (user stop, process kill) otherwise reconstructs
// into a history the model API rejects: "an assistant message with
// 'tool_calls' must be followed by tool messages responding to each
// 'tool_call_id'".
func repairDanglingToolCalls(msgs []adk.Message) []adk.Message {
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role != schema.Assistant || len(m.ToolCalls) == 0 {
			continue
		}
		// Collect the call IDs answered by the tool messages of this group.
		answered := make(map[string]bool, len(m.ToolCalls))
		j := i + 1
		for j < len(msgs) && msgs[j].Role == schema.Tool {
			answered[msgs[j].ToolCallID] = true
			j++
		}
		var fill []adk.Message
		for _, tc := range m.ToolCalls {
			if !answered[tc.ID] {
				fill = append(fill, schema.ToolMessage(
					InterruptedToolOutput, tc.ID, schema.WithToolName(tc.Function.Name)))
			}
		}
		if len(fill) == 0 {
			continue
		}
		// Insert right after the group's last tool message (or directly after
		// the assistant message when no result was recorded at all).
		msgs = slices.Insert(msgs, j, fill...)
	}
	return msgs
}
