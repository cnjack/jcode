package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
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
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := e.Exec.WriteFile(cancelCtx, path, []byte("bad"), 0600); err == nil {
		t.Fatal("ignored cancellation")
	}
}
