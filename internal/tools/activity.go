package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/flow"
	"github.com/cnjack/jcode/internal/team"
	"github.com/cnjack/jcode/internal/toolpolicy"
)

// The native command and team managers still own their workers and admission.
// Wire these references exactly once while constructing a session.
func (m *SubagentTaskManager) SetActivitySources(commands *BackgroundManager, teammates *team.Manager) {
	if m == nil {
		return
	}
	m.commands = commands
	m.teammates = teammates
}

func commandActivity(task *BgTask) *SubagentTask {
	t := &SubagentTask{ID: task.ID, Kind: "command", Name: "execute", Background: true, Started: task.Started, Ended: task.Ended,
		CallID: task.CallID, Sequence: 1, Status: TaskStatusRunning, Output: task.Output}
	switch task.Status {
	case BgStatusDone:
		t.Status = TaskStatusCompleted
	case BgStatusTimeout:
		t.Status = TaskStatusFailed
		t.Error = "timeout"
	case BgStatusFailed:
		t.Status = TaskStatusFailed
	case BgStatusStopping:
		t.Status = TaskStatusStopping
		t.Sequence = 2
	case BgStatusStopped:
		t.Status = TaskStatusStopped
	}
	if t.Status.Terminal() {
		t.Sequence = 3
	}
	return t
}

func (m *SubagentTaskManager) CommandActivity(id, _, status string) {
	t := m.commands.GetTask(id)
	if t == nil || string(t.Status) != status {
		return
	}
	item := commandActivity(t)
	event := "start"
	if item.Status.Terminal() {
		event = "done"
	} else if item.Status == TaskStatusStopping {
		event = "stopping"
	}
	m.emit(SubagentActivity{Task: *item, Event: event})
}

func (m *SubagentTaskManager) Activities(filter SubagentTaskStatus) []*SubagentTask {
	out := m.List(filter)
	appendItem := func(t *SubagentTask) {
		if filter == "" || t.Status == filter {
			t.Output = ""
			out = append(out, t)
		}
	}
	if m.commands != nil {
		for _, task := range m.commands.ListTasks() {
			appendItem(commandActivity(task))
		}
	}
	if m.teammates != nil {
		for _, mate := range m.teammates.ActivitySnapshots() {
			t := &SubagentTask{Kind: "team", ID: "team_" + mate.ID, Name: mate.Name, AgentType: mate.Role, Model: mate.Model,
				Status: SubagentTaskStatus(mate.Status), Started: mate.Started}
			switch mate.Status {
			case team.StatusKilled:
				t.Status = TaskStatusStopped
			case team.StatusIdle:
				t.Status = TaskStatusPending
				t.WaitingFor = "message"
			}
			appendItem(t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

func (m *SubagentTaskManager) Activity(id string) (*SubagentTask, error) {
	if m.commands != nil && strings.HasPrefix(id, "bg_") {
		if t := m.commands.GetTask(id); t != nil {
			return commandActivity(t), nil
		}
	}
	if strings.HasPrefix(id, "team_") {
		for _, t := range m.Activities("") {
			if t.ID == id {
				return t, nil
			}
		}
	}
	return m.Get(id)
}

func (m *SubagentTaskManager) StopActivity(id string) error {
	if m.commands != nil && strings.HasPrefix(id, "bg_") {
		return m.commands.Stop(id)
	}
	if strings.HasPrefix(id, "team_") {
		return fmt.Errorf("use team controls to manage teammates")
	}
	return m.Stop(id)
}

// TrackFlow preserves the original Flow scheduler, result type and retries.
// Its admission limit is owned by the workflow engine.
func (m *SubagentTaskManager) TrackFlow(spawn flow.SpawnFunc, roles map[string]config.AgentRoleConfig) flow.SpawnFunc {
	if m == nil {
		return spawn
	}
	return func(ctx context.Context, spec flow.AgentSpec) (flow.AgentResult, error) {
		roleName := flowRoleName(spec.AgentType)
		role, custom := roles[roleName]
		task := &SubagentTask{Kind: "flow", Name: spec.Label, AgentType: roleName, Model: spec.Model, CallID: toolpolicy.ToolCallIDFromContext(ctx), mayWrite: custom || roleName != AgentTypeExplore}
		if custom && role.Model != "" {
			task.Model = role.Model
		}
		if task.Name == "" {
			task.Name = "workflow_run"
		}
		var result flow.AgentResult
		_, _, err := m.Submit(ctx, task, func(run context.Context) (string, error) {
			var runErr error
			result, runErr = spawn(run, spec)
			m.Report(run, SubagentActivity{Event: "tokens", Task: SubagentTask{Tokens: result.Tokens}})
			return result.Text, runErr
		}, false)
		return result, err
	}
}
