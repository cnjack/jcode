package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/team"
)

type SubagentTaskStatus string

const (
	TaskStatusPending   SubagentTaskStatus = "pending"
	TaskStatusRunning   SubagentTaskStatus = "running"
	TaskStatusStopping  SubagentTaskStatus = "stopping"
	TaskStatusCompleted SubagentTaskStatus = "completed"
	TaskStatusFailed    SubagentTaskStatus = "failed"
	TaskStatusStopped   SubagentTaskStatus = "stopped"
)

func (s SubagentTaskStatus) Terminal() bool {
	return s == TaskStatusCompleted || s == TaskStatusFailed || s == TaskStatusStopped
}

// SubagentTask is a value snapshot. IDs belong to a single session, survive
// reconnects and are never reused by a replacement engine. Display names are
// not identities. Output is returned only by an explicit result lookup.
type SubagentTask struct {
	mayWrite   bool
	Recent     []ActivityStep     `json:"recent,omitempty"`
	WaitingFor string             `json:"waiting_for,omitempty"`
	ID         string             `json:"id"`
	Kind       string             `json:"kind"`
	Name       string             `json:"name"`
	AgentType  string             `json:"agent_type,omitempty"`
	Model      string             `json:"model,omitempty"`
	Status     SubagentTaskStatus `json:"status"`
	Depth      int                `json:"depth,omitempty"`
	ParentID   string             `json:"parent_id,omitempty"`
	CallID     string             `json:"call_id,omitempty"`
	Background bool               `json:"background,omitempty"`
	Sequence   uint64             `json:"sequence"`
	Steps      int                `json:"steps,omitempty"`
	LastTool   string             `json:"last_tool,omitempty"`
	Tokens     int64              `json:"tokens,omitempty"`
	Output     string             `json:"output,omitempty"`
	Error      string             `json:"error,omitempty"`
	Started    time.Time          `json:"started"`
	Ended      time.Time          `json:"ended,omitzero"`
}

// ActivityStep uses an ordinal for repeated provider IDs. Its bounded
// argument preview restores the visible step after a browser reconnect.
type ActivityStep struct {
	ID    string `json:"id"`
	Index int    `json:"index"`
	Name  string `json:"name"`
	Args  string `json:"args"`
	Done  bool   `json:"done"`
}

// SubagentActivity carries a small, versioned snapshot alongside an optional
// child tool event. StepID disambiguates concurrent calls to the same tool.
type SubagentActivity struct {
	Step     *ActivityStep `json:"step,omitempty"`
	Task     SubagentTask  `json:"task"`
	Event    string        `json:"event"`
	StepID   string        `json:"step_id,omitempty"`
	ToolName string        `json:"tool_name,omitempty"`
	Detail   string        `json:"detail,omitempty"`
}

type SubagentNotification struct {
	TaskID, Name, AgentType string
	Status                  SubagentTaskStatus
	Summary                 string
}

type trackedTask struct {
	SubagentTask
	cancel context.CancelFunc
}

type taskContextKey struct{}

// One manager per session. The manager owns both the cancellation handle
// and the terminal transition. Callbacks are always made outside the lock.
type SubagentTaskManager struct {
	commands                  *BackgroundManager
	teammates                 *team.Manager
	mu                        sync.RWMutex
	tasks                     map[string]*trackedTask
	notifications             []SubagentNotification
	maxParallel, maxCompleted int
	closed                    bool
	planMode                  bool
	changed                   chan struct{}
	observe                   func(SubagentActivity)
}

func NewSubagentTaskManager(maxParallel, maxCompleted int) *SubagentTaskManager {
	return &SubagentTaskManager{
		tasks: make(map[string]*trackedTask), changed: make(chan struct{}),
		maxParallel: maxParallel, maxCompleted: maxCompleted,
	}
}

// NewSessionTasks applies the existing per-project settings. Keep defaults
// bounded even when no subagent block is present.
func NewSessionTasks(cfg *config.SubagentConfig, observe func(SubagentActivity)) *SubagentTaskManager {
	parallel, completed := 4, 32
	if cfg != nil {
		if cfg.MaxParallel > 0 {
			parallel = cfg.MaxParallel
		}
		if cfg.MaxCompleted > 0 {
			completed = cfg.MaxCompleted
		}
	}
	m := NewSubagentTaskManager(parallel, completed)
	m.observe = observe
	return m
}

func (m *SubagentTaskManager) emit(ev SubagentActivity) {
	if m.observe != nil {
		defer func() {
			if recovered := recover(); recovered != nil {
				config.Logger().Printf("[activity] observer failed for task %s: %v", ev.Task.ID, recovered)
			}
		}()
		ev.Task.Output = ""
		ev.Task.Recent = nil
		m.observe(ev)
	}
}

