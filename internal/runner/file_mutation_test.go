package runner

import (
	"testing"

	"github.com/cnjack/jcode/internal/handler"
	"github.com/cnjack/jcode/internal/session"
)

func TestMutationReceipt(t *testing.T) {
	for _, tt := range []struct {
		name, output string
		denied       bool
		code         string
	}{
		{"edit", "conflict: file target was modified externally since last read", false, "file_conflict"},
		{"write", "Tool execution failed: conflict: file x changed during editing", false, "file_conflict"},
		{"write", "Tool execution failed: disk full", false, "file_mutation_failed"},
		{"edit", session.InterruptedToolOutput, false, "write_interrupted"},
		{"edit", "Tool execution was rejected by user", true, ""},
		{"read", "conflict: file x", false, ""},
		{"write", "Wrote target\n+conflict: file x", false, ""},
	} {
		ev := handler.ToolResultEvent{Name: tt.name, Output: tt.output, Denied: tt.denied}
		decorateToolResultEvent(&ev)
		if ev.ErrorCode != tt.code || (ev.Err == nil) != (tt.code == "") || ev.Output != tt.output {
			t.Errorf("%s %s: %+v", tt.name, tt.output, ev)
		}
		if tt.code == "write_interrupted" && ev.Outcome != handler.ToolOutcomeUncertain {
			t.Errorf("interrupted result: %+v", ev)
		}
		if tt.code == "file_conflict" && ev.Outcome != handler.ToolOutcomeFailed {
			t.Errorf("conflict result: %+v", ev)
		}
	}
}
