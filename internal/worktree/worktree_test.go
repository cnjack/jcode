package worktree

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T) (string, *Manager) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := t.TempDir()
	run(t, root, "init", "-q", "-b", "main")
	put(t, root, "same.txt", "baseline\n")
	run(t, root, "add", ".")
	run(t, root, "-c", "user.name=test", "-c", "user.email=local@example.invalid", "commit", "-qm", "initial")
	return root, New(filepath.Join(home, "managed"))
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
func put(t *testing.T, dir, path, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
func file(t *testing.T, dir, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func begin(t *testing.T, m *Manager, root, name string) Record {
	t.Helper()
	ctx := t.Context()
	p, err := Preview(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Create(ctx, root, "task", p.Base, name)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestIsolationAndRestart(t *testing.T) {
	root, m := fixture(t)
	put(t, root, "same.txt", "index\n")
	run(t, root, "add", ".")
	put(t, root, "same.txt", "handwritten\n")
	put(t, root, "private", "not committed")
	before := run(t, root, "status", "--porcelain")
	index := file(t, root, ".git/index")
	p, err := Preview(t.Context(), root)
	if err != nil || p.Staged != 1 || p.Unstaged != 1 || p.Untracked != 1 {
		t.Fatal(p, err)
	}
	var wg sync.WaitGroup
	results := make(chan Record, 2)
	for _, branch := range []string{"left", "right"} {
		wg.Go(func() {
			r, err := m.Create(t.Context(), root, "task", p.Base, branch)
			if err != nil {
				t.Error(err)
				return
			}
			if b, err := os.ReadFile(filepath.Join(r.Path, "same.txt")); err != nil || string(b) != "baseline\n" {
				t.Error("imported dirty source")
			}
			if _, err := os.Stat(filepath.Join(r.Path, "private")); !os.IsNotExist(err) {
				t.Error("copied untracked file")
			}
			if err := os.WriteFile(filepath.Join(r.Path, "same.txt"), []byte(branch), 0600); err != nil {
				t.Error(err)
			}
			results <- r
		})
	}
	wg.Wait()
	close(results)
	other := New(m.dir)
	rows, err := other.List(t.Context(), root)
	if err != nil || len(rows) != 2 {
		t.Fatal(err, len(rows))
	}
	for r := range results {
		if file(t, r.Path, "same.txt") != r.Branch {
			t.Fatal("overlapping tasks")
		}
		if _, err := other.Move(t.Context(), root, r.ID, "task", true); err == nil {
			t.Fatal("recycled dirty worktree")
		}
	}
	if before != run(t, root, "status", "--porcelain") || file(t, root, ".git/index") != index || run(t, root, "branch", "--show-current") != "main" || file(t, root, "same.txt") != "handwritten\n" {
		t.Fatal("source changed")
	}
}
func TestRecycleOnlyOwnedCleanAndIdle(t *testing.T) {
	root, m := fixture(t)
	r := begin(t, m, root, "job")
	ctx := t.Context()
	if _, err := m.Create(ctx, root, "task", r.Base, "job"); err == nil {
		t.Fatal("branch already occupied")
	}
	if _, err := m.Create(ctx, root, "task", r.Base, "--force"); err == nil {
		t.Fatal("option accepted")
	}
	if _, err := m.Create(ctx, root, "task", strings.Repeat("0", 40), "stale"); err == nil {
		t.Fatal("base moved")
	}
	if _, err := m.Move(ctx, root, r.ID, "other", true); err == nil {
		t.Fatal("wrong owner")
	}
	release, err := m.Use(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Move(ctx, root, r.ID, "task", true); err == nil {
		t.Fatal("still in use")
	}
	release()
	var n atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, err := New(m.dir).Move(ctx, root, r.ID, "task", true); err == nil {
				n.Add(1)
			}
		})
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatal(n.Load())
	}
	recovered, err := m.Move(ctx, root, r.ID, "task", false)
	if err != nil || recovered.Path != r.Path || file(t, r.Path, "same.txt") != "baseline\n" {
		t.Fatal("restore", err)
	}
	run(t, r.Path, "-c", "user.name=test", "-c", "user.email=local@example.invalid", "commit", "--allow-empty", "-qm", "local")
	if _, err := m.Move(ctx, root, r.ID, "task", true); err == nil {
		t.Fatal("unpublished commit")
	}
}

func TestBlockRelocatedAndIgnored(t *testing.T) {
	root, m := fixture(t)
	r := begin(t, m, root, "guarded")
	run(t, root, "config", "core.excludesFile", filepath.Join(root, "exclude"))
	put(t, root, "exclude", "*.tmp\n")
	put(t, r.Path, "valuable.tmp", "saved")
	if _, err := m.Move(t.Context(), root, r.ID, "task", true); err == nil {
		t.Fatal("ignored file")
	}
	relocated := filepath.Join(t.TempDir(), "moved")
	run(t, root, "worktree", "move", r.Path, relocated)
	if runtime.GOOS != "windows" {
		if err := os.Symlink(relocated, r.Path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Move(t.Context(), root, r.ID, "task", true); err == nil {
		t.Fatal("external move")
	}
	if file(t, relocated, "valuable.tmp") != "saved" {
		t.Fatal("file lost")
	}
}

func TestCreateCancellationAndOutsideRoot(t *testing.T) {
	root, m := fixture(t)
	r := begin(t, m, root, "valid")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.Create(ctx, root, "task", r.Base, "cancelled"); err == nil {
		t.Fatal("cancelled creation")
	}
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Preview(t.Context(), nested); err == nil {
		t.Fatal("expanded nested project")
	}
	if _, err := m.Lookup(t.Context(), nested, r.ID); err == nil {
		t.Fatal("changed project")
	}
	if _, err := m.Lookup(t.Context(), root, "../other"); err == nil {
		t.Fatal("unsafe id")
	}
}

func TestWorktreeProcessLease(t *testing.T) {
	if dir := os.Getenv("JCODE_TEST_TREE_DIR"); dir != "" {
		m := New(dir)
		r, err := m.read(os.Getenv("JCODE_TEST_TREE_ID"))
		if err != nil {
			t.Fatal(err)
		}
		release, err := m.Use(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if err := os.WriteFile(filepath.Join(dir, "held"), []byte(r.ID), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Second)
		return
	}
	root, m := fixture(t)
	r := begin(t, m, root, "exclusive")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWorktreeProcessLease$")
	cmd.Env = append(os.Environ(), "JCODE_TEST_TREE_DIR="+m.dir, "JCODE_TEST_TREE_ID="+r.ID)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	for until := time.Now().Add(10 * time.Second); ; {
		if _, err := os.Stat(filepath.Join(m.dir, "held")); err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal("child did not acquire the workspace")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := m.Move(t.Context(), root, r.ID, "task", true); err != errUsed {
		t.Fatal("recycled a running task", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if _, err := m.Move(t.Context(), root, r.ID, "task", true); err != nil {
		t.Fatal(err)
	}
}

func TestRestartAtMoveAndCreationBoundaries(t *testing.T) {
	root, m := fixture(t)
	ctx := t.Context()
	r := begin(t, m, root, "joint/explore")
	dst, err := m.path(r.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	run(t, root, "worktree", "move", r.Path, dst)
	if _, err := m.AcquirePath(ctx, r.Path); err == nil {
		t.Fatal("allowed a turn at stale location")
	}
	reopened := New(m.dir)
	rows, err := reopened.List(ctx, root)
	if err != nil || len(rows) != 1 || !rows[0].Archived || rows[0].Path != dst || rows[0].Issue != "" {
		t.Fatalf("did not recover interrupted move: %+v %v", rows, err)
	}
	if _, err := reopened.AcquirePath(ctx, dst); err == nil {
		t.Fatal("allowed a turn in recycled project")
	}
	if _, err := reopened.Move(ctx, root, r.ID, r.Owner, false); err != nil {
		t.Fatal(err)
	}

	r.GitDir = ""
	r.Issue = "creation incomplete"
	if err := m.save(r); err != nil {
		t.Fatal(err)
	}
	rows, err = reopened.List(ctx, root)
	if err != nil || len(rows) != 1 || rows[0].Issue == "" {
		t.Fatal("lost incomplete project")
	}
	if _, err := reopened.Move(ctx, root, r.ID, r.Owner, true); err == nil {
		t.Fatal("moved incomplete project")
	}
	if file(t, r.Path, "same.txt") != "baseline\n" {
		t.Fatal("unexpected file write")
	}
}

func TestReplacedOwnerCannotBeRecycled(t *testing.T) {
	root, m := fixture(t)
	r := begin(t, m, root, "explore")
	put(t, r.GitDir, "jcode-owner", "someone-else")
	if _, err := m.Move(t.Context(), root, r.ID, r.Owner, true); err == nil {
		t.Fatal("moved someone else's tree")
	}
}

func TestChatMayRepairChangedBranchWithoutAcceptingIt(t *testing.T) {
	root, m := fixture(t)
	r := begin(t, m, root, "recorded")
	for _, args := range [][]string{{"switch", "-c", "different"}, {"switch", "--detach"}} {
		run(t, r.Path, args...)
		release, err := m.AcquirePath(t.Context(), r.Path)
		if err != nil || release == nil {
			t.Fatal(err)
		}
		release()
		if _, err := m.Use(t.Context(), r); err == nil {
			t.Fatal("granted strict lease")
		}
		if _, err := m.Move(t.Context(), root, r.ID, r.Owner, true); err == nil {
			t.Fatal("recycled changed branch")
		}
	}
	put(t, r.GitDir, "jcode-owner", "other")
	if _, err := m.AcquirePath(t.Context(), r.Path); err == nil {
		t.Fatal("lost ownership check")
	}
}
func TestWorktreeOutputCopyBound(t *testing.T) {
	var out capped
	_, err := io.Copy(&out, io.LimitReader(bytes.NewReader(make([]byte, 5<<20)), 5<<20))
	if err == nil || len(out.String()) > 4<<20 {
		t.Fatalf("exceeded output cap: %v", err)
	}
}

func TestWorktreeCreationLockCancellation(t *testing.T) {
	root, m := fixture(t)
	plan, err := Preview(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	_, common, err := repository(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := m.repoLock(t.Context(), common)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	if _, err := m.Create(ctx, root, "owner", plan.Base, "queued"); err == nil || ctx.Err() == nil {
		t.Fatal("did not stop")
	}
}