// Submit reserves capacity and publishes a cancellable task atomically.
// Background work outlives Eino's per-tool context, but is explicitly stopped
// on user cancellation and session teardown. Plain calls retain their context.
func (m *SubagentTaskManager) Submit(ctx context.Context, task *SubagentTask, runFn func(context.Context) (string, error), background bool) (string, string, error) {
	m.mu.Lock()
	if m.closed || ctx.Err() != nil {
		m.mu.Unlock()
		return "", "", context.Canceled
	}
	if task.mayWrite && m.planMode {
		m.mu.Unlock()
		return "", "", fmt.Errorf("write-capable delegation is unavailable in plan mode")
	}
	if task.Kind != "flow" && m.maxParallel > 0 && m.delegatedCountLocked() >= m.maxParallel {
		m.mu.Unlock()
		return "", "", fmt.Errorf("max parallel limit (%d) reached", m.maxParallel)
	}
	task.ID = "sub_" + rand.Text()
	task.Started, task.Status, task.Sequence, task.Background = time.Now(), TaskStatusRunning, 1, background
	if task.Kind == "" {
		task.Kind = "subagent"
	}
	if parent, ok := ctx.Value(taskContextKey{}).(string); ok {
		task.ParentID = parent
	}
	if background {
		ctx = context.WithoutCancel(ctx)
	}
	ctx, cancel := context.WithCancel(context.WithValue(ctx, taskContextKey{}, task.ID))
	t := &trackedTask{SubagentTask: *task, cancel: cancel}
	m.tasks[t.ID] = t
	start := SubagentActivity{Task: t.SubagentTask, Event: "start"}
	m.mu.Unlock()
	m.emit(start)
	if background {
		go func() { _, _ = m.run(ctx, t, runFn) }()
		return t.ID, "", nil
	}
	result, err := m.run(ctx, t, runFn)
	return t.ID, result, err
}

func (m *SubagentTaskManager) run(ctx context.Context, t *trackedTask, fn func(context.Context) (string, error)) (result string, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v", v)
		}
		m.mu.Lock()
		switch {
		case t.Status == TaskStatusStopping || ctx.Err() != nil || errors.Is(err, context.Canceled):
			t.Status, t.Error = TaskStatusStopped, "stopped"
			result, err = "", context.Canceled
		case err != nil:
			t.Status, t.Error = TaskStatusFailed, err.Error()
		default:
			t.Status, t.Output = TaskStatusCompleted, result
		}
		t.Ended = time.Now()
		t.Sequence++
		done := SubagentActivity{Task: t.SubagentTask, Event: "done"}
		if t.Background && !m.closed {
			summary := t.Output
			if t.Error != "" {
				summary = "error: " + t.Error
			}
			m.notifications = append(m.notifications, SubagentNotification{
				TaskID: t.ID, Name: t.Name, AgentType: t.AgentType, Status: t.Status, Summary: summary,
			})
		}
		m.evictOldest()
		close(m.changed)
		m.changed = make(chan struct{})
		m.mu.Unlock()
		t.cancel()
		m.emit(done)
	}()
	if err = ctx.Err(); err != nil {
		return "", err
	}
	return fn(ctx)
}

// Report accepts updates only from the task owning this execution context.
func (m *SubagentTaskManager) Report(ctx context.Context, ev SubagentActivity) {
	id, _ := ctx.Value(taskContextKey{}).(string)
	m.mu.Lock()
	t := m.tasks[id]
	if t == nil || t.Status != TaskStatusRunning {
		m.mu.Unlock()
		return
	}
	if ev.Event == "tool_call" {
		t.Steps++
		t.LastTool = ev.ToolName
		if ev.StepID != "" {
			args, _, _ := truncateHeadTail(ev.Detail, 1024, 0)
			step := ActivityStep{ID: ev.StepID, Index: t.Steps, Name: ev.ToolName, Args: args}
			if len(t.Recent) == 32 {
				t.Recent = t.Recent[1:]
			}
			t.Recent = append(t.Recent, step)
			ev.Step = &step
		}
	} else if ev.Event == "tool_result" && ev.StepID != "" {
		for i := len(t.Recent) - 1; i >= 0; i-- {
			if t.Recent[i].ID == ev.StepID && !t.Recent[i].Done {
				t.Recent[i].Done = true
				step := t.Recent[i]
				ev.Step = &step
				break
			}
		}
	}
	if ev.Task.Tokens > t.Tokens {
		t.Tokens = ev.Task.Tokens
	}
	t.Sequence++
	ev.Task = t.SubagentTask
	m.mu.Unlock()
	m.emit(ev)
}

func (m *SubagentTaskManager) Get(id string) (*SubagentTask, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t := m.tasks[id]
	if t == nil {
		return nil, fmt.Errorf("task %q not found", id)
	}
	cp := t.SubagentTask
	cp.Recent = append([]ActivityStep(nil), t.Recent...)
	return &cp, nil
}

