package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/tools"
)

func TestActivityScopeAndReconnect(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, a, b := newTaskScopedControlServer(t)
	for _, e := range []*Engine{a, b} {
		e.env = tools.NewEnv(e.pwd, "linux")
		e.env.Subagents = tools.NewSessionTasks(nil, nil)
		t.Cleanup(e.env.Subagents.Shutdown)
	}
	m := b.env.Subagents
	started := make(chan struct{})
	id, _, err := m.Submit(t.Context(), &tools.SubagentTask{CallID: "root", Name: "worker"}, func(ctx context.Context) (string, error) {
		m.Report(ctx, tools.SubagentActivity{Event: "tool_call", StepID: "read", ToolName: "read", Detail: "file-a"})
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	request := func(method, sid, child string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "/api/tasks/"+sid+"/activity", nil)
		r.SetPathValue("id", sid)
		r.SetPathValue("child", child)
		w := httptest.NewRecorder()
		s.handleActivity(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	for _, sid := range []string{"missing", a.taskID} {
		request(http.MethodGet, sid, id, 404)
		request(http.MethodPost, sid, id, 404)
	}
	for range 2 {
		list := request(http.MethodGet, b.taskID, "", 200)
		if !strings.Contains(list, id) || !strings.Contains(list, "file-a") || m.RunningCount() != 1 || s.activeEngine() != a {
			t.Fatalf("unexpected state %s", list)
		}
	}
	request(http.MethodPost, b.taskID, id, 200)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err = m.Wait(ctx, []string{id}, true); err != nil {
		t.Fatal(err)
	}
	if body := request(http.MethodGet, b.taskID, id, 200); !strings.Contains(body, "stopped") {
		t.Fatal(body)
	}
	finished, _, err := m.Submit(ctx, &tools.SubagentTask{Name: "result"}, func(context.Context) (string, error) { return "private text", nil }, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(request(http.MethodGet, b.taskID, "", 200), "private text") || !strings.Contains(request(http.MethodGet, b.taskID, finished, 200), "private text") {
		t.Fatal("unexpected result visibility")
	}
}
