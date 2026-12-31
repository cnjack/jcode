package tools

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/toolpolicy"
)

// In-memory cap for a background task's output (head+tail, tail-biased so a
// long build/test log keeps its trailing errors); the untruncated output is in
// the task's log file on disk.
const (
	bgOutputHeadBytes = 1500
	bgOutputTailBytes = 2500
)

// --- BackgroundManager ---

// BgTaskStatus represents the state of a background task.
type BgTaskStatus string

const (
	BgStatusRunning  BgTaskStatus = "running"
	BgStatusStopping BgTaskStatus = "stopping"
	BgStatusStopped  BgTaskStatus = "stopped"
	BgStatusDone     BgTaskStatus = "done"
	BgStatusFailed   BgTaskStatus = "failed"
	BgStatusTimeout  BgTaskStatus = "timeout"
)

// BgTask is a single background task.
type BgTask struct {
	CallID      string
	ID          string
	Command     string
	Description string
	Status      BgTaskStatus
	Output      string
	LogPath     string // full-output log on the local disk ("" if unavailable)
	Started     time.Time
	Ended       time.Time
	Timeout     time.Duration // 0 means use default (5 minutes)
}

// BgNotification is a completion notification queued for injection.
type BgNotification struct {
	TaskID  string
	Command string
	Status  BgTaskStatus
	Output  string
	LogPath string
}

// BgNotifier is called on background task lifecycle events.
type BgNotifier func(taskID, command, status string)

// BackgroundManager manages background task execution and notifications.
type BackgroundManager struct {
	cancels       map[string]context.CancelFunc
	mu            sync.Mutex
	tasks         map[string]*BgTask
	notifications []BgNotification
	closed        bool
	draining      chan struct{}
	workers       int
	env           *Env
	notifier      BgNotifier
	storage       *StorageManager
}

// NewBackgroundManager creates a new background task manager.
func NewBackgroundManager(env *Env) *BackgroundManager {
	return &BackgroundManager{
		tasks:   make(map[string]*BgTask),
		cancels: make(map[string]context.CancelFunc),
		env:     env,
	}
}

// SetStorage sets the optional StorageManager for TaskLog integration.
func (bm *BackgroundManager) SetStorage(s *StorageManager) {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	bm.storage = s
}

// SetNotifier sets the callback for TUI notifications.
func (bm *BackgroundManager) SetNotifier(n BgNotifier) {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	bm.notifier = n
}

// Run starts a command in the background and returns immediately.
func (bm *BackgroundManager) Run(ctx context.Context, command string) string {
	bm.mu.Lock()
	if bm.closed || ctx.Err() != nil {
		bm.mu.Unlock()
		return ""
	}
	if bm.workers == 0 {
		bm.draining = make(chan struct{})
	}
	bm.workers++
	taskID := "bg_" + rand.Text()
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	bm.cancels[taskID] = cancel
	task := &BgTask{
		CallID:  toolpolicy.ToolCallIDFromContext(ctx),
		ID:      taskID,
		Command: command,
		Status:  BgStatusRunning,
		Started: time.Now(),
	}
	bm.tasks[taskID] = task
	bm.mu.Unlock()

	config.Logger().Printf("[background] started task %s: %s", taskID, command)

	// Notify TUI of task start.
	bm.mu.Lock()
	notify := bm.notifier
	bm.mu.Unlock()
	if notify != nil {
		notify(taskID, command, string(BgStatusRunning))
	}

	// Detach from parent context so background tasks survive after the
	// caller's request context is cancelled.
	go bm.execute(runCtx, task, bm.env.Exec, bm.env.Pwd(), bm.env.IsRemote())

	return taskID
}

func (bm *BackgroundManager) Stop(id string) error {
	bm.mu.Lock()
	t, cancel := bm.tasks[id], bm.cancels[id]
	if t == nil || cancel == nil {
		bm.mu.Unlock()
		return fmt.Errorf("command %q is not running", id)
	}
	if t.Status == BgStatusStopping {
		bm.mu.Unlock()
		return nil
	}
	t.Status = BgStatusStopping
	notify := bm.notifier
	bm.mu.Unlock()
	cancel()
	if notify != nil {
		notify(id, t.Command, string(BgStatusStopping))
	}
	return nil
}