func (m *SubagentTaskManager) List(filter SubagentTaskStatus) []*SubagentTask {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*SubagentTask, 0, len(m.tasks))
	for _, t := range m.tasks {
		if filter != "" && t.Status != filter {
			continue
		}
		cp := t.SubagentTask
		cp.Recent = append([]ActivityStep(nil), t.Recent...)
		cp.Output = ""
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

// Wait pins the selected tasks even if a completed task is evicted. Timeout
// returns every current snapshot and never cancels the children.
func (m *SubagentTaskManager) Wait(ctx context.Context, ids []string, all bool) ([]SubagentTask, error) {
	if len(ids) == 0 || len(ids) > 64 {
		return nil, fmt.Errorf("expected 1 to 64 task IDs")
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	refs := make([]*trackedTask, 0, len(ids))
	seen := make(map[string]bool)
	for _, id := range ids {
		t := m.tasks[id]
		if t == nil || seen[id] {
			return nil, fmt.Errorf("unknown or duplicate task %q", id)
		}
		refs = append(refs, t)
		seen[id] = true
	}
	for {
		n := 0
		for _, t := range refs {
			if t.Status.Terminal() {
				n++
			}
		}
		if n == len(refs) || (!all && n > 0) || ctx.Err() != nil {
			out := make([]SubagentTask, 0, len(refs))
			for _, t := range refs {
				copy := t.SubagentTask
				copy.Recent = nil
				out = append(out, copy)
			}
			if n == len(refs) || (!all && n > 0) {
				return out, nil
			}
			return out, ctx.Err()
		}
		changed := m.changed
		m.mu.RUnlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		m.mu.RLock()
	}
}

func (m *SubagentTaskManager) Stop(id string) error {
	m.mu.Lock()
	t := m.tasks[id]
	if t == nil || t.Status.Terminal() {
		m.mu.Unlock()
		return fmt.Errorf("task %q is not running", id)
	}
	if t.Status == TaskStatusStopping {
		m.mu.Unlock()
		return nil
	}
	t.Status = TaskStatusStopping
	t.Sequence++
	ev := SubagentActivity{Task: t.SubagentTask, Event: "stopping"}
	m.mu.Unlock()
	t.cancel()
	m.emit(ev)
	return nil
}

// SetPlanMode closes admission for write-capable delegates before revoking
// existing grants. Previous agent instances may still hold a tool handle.
func (m *SubagentTaskManager) SetPlanMode(plan bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.planMode = plan
	var ids []string
	if plan {
		for _, t := range m.tasks {
			if t.mayWrite && !t.Status.Terminal() {
				ids = append(ids, t.ID)
			}
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		_ = m.Stop(id)
	}
}

func (m *SubagentTaskManager) StopAll() {
	for _, t := range m.List("") {
		if !t.Status.Terminal() {
			_ = m.Stop(t.ID)
		}
	}
}

// Close seals admission before cancelling outstanding children. The caller's
// deadline bounds cleanup if a provider ignores cancellation.
func (m *SubagentTaskManager) Close(ctx context.Context) {
	m.mu.Lock()
	m.closed = true
	m.notifications = nil
	m.mu.Unlock()
	m.StopAll()
	if m.teammates != nil {
		_ = m.teammates.DissolveTeam(ctx)
	}
	if m.commands != nil {
		m.commands.closeAndDrain(ctx)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for m.runningCountLocked() > 0 && ctx.Err() == nil {
		changed := m.changed
		m.mu.RUnlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		m.mu.RLock()
	}
}

func (m *SubagentTaskManager) DrainNotifications() []SubagentNotification {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.notifications
	m.notifications = nil
	return out
}

func (m *SubagentTaskManager) RunningCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.runningCountLocked()
}

func (m *SubagentTaskManager) delegatedCountLocked() int {
	n := 0
	for _, t := range m.tasks {
		if t.Kind == "subagent" && !t.Status.Terminal() {
			n++
		}
	}
	return n
}

func (m *SubagentTaskManager) runningCountLocked() int {
	n := 0
	for _, t := range m.tasks {
		if !t.Status.Terminal() {
			n++
		}
	}
	return n
}

func (m *SubagentTaskManager) evictOldest() {
	if m.maxCompleted <= 0 {
		return
	}
	var oldest *trackedTask
	n := 0
	for _, t := range m.tasks {
		if !t.Status.Terminal() {
			continue
		}
		n++
		if oldest == nil || t.Ended.Before(oldest.Ended) {
			oldest = t
		}
	}
	if n <= m.maxCompleted {
		return
	}
	delete(m.tasks, oldest.ID)
	for i, f := range m.notifications {
		if f.TaskID == oldest.ID {
			m.notifications = append(m.notifications[:i], m.notifications[i+1:]...)
			break
		}
	}
}

// Shutdown is called before a recorder or execution target is released.
func (m *SubagentTaskManager) Shutdown() {
	if m == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m.Close(ctx)
}

// Reset is for the TUI, which reuses an Env and recorder across sessions.
// Do not reuse either while an old worker can still write into the journal.
func (m *SubagentTaskManager) Reset() error {
	if m == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return m.reset(ctx)
}

func (m *SubagentTaskManager) reset(ctx context.Context) error {
	m.Close(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	// A refused resume leaves the same session active. Restore admission
	// without dropping its history or releasing any still-draining slot.
	m.closed = false
	if m.runningCountLocked() != 0 {
		if m.commands != nil {
			m.commands.reopen()
		}
		return fmt.Errorf("waiting for previous session tasks to stop; retry session switch")
	}
	if m.commands != nil {
		if err := m.commands.reset(); err != nil {
			m.commands.reopen()
			return err
		}
	}
	clear(m.tasks)
	return nil
}
