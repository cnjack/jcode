package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cloudwego/eino/adk"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/cnjack/jcode/internal/session"
)

type checkpointModel struct {
	errGenModel
	result string
	inputs [][]adk.Message
	fail   bool
	finish string
}

func (m *checkpointModel) Generate(_ context.Context, input []*schema.Message, _ ...einomodel.Option) (*schema.Message, error) {
	m.inputs = append(m.inputs, input)
	if m.fail {
		return nil, errors.New("offline")
	}
	msg := schema.AssistantMessage(m.result, nil)
	msg.ResponseMeta = &schema.ResponseMeta{FinishReason: m.finish}
	return msg, nil
}

func TestCheckpointTwoCyclesRestoreAndTruncate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	rec, _ := session.NewRecorder(t.TempDir(), "fake", "test")
	defer rec.Close()
	cm := &checkpointModel{result: "Summary intentionally omits original constraints."}
	var history []adk.Message
	appendTurn := func(text string) {
		history = append(history, schema.UserMessage(text), schema.AssistantMessage("ok", nil))
		rec.RecordUser(text)
		rec.RecordAssistant("ok")
	}
	appendTurn("Modify only the docs directory")
	appendTurn("更正，禁止修改 README")
	for i := range 2 {
		for range 6 {
			appendTurn(strings.Repeat("earlier engineering work ", 60))
		}
		appendTurn("recent")
		const current = "keep the whole question"
		rec.RecordUser(current)
		history = append(history, schema.UserMessage(current))
		ctx, view := WithTurnHistory(t.Context(), history, rec)
		mw := NewCheckpointMiddleware(cm, 4096, .5, nil)
		state := &adk.ChatModelAgentState{Messages: append([]adk.Message{schema.SystemMessage("original policy")}, history...)}
		_, out, err := mw.BeforeModelRewriteState(ctx, state, nil)
		if err != nil {
			t.Fatal(err)
		}
		history = view.Replacement(true)
		if len(history) != 6 || out.Messages[0].Content != "original policy" || history[0].Role != schema.User || history[0].Content != "Modify only the docs directory" || history[1].Content != "更正，禁止修改 README" || history[2].Role != schema.Assistant || !strings.Contains(history[2].Content, cm.result) || history[5].Content != current {
			t.Fatalf("bad checkpoint %d (%d messages)", i, len(history))
		}
		for _, m := range cm.inputs[i] {
			if strings.Contains(m.Content, current) && i == 0 {
				t.Fatal("sent current prompt to summary")
			}
		}
		_, _, err = mw.BeforeModelRewriteState(ctx, state, nil)
		if err != nil || len(cm.inputs) != i+1 {
			t.Fatal("repeat summary in one turn")
		}
		entries, err := session.LoadSession(rec.UUID())
		if err != nil {
			t.Fatal(err)
		}
		recovered := session.ReconstructState(entries).History
		if len(recovered) != len(history) {
			t.Fatalf("restore lengths %d != %d", len(recovered), len(history))
		}
		for j, m := range history {
			if m.Content != recovered[j].Content || m.Role != recovered[j].Role {
				t.Fatalf("replay divergence at %d", j)
			}
		}
		history = append(history, schema.AssistantMessage("done", nil))
		rec.RecordAssistant("done")
	}
	if err := rec.TruncateAtUserMessage(3); err != nil {
		t.Fatal(err)
	}
	entries, err := session.LoadSession(rec.UUID())
	if err != nil {
		t.Fatal(err)
	}
	if len(session.ReconstructState(entries).History) != 6 {
		t.Fatal("stale checkpoint after rewind")
	}
}

func TestCheckpointSafeTailAndNoProgress(t *testing.T) {
	history := newTestState(14).Messages
	history[2].Content = strings.Repeat("intermediate text ", 300)
	history = append(history, &schema.Message{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{ID: "tc", Function: schema.FunctionCall{Name: "read"}}}}, schema.ToolMessage("result", "tc"), schema.AssistantMessage("after", nil))
	cm := &checkpointModel{result: "brief"}
	next, _, _, err := CompactHistory(t.Context(), cm, history, nil, 65536)
	if err != nil || len(next) != 9 || len(next[6].ToolCalls) != 1 || next[7].ToolCallID != "tc" || next[8].Content != "after" {
		t.Fatalf("tool tail not kept: %d %v", len(next), err)
	}
	for _, result := range []string{"", strings.Repeat("huge ", 10000), "fail"} {
		cm.result = result
		cm.fail = result == "fail"
		got, _, _, err := CompactHistory(t.Context(), cm, history, nil, 65536)
		if err == nil || len(got) != len(history) || got[0] != history[0] {
			t.Fatalf("summary failure must retain input (error %v)", err)
		}
	}
}