// closeAndDrain prevents a detached command from delivering its result to
// the next conversation when the TUI reuses a manager.
func (bm *BackgroundManager) closeAndDrain(ctx context.Context) {
	bm.mu.Lock()
	bm.closed = true
	done := bm.draining
	for id, cancel := range bm.cancels {
		bm.tasks[id].Status = BgStatusStopping
		cancel()
	}
	bm.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}

func (bm *BackgroundManager) reopen() {
	bm.mu.Lock()
	bm.closed = false
	bm.mu.Unlock()
}

func (bm *BackgroundManager) reset() error {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	if bm.workers > 0 {
		return fmt.Errorf("waiting for previous commands to stop")
	}
	clear(bm.tasks)
	bm.notifications = nil
	bm.closed = false
	return nil
}

func (bm *BackgroundManager) execute(ctx context.Context, task *BgTask, exec Executor, pwd string, remote bool) {
	defer func() {
		bm.mu.Lock()
		bm.workers--
		if bm.workers == 0 {
			close(bm.draining)
		}
		bm.mu.Unlock()
	}()
	// Spill the full output to a log file on disk. The tasks dir comes from
	// the StorageManager when one was wired via SetStorage, otherwise
	// ~/.jcode/tasks — ConfigDir always resolves (it falls back to the OS temp
	// dir), so the log is available unconditionally.
	bm.mu.Lock()
	storage := bm.storage
	bm.mu.Unlock()

	logDir := filepath.Join(config.ConfigDir(), "tasks")
	if storage != nil {
		logDir = storage.TasksDir()
	}
	taskLog, err := NewTaskLog(logDir, task.ID)
	if err != nil {
		config.Logger().Printf("[background] failed to create task log for %s: %v", task.ID, err)
		taskLog = nil
	}
	if taskLog != nil {
		defer func() { _ = taskLog.Close() }()
		// The log lives on the local disk. Only advertise the path to the
		// model when the executor is local too — over SSH/Docker the command
		// runs remotely and read/grep on a local path would fail.
		if !remote {
			bm.mu.Lock()
			task.LogPath = taskLog.Path()
			bm.mu.Unlock()
		} else {
			config.Logger().Printf("[background] task %s full log (local file): %s", task.ID, taskLog.Path())
		}
	}

	timeout := task.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	stdout, stderr, err := exec.Exec(ctx, task.Command, pwd, timeout)

	var output strings.Builder
	if stdout != "" {
		output.WriteString(stdout)
	}
	if stderr != "" {
		if output.Len() > 0 {
			output.WriteString("\n")
		}
		output.WriteString(stderr)
	}

	// Write full output to TaskLog on disk.
	if taskLog != nil {
		taskLog.Write([]byte(output.String())) //nolint:errcheck
	}

	// Truncate the in-memory output (head+tail) to keep notifications lean;
	// the trailing errors of a long build/test log survive, and the full
	// output remains in the task log.
	result, _, _ := truncateHeadTail(output.String(), bgOutputHeadBytes, bgOutputTailBytes)

	bm.mu.Lock()

	task.Ended = time.Now()
	task.Output = result

	cancel := bm.cancels[task.ID]
	delete(bm.cancels, task.ID)
	switch {
	case task.Status == BgStatusStopping:
		task.Status = BgStatusStopped
	case err != nil:
		if strings.Contains(err.Error(), "timed out") {
			task.Status = BgStatusTimeout
		} else {
			task.Status = BgStatusFailed
		}
	default:
		task.Status = BgStatusDone
	}

	// Cap notifications to prevent unbounded memory growth.
	const maxNotifications = 100
	if !bm.closed && len(bm.notifications) < maxNotifications {
		bm.notifications = append(bm.notifications, BgNotification{
			TaskID:  task.ID,
			Command: task.Command,
			Status:  task.Status,
			Output:  result,
			LogPath: task.LogPath,
		})
	}

	// Keep a bounded in-memory history. Full logs have their own storage policy.
	if len(bm.tasks)-len(bm.cancels) > maxNotifications {
		var oldest *BgTask
		for _, candidate := range bm.tasks {
			if !candidate.Ended.IsZero() && (oldest == nil || candidate.Ended.Before(oldest.Ended)) {
				oldest = candidate
			}
		}
		if oldest != nil {
			delete(bm.tasks, oldest.ID)
		}
	}
	notify := bm.notifier
	if bm.closed {
		notify = nil
	}
	bm.mu.Unlock()

	cancel()
	// Notify TUI of task completion (outside lock).
	if notify != nil {
		notify(task.ID, task.Command, string(task.Status))
	}

	config.Logger().Printf("[background] task %s finished: %s", task.ID, task.Status)
}

