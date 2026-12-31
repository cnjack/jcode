package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/cnjack/jcode/internal/tools"
)

// Each call needs the contents written by the previous one. Check the tool
// results as well as the final file: a stale read can look like a successful run.
func TestDependentToolsFollowModelOrder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, factory := range []string{"plain", "tool-plan"} {
		t.Run(factory, func(t *testing.T) {
			wd := t.TempDir()
			e := tools.NewEnv(wd, runtime.GOOS)
			path := filepath.Join(wd, "two.txt")
			if err := os.WriteFile(path, []byte("A_OLD\nB_OLD\n"), 0600); err != nil {
				t.Fatal(err)
			}
			read, edit := e.NewReadTool(), e.NewEditTool()
			first := toolCallMessage("before", "read", `{"file_path":"two.txt"}`)
			for _, next := range []*schema.Message{
				toolCallMessage("first", "edit", `{"file_path":"two.txt","old_string":"A_OLD","new_string":"A_NEW"}`),
				toolCallMessage("second", "edit", `{"file_path":"two.txt","old_string":"B_OLD","new_string":"B_NEW"}`),
				toolCallMessage("after", "read", `{"file_path":"two.txt"}`),
			} {
				first.ToolCalls = append(first.ToolCalls, next.ToolCalls...)
			}
			model := &agentToolSearchScriptModel{responses: []*schema.Message{first, schema.AssistantMessage("done", nil)}}
			recorder := &agentToolSearchApprovalRecorder{}
			var ag *adk.ChatModelAgent
			var err error
			if factory == "plain" {
				ag, err = NewAgent(context.Background(), model, []tool.BaseTool{read, edit}, "Update the file.", recorder.approve, nil, nil)
			} else {
				plan := ToolPlan{Direct: []ToolDescriptor{{Name: "read", Tool: read, Exposure: ToolExposureDirect}, {Name: "edit", Tool: edit, Exposure: ToolExposureDirect}},
					Deferred: []ToolDescriptor{{Name: "unused", Tool: &agentToolSearchTestTool{name: "unused"}, Exposure: ToolExposureDeferred}}}
				ag, err = NewAgentWithToolPlan(context.Background(), model, plan, "Update the file.", recorder.approve, nil, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			runAgentToolSearchTest(t, ag)
			written, err := os.ReadFile(path)
			if err != nil || string(written) != "A_NEW\nB_NEW\n" {
				t.Errorf("disk content %q, err %v", written, err)
			}
			results := model.resultsFor("read")
			if len(results) != 2 || !strings.Contains(results[0].content, "A_OLD") || !strings.Contains(results[1].content, "A_NEW") || !strings.Contains(results[1].content, "B_NEW") {
				t.Errorf("read results %#v", results)
			}
			edits := model.resultsFor("edit")
			if len(edits) != 2 || edits[0].callID != "first" || edits[1].callID != "second" || !strings.HasPrefix(edits[0].content, "Successfully ") || !strings.HasPrefix(edits[1].content, "Successfully ") {
				t.Errorf("edits %#v", edits)
			}
			calls := recorder.snapshot()
			if len(calls) != 4 || calls[0].name != "read" || calls[1].name != "edit" || calls[2].name != "edit" || calls[3].name != "read" {
				t.Errorf("approvals %#v", calls)
			}
		})
	}
}

func TestFullWriteCannotUndoAnEditInTheSameBatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	wd := t.TempDir()
	env := tools.NewEnv(wd, runtime.GOOS)
	path := filepath.Join(wd, "both.txt")
	if err := os.WriteFile(path, []byte("A_OLD\nB_OLD\n"), 0600); err != nil {
		t.Fatal(err)
	}
	read := toolCallMessage("before", "read", `{"file_path":"both.txt"}`)
	edit := toolCallMessage("first", "edit", `{"file_path":"both.txt","old_string":"A_OLD","new_string":"A_NEW"}`)
	write := toolCallMessage("stale", "write", `{"file_path":"both.txt","content":"A_OLD\nB_NEW\n"}`)
	edit.ToolCalls = append(edit.ToolCalls, write.ToolCalls...)
	check := toolCallMessage("retry-read", "read", `{"file_path":"both.txt"}`)
	retry := toolCallMessage("retry", "write", `{"file_path":"both.txt","content":"A_NEW\nB_NEW\n"}`)
	model := &agentToolSearchScriptModel{responses: []*schema.Message{read, edit, check, retry, schema.AssistantMessage("done", nil)}}
	ag, err := NewAgent(t.Context(), model, []tool.BaseTool{env.NewReadTool(), env.NewEditTool(), env.NewWriteTool()}, "Update file.", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	runAgentToolSearchTest(t, ag)
	var conflict, retained, updated bool
	for _, result := range model.resultsFor("write") {
		switch result.callID {
		case "stale":
			conflict = strings.Contains(result.content, "conflict:")
		case "retry":
			updated = strings.HasPrefix(result.content, "Wrote ")
		}
	}
	for _, r := range model.resultsFor("read") {
		if r.callID == "retry-read" && strings.Contains(r.content, "A_NEW") && strings.Contains(r.content, "B_OLD") {
			retained = true
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "A_NEW\nB_NEW\n" || !conflict || !retained || !updated {
		t.Fatalf("after retry: disk=%q conflict=%v retained=%v updated=%v err=%v", data, conflict, retained, updated, err)
	}
}

func TestDeniedEditReleasesFollowingRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	env := tools.NewEnv(dir, runtime.GOOS)
	path := filepath.Join(dir, "x")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	batch := toolCallMessage("before", "read", `{"file_path":"x"}`)
	batch.ToolCalls = append(batch.ToolCalls, toolCallMessage("denied", "edit", `{"file_path":"x","old_string":"original","new_string":"denied"}`).ToolCalls...)
	batch.ToolCalls = append(batch.ToolCalls, toolCallMessage("after", "read", `{"file_path":"x"}`).ToolCalls...)
	model := &agentToolSearchScriptModel{responses: []*schema.Message{batch, schema.AssistantMessage("done", nil)}}
	ag, err := NewAgent(t.Context(), model, []tool.BaseTool{env.NewReadTool(), env.NewEditTool()}, "Update file.", func(_ context.Context, name, _ string) (bool, error) { return name == "read", nil }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	runAgentToolSearchTest(t, ag)
	reads, edits := model.resultsFor("read"), model.resultsFor("edit")
	if len(reads) != 2 || !strings.Contains(reads[1].content, "original") || len(edits) != 1 || !strings.Contains(edits[0].content, "rejected by user") {
		t.Fatalf("reads=%v edits=%v", reads, edits)
	}
}
