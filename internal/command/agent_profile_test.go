package command

import (
	"testing"

	"github.com/cnjack/jcode/internal/agent"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/model"
)

func TestProfileFollowsExecutablePlan(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	cfg := &config.Config{Model: "p/main", DisabledTools: []string{"write", "task_list", "write"}}
	tools := catalogTools("read", "write", "task_list", "task_stop")
	plan, err := buildCommandToolPlan(t.Context(), tools, nil, agent.ToolTransportWeb, agent.ToolModeNormal)
	if err != nil {
		t.Fatal(err)
	}
	for _, dynamic := range []bool{true, false} {
		var p *agent.ToolPlan
		if dynamic {
			p = &plan
		}
		got, err := describeAgent(t.Context(), cfg, nil, 10, model.BackgroundRoles{}, nil, tools, p)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]string{}
		for _, tool := range got.Tools {
			names[tool.Name] = tool.Exposure
		}
		if names["read"] != "direct" || len(got.Disabled) != 2 || names["write"] != "" || names["task_list"] != "" || (names["tool_search"] == "direct") != dynamic || (names["task_stop"] == "deferred") != dynamic {
			t.Fatalf("dynamic %v: %v", dynamic, names)
		}
	}
}
