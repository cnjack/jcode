//go:build darwin || linux

package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestSessionControlStalledPTYReturnsAdmission(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cmd := exec.CommandContext(t.Context(), "sh", "-c", "stty raw -echo && printf ready && exec sleep 9")
	cmd.Dir = home
	pt, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	fd, err := deadlinePTY(pt)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fd.Close() }()
	backend := &localPTYBackend{cmd: cmd, ptmx: fd}
	if err := backend.Resize(80, 25); err != nil {
		t.Fatal(err)
	}
	if err := fd.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 16)
	if n, err := backend.Read(data); err != nil || string(data[:n]) != "ready" {
		t.Fatalf("PTY setup: %q %v", data[:n], err)
	}
	s, a, b := newTaskScopedControlServer(t)
	s.ptyMgr = newPTYManager()
	client := strings.Repeat("a", 64)
	state, _, err := s.controls.change(a.taskID, client, "", controlAction{Action: "join"})
	if err != nil {
		t.Fatal(err)
	}
	id := s.ptyMgr.register(a.taskID, backend)
	s.closeLegacyTerminals(a.taskID)
	s.setActiveEngine(b)
	if s.resolveEngine(a.taskID) != a || s.ptyMgr.get(id) == nil {
		t.Fatal("terminal orphaned before the first message")
	}
	end := s.controls.begin(a.taskID, client, state.Epoch)
	if end == nil {
		t.Fatal("failed to admit PTY input")
	}
	n, err := backend.Write(make([]byte, 1<<20))
	end()
	if !errors.Is(err, os.ErrDeadlineExceeded) || n == 1<<20 {
		t.Fatalf("unbounded write: %d, %v", n, err)
	}
	next := strings.Repeat("b", 64)
	_, _, err = s.controls.change(a.taskID, next, state.Epoch, controlAction{Action: "request"})
	if err != nil {
		t.Fatal(err)
	}
	req, _, err := s.controls.change(a.taskID, client, state.Epoch, controlAction{Action: "status"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.controls.change(a.taskID, client, state.Epoch, controlAction{Action: "allow", RequestID: req.RequestID}); err != nil {
		t.Fatal(err)
	}
	if s.controls.begin(a.taskID, client, state.Epoch) != nil {
		t.Fatal("stale input admitted")
	}
	s.ptyMgr.remove(id)
}

func TestSessionControlExecReleasesBackgroundPipes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	s, _, _ := newTaskScopedControlServer(t)
	ctx := context.Background()
	s.ctxPtr.Store(&ctx)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"command":"sleep 3 &"}`))
	start := time.Now()
	w := httptest.NewRecorder()
	s.handleExec(w, req)
	if time.Since(start) > 2*time.Second || w.Code != 200 {
		t.Fatalf("background pipe retained: %v, %d", time.Since(start), w.Code)
	}
}
