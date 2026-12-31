package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cnjack/jcode/internal/checks"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/hooks"
	"github.com/cnjack/jcode/internal/tools"
)

func TestTaskChecksAreLocalAndRetryRequiresCurrentOwner(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("JCODE_HOOKS_TRUST_PROJECT", "")
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires sh")
	}
	s, e, other := newTaskScopedControlServer(t)
	defer s.wsBroker.Close()
	e.env = tools.NewEnv(e.pwd, runtime.GOOS)
	other.env = tools.NewEnv(other.pwd, runtime.GOOS)
	set := func(dir, cmd string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(hooks.Config{Checks: []hooks.CheckSpec{{Name: "verify", Command: cmd, Required: true}}})
		if err := os.WriteFile(filepath.Join(dir, "hooks.json"), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	set(config.ConfigDir(), "echo PRIVATE; test -f ok")
	set(filepath.Join(e.pwd, ".jcode"), "exit 5")
	_, specs := hooks.Completion(hooks.NewSessionDispatcher(config.ConfigDir(), e.pwd, e.taskID, nil))
	if len(specs) != 1 || specs[0].Source != "user" {
		t.Fatal("accepted untrusted project check")
	}
	report, err := checks.Run(t.Context(), e.taskID, e.pwd, specs, "")
	if err != nil || !report.Blocked {
		t.Fatal(err)
	}
	client := strings.Repeat("a", 64)
	view, _, err := s.controls.change(e.taskID, client, "", controlAction{Action: "join"})
	if err != nil {
		t.Fatal(err)
	}
	send := func(sid, body, logs string, writer bool, want int) string {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, "/api/tasks/"+sid+"/checks?logs="+logs, strings.NewReader(body))
		r.SetPathValue("id", sid)
		if writer {
			r.Header.Set(sessionHeader, sid)
			r.Header.Set(clientHeader, client)
			r.Header.Set(epochHeader, view.Epoch)
		}
		w := httptest.NewRecorder()
		s.handleTaskChecks(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("want %d got %d %s", want, w.Code, w.Body.String())
		}
		return strings.TrimSpace(w.Body.String())
	}
	if send(other.taskID, "", report.ID, false, 200) != "null" || strings.Contains(send(e.taskID, "", "", false, 200), "PRIVATE") || !strings.Contains(send(e.taskID, "", report.ID, false, 200), "PRIVATE") {
		t.Fatal("unexpected report or log scope")
	}
	body := `{"report_id":"` + report.ID + `"}`
	send(e.taskID, body, "", false, 409)
	send(e.taskID, `{"command":"touch injected","report_id":"`+report.ID+`"}`, "", true, 400)
	send(e.taskID, body+"{}", "", true, 400)
	e.running.Store(true)
	send(e.taskID, body, "", true, 409)
	e.running.Store(false)
	if err := os.WriteFile(filepath.Join(e.pwd, "ok"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var next checks.Report
	if err := json.Unmarshal([]byte(send(e.taskID, body, "", true, 200)), &next); err != nil || next.ID == report.ID || next.Blocked || e.running.Load() || next.Results[0].Log != "" {
		t.Fatal(next, err)
	}
	send(e.taskID, body, "", true, 409)
	set(config.ConfigDir(), "exit 0")
	send(e.taskID, `{"report_id":"`+next.ID+`"}`, "", true, 409)
}