func TestTruncateStrUnicode(t *testing.T) {
	for _, tc := range []struct {
		s, want string
		n       int
	}{{"abc", "ab...", 2}, {"中文测试", "中文...", 2}, {"A🪟B", "A🪟...", 2}, {"你好", "你好", 2}, {"a", "...", -1}} {
		if got := TruncateStr(tc.s, tc.n); got != tc.want || !utf8.ValidString(got) {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
}

func TestCheckpointRejectsPartialInputsAndSummaries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	history := newTestState(14).Messages
	history[2].Content = strings.Repeat("Read-only report. ", 500)
	cm := &checkpointModel{result: "partial", finish: "length"}
	for _, reason := range []string{"length", "content_filter", "tool_calls"} {
		cm.finish = reason
		if got, _, _, err := CompactHistory(t.Context(), cm, history, nil, 8192); err == nil || len(got) != len(history) {
			t.Fatalf("accepted %q", reason)
		}
	}
	cm.finish = "stop"
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, _, err := CompactHistory(canceled, cm, history, nil, 8192); !errors.Is(err, context.Canceled) {
		t.Fatal("accepted canceled summary")
	}
	history[1].ToolCalls = []schema.ToolCall{{ID: "unfinished"}}
	if _, _, _, err := CompactHistory(t.Context(), cm, history, nil, 8192); err == nil || len(cm.inputs) != 3 {
		t.Fatal("sent a partial tool group to the summarizer")
	}
	history[1].ToolCalls = nil
	rec, _ := session.NewRecorder(t.TempDir(), "fake", "test")
	defer rec.Close()
	rec.RecordUser("only surviving message after rewind")
	if got, _, _, err := CompactHistory(t.Context(), cm, history, rec, 8192); err == nil || len(got) != len(history) {
		t.Fatal("accepted divergent journal")
	}
}

func TestCheckpointRetainsImageAndCorrection(t *testing.T) {
	history := newTestState(16).Messages
	history[2].Content = strings.Repeat("Read-only inventory. ", 500)
	history[4].Content = "只修改 doc"
	history[6].UserInputMultiContent = []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeImageURL, Image: &schema.MessageInputImage{MessagePartCommon: schema.MessagePartCommon{MIMEType: "image/png"}}}}
	next, _, _, err := CompactHistory(t.Context(), &checkpointModel{result: "brief"}, history, nil, 65536)
	if err != nil || len(next) != 8 || next[1] != history[4] || next[2] != history[6] || next[3].Role != schema.Assistant {
		t.Fatalf("lost constraints or attachment, history=%d err=%v", len(next), err)
	}
}

func TestCheckpointSmallWindowDoesNotSendOversizedSummary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, oversized := range []string{"tools", "history", "recent"} {
		history := newTestState(14).Messages
		history[2].Content = strings.Repeat("inventory ", 120)
		state := &adk.ChatModelAgentState{Messages: history}
		switch oversized {
		case "tools":
			state.ToolInfos = []*schema.ToolInfo{{Name: "tool", Desc: strings.Repeat("spec", 5000)}}
		case "history":
			history[2].Content = strings.Repeat("inventory ", 2000)
		case "recent":
			history[12].Content = strings.Repeat("cannot summarize current message ", 1000)
		}
		ctx, view := WithTurnHistory(t.Context(), history, nil)
		cm := &checkpointModel{result: "brief"}
		mw := NewCheckpointMiddleware(cm, 4096, .75, nil)
		_, _, err := mw.BeforeModelRewriteState(ctx, state, nil)
		if err == nil || !strings.Contains(err.Error(), "available input 3072") || view.Replacement(true) != nil {
			t.Errorf("unusable window %s: %v", oversized, err)
		}
		if oversized != "recent" && len(cm.inputs) != 0 {
			t.Errorf("sent oversized %s", oversized)
		}
	}
}
