package agent

import (
	"testing"

	"github.com/cnjack/jcode/internal/toolpolicy"
)

func TestToolPlanRestrictsBeforeDisclosure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	plan := ToolPlan{Direct: []ToolDescriptor{testDescriptor("read", ToolExposureDirect), testDescriptor("edit", ToolExposureDirect)}, Deferred: []ToolDescriptor{testDescriptor("write", ToolExposureDeferred), testDescriptor("task_list", ToolExposureDeferred)}}
	restricted := plan.Restrict(toolpolicy.Disable([]string{" edit ", "write", "write"}))
	d, f, g, err := executableToolsFromPlan(t.Context(), restricted)
	if err != nil || len(d) != 1 || len(f) != 1 || g.deferred["write"] || !g.deferred["task_list"] || restricted.Direct[0].Name != "read" {
		t.Fatalf("direct=%d deferred=%d names=%v err=%v", len(d), len(f), g.deferred, err)
	}
	noSearch := plan.Restrict(toolpolicy.Disable([]string{ToolSearchReservedName}))
	if len(noSearch.Deferred) != 0 || len(plan.Deferred) != 2 || len(plan.Direct) != 2 || len(noSearch.Direct) != 2 {
		t.Fatal("search or source plan mutated")
	}
}
