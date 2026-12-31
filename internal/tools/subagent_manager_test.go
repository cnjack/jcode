package tools

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/flow"
)

func TestTaskManager_SyncSubmit(t *testing.T) {
	mgr := NewSubagentTaskManager(5, 10)
	task := &SubagentTask{Name: "sync-test", AgentType: AgentTypeExplore}
	taskID, result, err := mgr.Submit(context.Background(), task, func(ctx context.Context) (string, error) {
		return "hello sync", nil
	}, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if taskID == "" {
		t.Fatal("expected non-empty task ID")
	}
	if result != "hello sync" {
		t.Fatalf("expected 'hello sync', got %q", result)
	}

	got, err := mgr.Get(taskID)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if got.Status != TaskStatusCompleted {
		t.Fatalf("expected completed, got %s", got.Status)
	}
}

func TestTaskManager_SyncSubmitError(t *testing.T) {
	mgr := NewSubagentTaskManager(5, 10)
	task := &SubagentTask{Name: "sync-err", AgentType: AgentTypeExplore}
	_, _, err := mgr.Submit(context.Background(), task, func(ctx context.Context) (string, error) {
		return "", fmt.Errorf("oops")
	}, false)
	if err == nil {
		t.Fatal("expected error")
	}
	got, _ := mgr.Get(task.ID)
	if got.Status != TaskStatusFailed {
		t.Fatalf("expected failed, got %s", got.Status)
	}
	if got.Error != "oops" {
		t.Fatalf("expected 'oops', got %q", got.Error)
	}
}

func TestTaskManager_AsyncSubmit(t *testing.T) {
	mgr := NewSubagentTaskManager(5, 10)
	ch := make(chan struct{})
	task := &SubagentTask{Name: "async-test", AgentType: AgentTypeGeneral}
	taskID, result, err := mgr.Submit(context.Background(), task, func(ctx context.Context) (string, error) {
		<-ch
		return "async result", nil
	}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if taskID == "" {
		t.Fatal("expected non-empty task ID")
	}
	if result != "" {
		t.Fatalf("expected empty result for async, got %q", result)
	}

	// Task should be running.
	got, _ := mgr.Get(taskID)
	if got.Status != TaskStatusRunning {
		t.Fatalf("expected running, got %s", got.Status)
	}

	// Let it finish.
	close(ch)
	time.Sleep(50 * time.Millisecond)

	got, _ = mgr.Get(taskID)
	if got.Status != TaskStatusCompleted {
		t.Fatalf("expected completed, got %s", got.Status)
	}
	if got.Output != "async result" {
		t.Fatalf("expected 'async result', got %q", got.Output)
	}
}

func TestTaskManager_ListByStatus(t *testing.T) {
	mgr := NewSubagentTaskManager(5, 10)
	_, _, _ = mgr.Submit(context.Background(), &SubagentTask{Name: "a"}, func(ctx context.Context) (string, error) {
		return "ok", nil
	}, false)
	_, _, _ = mgr.Submit(context.Background(), &SubagentTask{Name: "b"}, func(ctx context.Context) (string, error) {
		return "", fmt.Errorf("fail")
	}, false)

	all := mgr.List("")
	if len(all) != 2 {
		t.Fatalf("expected 2 tasks, got %d", len(all))
	}
	completed := mgr.List(TaskStatusCompleted)
	if len(completed) != 1 {
		t.Fatalf("expected 1 completed, got %d", len(completed))
	}
	failed := mgr.List(TaskStatusFailed)
	if len(failed) != 1 {
		t.Fatalf("expected 1 failed, got %d", len(failed))
	}
}

func TestTaskManager_StopRunning(t *testing.T) {
	mgr := NewSubagentTaskManager(5, 10)
	ch := make(chan struct{})
	task := &SubagentTask{Name: "stop-me"}
	taskID, _, _ := mgr.Submit(context.Background(), task, func(ctx context.Context) (string, error) {
		<-ctx.Done()
		<-ch
		return "", ctx.Err()
	}, true)

	time.Sleep(20 * time.Millisecond)
	if err := mgr.Stop(taskID); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	close(ch)
	time.Sleep(50 * time.Millisecond)

	got, _ := mgr.Get(taskID)
	if got.Status != TaskStatusStopped {
		t.Fatalf("expected stopped, got %s", got.Status)
	}
}

func TestTaskManager_StopNonRunning(t *testing.T) {
	mgr := NewSubagentTaskManager(5, 10)
	_, _, _ = mgr.Submit(context.Background(), &SubagentTask{Name: "done"}, func(ctx context.Context) (string, error) {
		return "ok", nil
	}, false)
	tasks := mgr.List(TaskStatusCompleted)
	if len(tasks) == 0 {
		t.Fatal("expected at least 1 completed task")
	}
	err := mgr.Stop(tasks[0].ID)
	if err == nil {
		t.Fatal("expected error stopping completed task")
	}
}

func TestTaskManager_DrainNotifications(t *testing.T) {
	mgr := NewSubagentTaskManager(5, 10)
	ch := make(chan struct{})
	_, _, _ = mgr.Submit(context.Background(), &SubagentTask{Name: "notify"}, func(ctx context.Context) (string, error) {
		<-ch
		return "done", nil
	}, true)
	close(ch)
	time.Sleep(50 * time.Millisecond)

	notifs := mgr.DrainNotifications()
	if len(notifs) == 0 {
		t.Fatal("expected at least 1 notification")
	}
	if notifs[0].Status != TaskStatusCompleted {
		t.Fatalf("expected completed notification, got %s", notifs[0].Status)
	}

	// Second drain should be empty.
	notifs2 := mgr.DrainNotifications()
	if len(notifs2) != 0 {
		t.Fatalf("expected 0 notifications after drain, got %d", len(notifs2))
	}
}

func TestTaskManager_MaxParallelLimit(t *testing.T) {
	mgr := NewSubagentTaskManager(1, 10)
	ch := make(chan struct{})
	// First async task takes the slot.
	_, _, _ = mgr.Submit(context.Background(), &SubagentTask{Name: "first"}, func(ctx context.Context) (string, error) {
		<-ch
		return "ok", nil
	}, true)

	time.Sleep(20 * time.Millisecond)

	// Second async should fail due to limit.
	_, _, err := mgr.Submit(context.Background(), &SubagentTask{Name: "second"}, func(ctx context.Context) (string, error) {
		return "ok", nil
	}, true)
	if err == nil {
		t.Fatal("expected max parallel error")
	}

	close(ch)
	time.Sleep(50 * time.Millisecond)
}

// #10: A panic inside a background runFn must not crash the process; the task
// is marked failed with the panic message and a notification is emitted.
func TestTaskManager_AsyncPanicRecovered(t *testing.T) {
	mgr := NewSubagentTaskManager(5, 10)
	task := &SubagentTask{Name: "panics", AgentType: AgentTypeGeneral}
	taskID, _, err := mgr.Submit(context.Background(), task, func(ctx context.Context) (string, error) {
		panic("kaboom")
	}, true)
	if err != nil {
		t.Fatalf("unexpected submit error: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		got, gerr := mgr.Get(taskID)
		if gerr != nil {
			t.Fatalf("Get failed: %v", gerr)
		}
		if got.Status == TaskStatusFailed {
			if !strings.Contains(got.Error, "panic") {
				t.Fatalf("expected panic in task error, got %q", got.Error)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("task never reached failed status, status=%s", got.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}

	notifs := mgr.DrainNotifications()
	if len(notifs) != 1 {
		t.Fatalf("expected 1 notification, got %d", len(notifs))
	}
	if notifs[0].Status != TaskStatusFailed {
		t.Fatalf("expected failed notification, got %s", notifs[0].Status)
	}
	if !strings.Contains(notifs[0].Summary, "panic") {
		t.Fatalf("expected panic in notification summary, got %q", notifs[0].Summary)
	}
}

func TestTaskManager_ConcurrentSubmit(t *testing.T) {
	mgr := NewSubagentTaskManager(10, 50)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, _, _ = mgr.Submit(context.Background(), &SubagentTask{Name: fmt.Sprintf("t%d", n)}, func(ctx context.Context) (string, error) {
				return fmt.Sprintf("result-%d", n), nil
			}, false)
		}(i)
	}
	wg.Wait()
	all := mgr.List("")
	if len(all) != 10 {
		t.Fatalf("expected 10 tasks, got %d", len(all))
	}
}

func TestTaskManagerAtomicAdmissionAndDrain(t *testing.T) {
	mgr := NewSubagentTaskManager(1, 4)
	ready, exit := make(chan struct{}), make(chan struct{})
	entered := make(chan struct{})
	ids := make(chan string, 16)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			<-ready
			id, _, err := mgr.Submit(t.Context(), &SubagentTask{Name: "same"}, func(context.Context) (string, error) {
				close(entered)
				<-exit
				return "late success", nil
			}, true)
			if err == nil {
				ids <- id
			}
		})
	}
	close(ready)
	wg.Wait()
	close(ids)
	if len(ids) != 1 || len(mgr.List("")) != 1 {
		t.Fatalf("admitted %d", len(ids))
	}
	id := <-ids
	<-entered
	for range 2 {
		if err := mgr.Stop(id); err != nil {
			t.Fatal(err)
		}
	}
	state, err := mgr.Get(id)
	if err != nil || state.Status != TaskStatusStopping || mgr.RunningCount() != 1 || len(mgr.DrainNotifications()) > 0 {
		t.Fatalf("early release: %+v %v", state, err)
	}
	if _, _, err = mgr.Submit(t.Context(), &SubagentTask{}, func(context.Context) (string, error) { return "", nil }, true); err == nil {
		t.Fatal("stopping worker lost its slot")
	}
	close(exit)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done, err := mgr.Wait(ctx, []string{id}, true)
	if err != nil || len(done) != 1 || done[0].Status != TaskStatusStopped || done[0].Output != "" {
		t.Fatalf("late success: %+v %v", done, err)
	}
	if len(mgr.DrainNotifications()) != 1 || len(mgr.DrainNotifications()) != 0 || mgr.RunningCount() != 0 {
		t.Fatal("expected one notification and no running tasks")
	}
}

func TestTaskManagerWaitAllAndTeardown(t *testing.T) {
	mgr := NewSubagentTaskManager(2, 2)
	turn, cancelTurn := context.WithCancel(t.Context())
	running := make(chan struct{})
	id, _, err := mgr.Submit(turn, &SubagentTask{}, func(ctx context.Context) (string, error) {
		close(running)
		<-ctx.Done()
		return "", ctx.Err()
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	<-running
	cancelTurn()
	failed, _, err := mgr.Submit(t.Context(), &SubagentTask{}, func(context.Context) (string, error) {
		return "", fmt.Errorf("failed child")
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{id, failed}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	first, err := mgr.Wait(ctx, ids, false)
	if err != nil || first[0].Status != TaskStatusRunning || first[1].Status != TaskStatusFailed {
		t.Fatalf("any %+v %v", first, err)
	}
	expired, expire := context.WithTimeout(ctx, 0)
	defer expire()
	all, err := mgr.Wait(expired, ids, true)
	if err != context.DeadlineExceeded || len(all) != 2 || all[0].Status != TaskStatusRunning {
		t.Fatalf("all returned early %+v %v", all, err)
	}
	mgr.Close(ctx)
	all, err = mgr.Wait(ctx, ids, true)
	if err != nil || all[0].Status != TaskStatusStopped || all[1].Status != TaskStatusFailed {
		t.Fatalf("close %+v %v", all, err)
	}
	if _, _, err = mgr.Submit(ctx, &SubagentTask{}, nil, true); err == nil {
		t.Fatal("closed session accepted task")
	}
}

func TestTaskManagerObserverReentryAndIsolation(t *testing.T) {
	var events []SubagentActivity
	var mgr *SubagentTaskManager
	mgr = NewSessionTasks(nil, func(e SubagentActivity) {
		events = append(events, e)
		_, _ = mgr.Get(e.Task.ID)
	})
	id, _, err := mgr.Submit(t.Context(), &SubagentTask{CallID: "parent"}, func(ctx context.Context) (string, error) {
		mgr.Report(ctx, SubagentActivity{Event: "tool_call", ToolName: "read", StepID: "child"})
		return "private output", nil
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[1].StepID != "child" || events[1].Task.ID != id || events[1].Task.CallID != "parent" || events[2].Task.Sequence != 3 || events[2].Task.Output != "" {
		t.Fatalf("%+v", events)
	}
	if _, err := NewSessionTasks(nil, nil).Get(id); err == nil {
		t.Fatal("cross session lookup")
	}
}

func TestTaskManagerPlanRevokesWritesAndResetIsolatesCommands(t *testing.T) {
	bm := newBgManagerForTest(t)
	m := NewSessionTasks(nil, nil)
	m.SetActivitySources(bm, nil)
	t.Cleanup(m.Shutdown)
	entered := make(chan struct{})
	id, _, err := m.Submit(t.Context(), &SubagentTask{mayWrite: true}, func(ctx context.Context) (string, error) {
		close(entered)
		<-ctx.Done()
		return "late", nil
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	m.SetPlanMode(true)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	tasks, err := m.Wait(ctx, []string{id}, true)
	if err != nil || tasks[0].Status != TaskStatusStopped {
		t.Fatalf("revoke %v %v", tasks, err)
	}
	fn := func(context.Context) (string, error) { return "ok", nil }
	if _, _, err = m.Submit(ctx, &SubagentTask{mayWrite: true}, fn, true); err == nil {
		t.Fatal("write allowed in plan mode")
	}
	if _, _, err = m.Submit(ctx, &SubagentTask{}, fn, false); err != nil {
		t.Fatal(err)
	}
	m.SetPlanMode(false)
	if _, _, err = m.Submit(ctx, &SubagentTask{mayWrite: true}, fn, false); err != nil {
		t.Fatal(err)
	}
	command := bm.Run(ctx, "echo private")
	waitBgTask(t, bm, command)
	if err = m.Reset(); err != nil {
		t.Fatal(err)
	}
	if len(m.Activities("")) != 0 || len(bm.DrainNotifications()) != 0 {
		t.Fatal("previous session leaked")
	}
	m.Shutdown()
	if bm.Run(ctx, "echo detached") != "" {
		t.Fatal("closed manager admitted command")
	}
}

func TestTaskManagerToolSchemasAndResults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	env := NewEnv(t.TempDir(), "linux/amd64")
	m := NewSessionTasks(nil, nil)
	for _, tc := range []struct {
		env  *Env
		mgr  *SubagentTaskManager
		want bool
	}{{env, nil, false}, {env, m, true}, {env.CloneForSubagent(), m, false}} {
		invoke := tc.env.NewSubagentTool(&SubagentDeps{TaskManager: tc.mgr})
		info, err := invoke.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		js, err := info.ToJSONSchema()
		if err != nil {
			t.Fatal(err)
		}
		if (js.Properties.Value("run_in_background") != nil) != tc.want {
			t.Fatalf("unexpected schema for depth %d", tc.env.Depth)
		}
		if !tc.want {
			if _, err := invoke.InvokableRun(t.Context(), `{"name":"review","prompt":"read","run_in_background":true}`); err == nil {
				t.Fatal("unsupported background accepted")
			}
		}
	}
	id, _, err := m.Submit(t.Context(), &SubagentTask{}, func(context.Context) (string, error) { return "child result", nil }, false)
	if err != nil {
		t.Fatal(err)
	}
	get := NewTaskGetTool(m)
	for _, tc := range []struct{ input, want string }{
		{`{"task_id":"ID"}`, `"output":"child result"`},
		{`{"task_ids":["ID"],"wait":"all"}`, `"timed_out":false`},
		{`{"task_ids":["ID"],"wait":"any"}`, `"status":"completed"`},
		{`{"task_id":"ID","task_ids":["ID"]}`, "not both"},
		{`{"task_ids":["ID","ID"]}`, "duplicate"},
		{`{"task_ids":["ID"],"wait":"never"}`, "wait must"},
		{`{"task_id":"ID","timeout_seconds":121}`, "between"},
	} {
		out, err := get.InvokableRun(t.Context(), strings.ReplaceAll(tc.input, "ID", id))
		if err != nil || !strings.Contains(out, tc.want) {
			t.Errorf("%s: %s %v", tc.input, out, err)
		}
	}
}

func TestTaskManagerFlowRevoke(t *testing.T) {
	roles := map[string]config.AgentRoleConfig{"reviewer": {}, "explore": {}}
	for _, role := range []string{"general", "coordinator", " reviewer ", "explore", ""} {
		t.Run(role, func(t *testing.T) {
			m := NewSessionTasks(nil, nil)
			t.Cleanup(m.Shutdown)
			entered := make(chan struct{})
			run := m.TrackFlow(func(ctx context.Context, _ flow.AgentSpec) (flow.AgentResult, error) {
				close(entered)
				<-ctx.Done()
				return flow.AgentResult{}, ctx.Err()
			}, roles)
			result := make(chan error, 1)
			spec := flow.AgentSpec{AgentType: role}
			go func() {
				_, err := run(t.Context(), spec)
				result <- err
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("workflow did not start")
			}
			m.SetPlanMode(true)
			select {
			case err := <-result:
				if err == nil {
					t.Fatal("write-capable workflow survived plan mode")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("workflow did not drain")
			}
			if _, err := run(t.Context(), spec); err == nil {
				t.Fatal("write-capable workflow admitted in plan mode")
			}
			explore := m.TrackFlow(func(context.Context, flow.AgentSpec) (flow.AgentResult, error) {
				return flow.AgentResult{Text: "read"}, nil
			}, nil)
			if got, err := explore(t.Context(), flow.AgentSpec{}); err != nil || got.Text != "read" {
				t.Fatalf("built-in explore %v %v", got, err)
			}
		})
	}
}

func TestTaskManagerDeclinedResetPreservesSession(t *testing.T) {
	bm := newBgManagerForTest(t)
	m := NewSubagentTaskManager(2, 10)
	m.SetActivitySources(bm, nil)
	t.Cleanup(m.Shutdown)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	id, _, err := m.Submit(t.Context(), &SubagentTask{}, func(context.Context) (string, error) {
		close(entered)
		<-release
		return "", nil
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = m.reset(ctx); err == nil {
		t.Fatal("switched while a worker was still draining")
	}
	if task, err := m.Get(id); err != nil || task.Status != TaskStatusStopping {
		t.Fatalf("lost draining task %v %v", task, err)
	}
	if _, _, err = m.Submit(t.Context(), &SubagentTask{}, func(context.Context) (string, error) {
		return "ok", nil
	}, false); err != nil {
		t.Fatal(err)
	}
	command := bm.Run(t.Context(), "echo resumed")
	if command == "" {
		t.Fatal("background manager remained closed")
	}
	waitBgTask(t, bm, command)
}
