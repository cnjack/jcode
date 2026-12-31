package web

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/tools"
	"github.com/cnjack/jcode/internal/worktree"
)

func TestReviewSnapshotAndExecutionEvidence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires make and bash")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := initGitWorkspace(t, "base")
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("Makefile", "test:\n\t@echo checked\nlint:\n\t@exit 1\ncheck:\n\t@echo changed >> file\n")
	changeFixtureGit(t, dir, "add", ".")
	changeFixtureGit(t, dir, "commit", "-m", "fixture")
	rec, err := session.NewRecorder(dir, "example", "test")
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	rec.RecordUser("review")
	id := rec.UUID()
	env := tools.NewEnv(dir, "linux/amd64")
	s := NewServer(&ServerConfig{Pwd: dir, Env: env, Recorder: rec})
	eng := s.Engine
	read := func() *reviewSnapshot {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/sessions/"+id+"/changes?review=1", nil)
		req.SetPathValue("id", id)
		w := httptest.NewRecorder()
		s.handleSessionChanges(w, req)
		snap := reviewSnapshot{sessionChanges: &sessionChanges{}}
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &snap) != nil || snap.sessionChanges == nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return &snap
	}
	exec := env.NewExecuteTool(nil)
	run := func(command string) {
		t.Helper()
		args, _ := json.Marshal(tools.ExecuteInput{Command: command})
		if _, err := exec.InvokableRun(t.Context(), string(args)); err != nil {
			t.Fatal(err)
		}
	}
	put("file", "a\n")
	before := read()
	if before.Revision == "" || len(before.Checks) != 0 {
		t.Fatalf("%+v", before)
	}
	run("make test")
	run("make lint")
	run("make test && echo invalid")
	snapshot := read()
	if len(snapshot.Checks) != 2 || snapshot.Checks[0].Before != snapshot.Revision || snapshot.Checks[0].After != snapshot.Revision || snapshot.Checks[0].ExitCode != 0 || snapshot.Checks[1].ExitCode == 0 {
		t.Fatal(snapshot.Checks)
	}
	if !eng.reviewCurrent(t.Context(), snapshot.Revision) {
		t.Fatal("lost valid revision")
	}
	run("make check")
	mutated := read()
	if len(mutated.Checks) != 3 || mutated.Checks[2].Before == mutated.Checks[2].After || mutated.Revision == snapshot.Revision || eng.reviewCurrent(t.Context(), snapshot.Revision) {
		t.Fatal("stale check or review accepted")
	}
	changeFixtureGit(t, dir, "add", "file")
	put("file", "abc")
	latest := read()
	put("file", "def")
	changeFixtureGit(t, dir, "add", "file")
	put("file", "abc")
	if eng.reviewCurrent(t.Context(), latest.Revision) {
		t.Fatal("lost staged-only change")
	}
}

func TestReviewRejectsStaleDraftAtAdmission(t *testing.T) {
	s := stubFactoryServer(t)
	dir := initGitWorkspace(t, "base")
	changeFixtureGit(t, dir, "commit", "--allow-empty", "-m", "start")
	eng, err := s.buildLocalEngine("review-task", dir, "build")
	if err != nil {
		t.Fatal(err)
	}
	defer eng.recorder.Close()
	eng.env = tools.NewEnv(dir, "linux/amd64")
	s.setActiveEngine(eng)
	scope, err := s.deliveryScope()
	if err != nil {
		t.Fatal(err)
	}
	original, err := inspectReview(t.Context(), eng.taskID, dir)
	if err != nil || original.Revision == "" {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new"), []byte("fresh"), 0600); err != nil {
		t.Fatal(err)
	}
	req := chatRequest{SessionID: eng.taskID, Scope: scope, MessageID: "draft-review", Message: "review request", Mode: "build", ReviewRevision: original.Revision}
	data, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	s.handleChat(w, httptest.NewRequest("POST", "/api/chat", bytes.NewReader(data)))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "review_changed") || eng.running.Load() {
		t.Fatal(w.Code, w.Body.String())
	}
	if r, ok := s.checkDelivery(httptest.NewRecorder(), &req); !ok || r == nil {
		t.Fatal("consumed a stale draft")
	}
}

func TestReviewUsesIsolatedBaseline(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	dir := initGitWorkspace(t, "base")
	changeFixtureGit(t, dir, "commit", "--allow-empty", "-m", "start")
	p, err := worktree.Preview(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := worktree.Default().Create(t.Context(), dir, "s", p.Base, "isolated")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.Path, "file"), []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	ordinary, err := inspectReview(t.Context(), "s", r.Path)
	if err != nil {
		t.Fatal(err)
	}
	isolated, err := treeChanges(t.Context(), "s", r)
	if err != nil || isolated.Revision == "" || isolated.Revision != ordinary.Revision {
		t.Fatal("review surfaces disagree", err)
	}
}
