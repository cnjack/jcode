package checks

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/filelock"
	"github.com/cnjack/jcode/internal/hooks"
	"github.com/cnjack/jcode/internal/session"
)

func testScope(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires sh")
	}
	return t.TempDir()
}

func TestRequiredAdvisoryAndReplay(t *testing.T) {
	cwd := testScope(t)
	ctx := t.Context()
	specs := []hooks.CheckSpec{
		{Name: "test", Required: true, Source: "user", Command: "test -f ok"},
		{Name: "lint", Source: "project", Command: "echo LOCAL_ONLY >&2; exit 7"},
	}
	if got, err := Latest(ctx, "one", cwd, specs); err != nil || got != nil {
		t.Fatal(got, err)
	}
	r, err := Run(ctx, "one", cwd, specs, "")
	if err != nil || !r.Blocked || r.Results[0].Status != "failed" || r.Results[1].Status != "failed" || r.Results[1].Log != "LOCAL_ONLY" || strings.Contains(r.Summary(), "LOCAL_ONLY") {
		t.Fatal(r, err)
	}
	path, err := session.CheckReportPath("one")
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm()&0077 != 0 {
		t.Fatal(st, err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "ok"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Latest(ctx, "one", cwd, specs)
	if err != nil || !got.CanRetry || got.ID != r.ID || !got.Stale || !got.Blocked {
		t.Fatal(got, err)
	}
	second, err := Run(ctx, "one", cwd, specs, r.ID)
	if err != nil || second.ID == r.ID || second.Blocked || second.Results[0].Status != "passed" || second.Results[1].Status != "failed" {
		t.Fatal(second, err)
	}
	if _, err := Run(ctx, "one", cwd, specs, r.ID); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if got, err := Latest(ctx, "one", cwd, specs); err != nil || got.Blocked || got.Stale || !got.CanRetry {
		t.Fatal(got, err)
	}
	if got, err := Latest(ctx, "one", t.TempDir(), specs); err != nil || got != nil {
		t.Fatal(got, err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "ok"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := Latest(ctx, "one", cwd, specs); err != nil || !got.Blocked || got.Results[0].Status != "changed" {
		t.Fatal(got, err)
	}
	specs[0].Source = "local"
	if got, err := Latest(ctx, "one", cwd, specs); err != nil || got.CanRetry || !got.Blocked {
		t.Fatal(got, err)
	}
	if _, err := Run(ctx, "one", cwd, specs, second.ID); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

func TestCheckLimitsAndIncompleteEvidence(t *testing.T) {
	cwd := testScope(t)
	specs := []hooks.CheckSpec{
		{Name: "loud", Required: true, Command: "head -c 1000000 /dev/zero"},
		{Name: "skip", Required: true, Command: "exit 77"},
		{Name: "timeout", Required: true, Command: "sleep 10", Timeout: 1},
		{Name: "bad", Required: true, Command: "", Timeout: -1},
		{Name: "elsewhere", Required: true, Directory: t.TempDir(), Command: "touch wrong"},
	}
	r, err := Run(t.Context(), "one", cwd, specs, "")
	if err != nil || !r.Blocked {
		t.Fatal(err)
	}
	for i, want := range []string{"passed", "skipped", "timeout", "invalid", "invalid"} {
		if r.Results[i].Status != want {
			t.Fatalf("%d %s", i, r.Results[i].Status)
		}
	}
	if n := len(r.Results[0].Log); n < maxLog || n > maxLog+5 {
		t.Fatal(n)
	}
	path, _ := session.CheckReportPath("one")
	r.Finished = ""
	r.Blocked = false
	if err := save(path, r); err != nil {
		t.Fatal(err)
	}
	if got, err := Latest(t.Context(), "one", cwd, specs); err != nil || !got.Blocked || got.Results[0].Status != "unknown" {
		t.Fatal(err)
	}
	if _, err := Run(t.Context(), "../two", cwd, specs, ""); err == nil {
		t.Fatal("invalid session")
	}
	if _, err := Run(t.Context(), "two", cwd, make([]hooks.CheckSpec, 17), ""); !errors.Is(err, ErrBlocked) {
		t.Fatal(err)
	}
	r, err = Run(t.Context(), "changed", cwd, []hooks.CheckSpec{{Name: "edit", Command: "echo change >file", Required: true}}, "")
	if err != nil || !r.Blocked || r.Results[0].Status != "changed" {
		t.Fatal(r, err)
	}
}

func TestConcurrentAndCancelledChecks(t *testing.T) {
	cwd := testScope(t)
	marker := filepath.Join(os.Getenv("HOME"), "marker")
	specs := []hooks.CheckSpec{{Name: "test", Required: true, Command: "touch \"$HOME/marker\"; sleep 15"}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := Run(ctx, "same", cwd, specs, ""); done <- err }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("check did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := Run(t.Context(), "same", cwd, specs, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("concurrent retry = %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not stop check")
	}
	if got, err := Latest(t.Context(), "same", cwd, specs); err != nil || !got.Blocked || got.Results[0].Status != "cancelled" {
		t.Fatal(got, err)
	}
}

func TestGitIndexAndWorkingCopy(t *testing.T) {
	cwd := testScope(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = cwd
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(b))
		}
	}
	put := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	put(".gitignore", "output\n")
	put("file", "abc")
	a := revision(t.Context(), cwd)
	put("output", "cache")
	if a == "" || revision(t.Context(), cwd) != a {
		t.Fatal("missing version or included ignored file")
	}
	git("add", "file")
	b := revision(t.Context(), cwd)
	put("file", "ABC")
	c := revision(t.Context(), cwd)
	if b == "" || b == a || c == "" || c == b {
		t.Fatal("missed index or same-size working copy change")
	}
}

func TestDeletingSessionAlsoRemovesLocalOutput(t *testing.T) {
	dir := testScope(t)
	recorder, err := session.NewRecorder(dir, "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	recorder.RecordUser("test")
	sid := recorder.UUID()
	recorder.Close()
	if _, err := Run(t.Context(), sid, dir, []hooks.CheckSpec{{Name: "test", Command: "echo PRIVATE"}}, ""); err != nil {
		t.Fatal(err)
	}
	path, _ := session.CheckReportPath(sid)
	lock, ok, err := filelock.Try(path + ".lock")
	if err != nil || !ok {
		t.Fatal("lock", err)
	}
	if deleted, err := session.DeleteSessionByUUID(sid); deleted || err == nil {
		t.Fatal("deleted running check")
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if deleted, err := session.DeleteSessionByUUID(sid); !deleted || err != nil {
		t.Fatal("delete", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("left local output behind")
	}
}
