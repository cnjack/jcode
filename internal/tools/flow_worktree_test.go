package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/worktree"
)

func TestIsolatedFlowBounds(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	e := NewEnv(dir, runtime.GOOS)
	e.Exec = &treeFiles{root: root, dir: dir, platform: runtime.GOOS}
	ctx := t.Context()
	for _, profile := range []string{AgentTypeGeneral, AgentTypeExplore} {
		for _, tool := range flowTools(e, profile) {
			info, err := tool.Info(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if info.Name == "execute" || info.Name == "grep" || profile == AgentTypeExplore && (info.Name == "edit" || info.Name == "write") {
				t.Fatalf("unexpected isolated tool: %s", info.Name)
			}
		}
	}
	if _, _, err := e.Exec.Exec(ctx, "echo test", dir, time.Second); err == nil {
		t.Fatal("allowed shell")
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	blocked := []string{outside, e.ResolvePath("../elsewhere"), e.ResolvePath(".git"), e.ResolvePath(".git/index")}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, e.ResolvePath("link")); err != nil {
			t.Fatal(err)
		}
		blocked = append(blocked, e.ResolvePath("link"))
	}
	for _, path := range blocked {
		if err := e.Exec.WriteFile(ctx, path, []byte("bad"), 0600); err == nil {
			t.Errorf("wrote %s", path)
		}
		if _, err := e.Exec.ReadFile(ctx, path); err == nil {
			t.Errorf("read %s", path)
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatal("escaped")
	}
	path := e.ResolvePath("new/file")
	if err := e.Exec.WriteFile(ctx, path, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.Exec.WriteFile(ctx, path, []byte("two"), 0600); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "two" {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	listing, err := e.NewReadTool().InvokableRun(ctx, `{"file_path":"."}`)
	if err != nil || !strings.Contains(listing, "new/") || strings.Contains(listing, ".git") || strings.Contains(listing, `"link"`) {
		t.Fatalf("unsafe listing %q: %v", listing, err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := e.Exec.WriteFile(cancelCtx, path, []byte("bad"), 0600); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestIsolatedFlowSummaryWaitsForInterruptedCreation(t *testing.T) {
	trees := &FlowWorktrees{}
	if !trees.begin() {
		t.Fatal("registration closed early")
	}
	ready := make(chan string, 1)
	go func() { ready <- trees.Summary() }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		trees.mu.Lock()
		closed := trees.closed
		trees.mu.Unlock()
		if closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("summary did not close admission")
		}
		time.Sleep(time.Millisecond)
	}
	if trees.begin() {
		t.Fatal("allowed checkout after summary")
	}
	select {
	case <-ready:
		t.Fatal("omitted in-flight checkout")
	default:
	}
	trees.finish(worktree.Record{ID: "partial", Path: "/kept", Issue: "incomplete"})
	select {
	case result := <-ready:
		if !strings.Contains(result, "/kept") || !strings.Contains(result, "incomplete") {
			t.Fatal(result)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hung waiting for checkout")
	}
}
