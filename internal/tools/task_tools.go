package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

// ---------------------------------------------------------------------------
// task_list
// ---------------------------------------------------------------------------

type taskListInput struct {
	StatusFilter string `json:"status_filter"`
}

// TaskTools exposes lookup and bounded waits in plan mode. Stopping a
// task changes session state and goes through the normal approval path.
func (m *SubagentTaskManager) TaskTools(plan bool) []tool.BaseTool {
	if m == nil {
		return nil
	}
	result := []tool.BaseTool{NewTaskListTool(m), NewTaskGetTool(m)}
	if !plan {
		result = append(result, NewTaskStopTool(m))
	}
	return result
}

// NewTaskListTool creates the task_list tool.
func NewTaskListTool(mgr *SubagentTaskManager) tool.InvokableTool {
	return &taskListTool{mgr: mgr}
}

type taskListTool struct {
	mgr *SubagentTaskManager
}

func (t *taskListTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{
		Name: "task_list",
		Desc: "List session activity including delegated agents, workflows, commands and teammates. Optionally filter by status: pending, running, stopping, completed, failed, stopped.",
		ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
			"status_filter": {
				Type: schema.String,
				Desc: "Filter by status (optional). One of: pending, running, stopping, completed, failed, stopped.",
			},
		}),
	}, nil
}

func (t *taskListTool) InvokableRun(_ context.Context, argumentsInJSON string, _ ...tool.Option) (string, error) {
	var input taskListInput
	if argumentsInJSON != "" {
		_ = json.Unmarshal([]byte(argumentsInJSON), &input)
	}
	tasks := t.mgr.Activities(SubagentTaskStatus(input.StatusFilter))
	for _, task := range tasks {
		task.Recent = nil
	}
	data, _ := json.Marshal(tasks)
	return string(data), nil
}

// ---------------------------------------------------------------------------
// task_get
// ---------------------------------------------------------------------------

type taskGetInput struct {
	TaskID  string   `json:"task_id"`
	TaskIDs []string `json:"task_ids"`
	Wait    string   `json:"wait"`
	Timeout int      `json:"timeout_seconds"`
}

// NewTaskGetTool creates the task_get tool.
func NewTaskGetTool(mgr *SubagentTaskManager) tool.InvokableTool {
	return &taskGetTool{mgr: mgr}
}

type taskGetTool struct {
	mgr *SubagentTaskManager
}

func (t *taskGetTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{
		Name: "task_get",
		Desc: "Read any task by ID. Group lookups and waits accept delegated agent and flow IDs only. A timeout returns partial status and does not stop work. Do not claim completion while tasks are running or stopping.",
		ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
			"task_id": {
				Type: schema.String, Desc: "Single task ID. Supply this or task_ids.",
			},
			"task_ids": {
				Type: schema.Array, ElemInfo: &schema.ParameterInfo{Type: schema.String}, Desc: "One to 64 distinct task IDs.",
			},
			"wait": {
				Type: schema.String, Enum: []string{"none", "any", "all"}, Desc: "none (default) returns now. any waits for the first terminal task. all waits for every result, including failures.",
			},
			"timeout_seconds": {
				Type: schema.Integer, Desc: "1 to 120 seconds for any/all (default 30).",
			},
		}),
	}, nil
}

func (t *taskGetTool) InvokableRun(ctx context.Context, argumentsInJSON string, _ ...tool.Option) (string, error) {
	var input taskGetInput
	if err := json.Unmarshal([]byte(argumentsInJSON), &input); err != nil {
		return fmt.Sprintf("failed to parse input: %v", err), nil
	}
	if input.TaskID != "" && len(input.TaskIDs) > 0 {
		return "supply task_id or task_ids, not both", nil
	}
	if input.Timeout < 0 || input.Timeout > 120 {
		return "timeout_seconds must be between 1 and 120", nil
	}
	if input.TaskID != "" && (input.Wait == "" || input.Wait == "none") {
		task, err := t.mgr.Activity(input.TaskID)
		if err != nil {
			return fmt.Sprintf("error: %v", err), nil
		}
		task.Recent = nil
		data, _ := json.Marshal(task)
		return string(data), nil
	}
	if input.TaskID != "" {
		input.TaskIDs = []string{input.TaskID}
	}
	if len(input.TaskIDs) == 0 {
		return "task_id or task_ids is required", nil
	}
	if input.Timeout == 0 {
		input.Timeout = 30
	}
	timeout := time.Duration(input.Timeout) * time.Second
	switch input.Wait {
	case "", "none":
		timeout = 0
	case "all", "any":
	default:
		return "wait must be none, any or all", nil
	}
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tasks, err := t.mgr.Wait(wait, input.TaskIDs, input.Wait != "any")
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("error: %v", err), nil
	}
	if input.TaskID != "" {
		data, _ := json.Marshal(tasks[0])
		return string(data), nil
	}
	data, _ := json.Marshal(map[string]any{"tasks": tasks, "timed_out": err != nil && timeout > 0})
	return string(data), nil
}

// ---------------------------------------------------------------------------
// task_stop
// ---------------------------------------------------------------------------

type taskStopInput struct {
	TaskID string `json:"task_id"`
}

// NewTaskStopTool creates the task_stop tool.
func NewTaskStopTool(mgr *SubagentTaskManager) tool.InvokableTool {
	return &taskStopTool{mgr: mgr}
}

type taskStopTool struct {
	mgr *SubagentTaskManager
}

func (t *taskStopTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{
		Name: "task_stop",
		Desc: "Request cancellation of a delegated task, workflow step or background command by ID. Use team controls for teammates.",
		ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
			"task_id": {
				Type: schema.String, Desc: "The task ID to stop", Required: true,
			},
		}),
	}, nil
}

func (t *taskStopTool) InvokableRun(_ context.Context, argumentsInJSON string, _ ...tool.Option) (string, error) {
	var input taskStopInput
	if err := json.Unmarshal([]byte(argumentsInJSON), &input); err != nil {
		return fmt.Sprintf("failed to parse input: %v", err), nil
	}
	if input.TaskID == "" {
		return "task_id is required", nil
	}
	if err := t.mgr.StopActivity(input.TaskID); err != nil {
		return fmt.Sprintf("error: %v", err), nil
	}
	return fmt.Sprintf("task %s cancellation requested", input.TaskID), nil
}
