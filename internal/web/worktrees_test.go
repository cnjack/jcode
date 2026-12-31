package web

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cnjack/jcode/internal/tools"
	utils "github.com/cnjack/jcode/internal/util"
	"github.com/cnjack/jcode/internal/worktree"
)

func TestWorktreeEvidenceBindsIndexFilesAndHead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	dir := initGitWorkspace(t, "base")
	changeFixtureGit(t, dir, "commit", "--allow-empty", "-m", "initial")
	ctx := t.Context()
	eng := &Engine{pwd: dir, taskID: "current", env: tools.NewEnv(dir, "local")}
	s := &Server{Engine: eng, tasks: map[string]*Engine{"current": eng}}
	call := func(cmd treeCommand) any {
		t.Helper()
		result, err := s.taskWorktrees(ctx, eng, cmd)
		if err != nil {
			t.Fatal(cmd.Action, err)
		}
		return result
	}
	plan := call(treeCommand{}).(treePreview)
	r := call(treeCommand{Action: "create", Branch: "candidate", Base: plan.Plan.Base}).(worktree.Record)
	file := filepath.Join(r.Path, "index.txt")
	put := func(body string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		change := call(treeCommand{Action: "changes", ID: r.ID}).(*sessionChanges)
		if change.Revision == "" {
			t.Fatal("missing revision")
		}
		return change.Revision
	}
	put("stage one\n")
	changeFixtureGit(t, r.Path, "add", ".")
	put("working\n")
	revision := read()
	for _, action := range []string{"review", "check"} {
		call(treeCommand{ID: r.ID, Action: action, Revision: revision})
	}
	row := call(treeCommand{}).(treePreview).Trees[0]
	if row.Check != revision || row.Review != revision {
		t.Fatal(row)
	}
	put("stage two\n")
	changeFixtureGit(t, r.Path, "add", ".")
	put("working\n")
	newer := read()
	if newer == revision {
		t.Fatal("changed index did not expire acceptance")
	}
	if _, err := s.taskWorktrees(ctx, eng, treeCommand{ID: r.ID, Action: "review", Revision: revision}); err == nil {
		t.Fatal("stale acceptance")
	}
	changeFixtureGit(t, r.Path, "commit", "-m", "moved")
	afterCommit := read()
	if afterCommit == newer {
		t.Fatal("head move was invisible")
	}
	if err := os.WriteFile(filepath.Join(r.Path, "new.bin"), []byte{0, 1, 2}, 0600); err != nil {
		t.Fatal(err)
	}
	if read() == afterCommit {
		t.Fatal("new binary file was invisible")
	}
	if _, err := s.taskWorktrees(ctx, eng, treeCommand{ID: r.ID, Action: "review", Revision: read()}); err == nil {
		t.Fatal("accepted text review of a binary")
	}
	req := httptest.NewRequest("POST", "/api/tasks/current/worktrees", strings.NewReader(`{"action":"create","path":"/outside"}`))
	req.SetPathValue("id", "current")
	w := httptest.NewRecorder()
	s.handleTaskWorktrees(w, req)
	if w.Code != 400 {
		t.Fatal("accepted caller path")
	}
	if err := os.WriteFile(filepath.Join(r.GitDir, "MERGE_HEAD"), []byte(r.Base+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if call(treeCommand{Action: "changes", ID: r.ID}).(*sessionChanges).Revision != "" {
		t.Fatal("allowed review of unresolved merge")
	}
}

func TestWorktreeSnapshotPreservesIndex(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	dir := initGitWorkspace(t, "base")
	changeFixtureGit(t, dir, "commit", "--allow-empty", "-m", "baseline")
	file := filepath.Join(dir, "test")
	if err := os.WriteFile(file, []byte("stage"), 0600); err != nil {
		t.Fatal(err)
	}
	changeFixtureGit(t, dir, "add", ".")
	if err := os.WriteFile(file, []byte("manual"), 0600); err != nil {
		t.Fatal(err)
	}
	index := func() string {
		b, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	before := index()
	ref := utils.GitSnapshot(t.Context(), dir)
	if ref == "" || changeFixtureGit(t, dir, "show", ref+":test") != "manual" || before != index() {
		t.Fatal("snapshot lost the working change or changed the actual index")
	}
}

func TestWorktreeSnapshotSymlinkIndex(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires symlink privilege")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	dir := initGitWorkspace(t, "base")
	changeFixtureGit(t, dir, "commit", "--allow-empty", "-m", "baseline")
	file := filepath.Join(dir, "test")
	if err := os.WriteFile(file, []byte("stage"), 0600); err != nil {
		t.Fatal(err)
	}
	changeFixtureGit(t, dir, "add", ".")
	idx := filepath.Join(dir, ".git", "index")
	if err := os.Rename(idx, idx+".target"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("index.target", idx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("manual"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	ref := utils.GitSnapshot(t.Context(), dir)
	after, err := os.ReadFile(idx)
	if err != nil || ref == "" || changeFixtureGit(t, dir, "show", ref+":test") != "manual" || string(before) != string(after) {
		t.Fatal("lost symlink index snapshot", err)
	}
}