// DrainNotifications returns and clears all pending completion notifications.
func (bm *BackgroundManager) DrainNotifications() []BgNotification {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	if len(bm.notifications) == 0 {
		return nil
	}
	notifs := bm.notifications
	bm.notifications = nil
	return notifs
}

// GetTask returns a snapshot of the task's current state.
func (bm *BackgroundManager) GetTask(id string) *BgTask {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	t := bm.tasks[id]
	if t == nil {
		return nil
	}
	copy := *t
	return &copy
}

// ListTasks returns snapshots of all tasks.
func (bm *BackgroundManager) ListTasks() []*BgTask {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	result := make([]*BgTask, 0, len(bm.tasks))
	for _, t := range bm.tasks {
		copy := *t
		result = append(result, &copy)
	}
	return result
}

// RunningCount returns the number of currently running tasks.
func (bm *BackgroundManager) RunningCount() int {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	count := 0
	for _, t := range bm.tasks {
		if t.Status == BgStatusRunning || t.Status == BgStatusStopping {
			count++
		}
	}
	return count
}

// --- check_background tool ---

type bgCheckInput struct {
	TaskID string `json:"task_id"`
}

func (e *Env) NewCheckBackgroundTool(bm *BackgroundManager) tool.InvokableTool {
	info := &schema.ToolInfo{
		Name: "check_background",
		Desc: "Check the status of background tasks. If task_id is provided, shows that task. " +
			"Otherwise lists all tasks with their status.",
		ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
			"task_id": {
				Type: schema.String, Desc: "Optional task ID to check. Omit to list all.", Required: false,
			},
		}),
	}
	return &bgCheckTool{bm: bm, info: info}
}

type bgCheckTool struct {
	bm   *BackgroundManager
	info *schema.ToolInfo
}

func (t *bgCheckTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	return t.info, nil
}

func (t *bgCheckTool) InvokableRun(_ context.Context, argumentsInJSON string, _ ...tool.Option) (string, error) {
	var input bgCheckInput
	if err := json.Unmarshal([]byte(argumentsInJSON), &input); err != nil {
		return "", fmt.Errorf("failed to parse input: %w", err)
	}

	if input.TaskID != "" {
		task := t.bm.GetTask(input.TaskID)
		if task == nil {
			return fmt.Sprintf("No task found with ID %q", input.TaskID), nil
		}
		return formatTask(task), nil
	}

	// List all tasks
	tasks := t.bm.ListTasks()
	if len(tasks) == 0 {
		return "No background tasks.", nil
	}
	var sb strings.Builder
	for _, task := range tasks {
		sb.WriteString(formatTask(task))
		sb.WriteString("\n---\n")
	}
	return sb.String(), nil
}

func formatTask(t *BgTask) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Task %s: %s\n", t.ID, t.Status)
	fmt.Fprintf(&sb, "Command: %s\n", t.Command)
	fmt.Fprintf(&sb, "Started: %s\n", t.Started.Format("15:04:05"))
	if !t.Ended.IsZero() {
		fmt.Fprintf(&sb, "Ended: %s (took %s)\n", t.Ended.Format("15:04:05"), t.Ended.Sub(t.Started).Round(time.Millisecond))
	}
	if t.Output != "" {
		fmt.Fprintf(&sb, "Output:\n%s\n", t.Output)
	}
	// Point at the full log whether or not the in-memory output was truncated,
	// so the model can read/grep the complete output on demand.
	if t.LogPath != "" {
		fmt.Fprintf(&sb, "Full log: %s\n", t.LogPath)
	}
	return sb.String()
}
