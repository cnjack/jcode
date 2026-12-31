package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestMutationRequiresPreviouslyReadBytes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name, args string
		write      bool
	}{
		{"replace", `{"file_path":"x","old_string":"A","new_string":"a"}`, false},
		{"lines", `{"file_path":"x","old_string":"A","new_string":"a","start_line":1,"end_line":1}`, false},
		{"multiple", `{"file_path":"x","edits":[{"old_string":"A","new_string":"a"}]}`, false},
		{"overwrite", `{"file_path":"x","content":"new"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, sweep := range []bool{false, true} {
				dir := t.TempDir()
				path := filepath.Join(dir, "x")
				env := NewEnv(dir, runtime.GOOS)
				if err := os.WriteFile(path, []byte("A\nB\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := env.NewReadTool().InvokableRun(t.Context(), `{"file_path":"x"}`); err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("A\nC\n"), 0600); err != nil {
					t.Fatal(err)
				}
				stamp := info.ModTime()
				if sweep {
					stamp = stamp.Add(2 * time.Second)
				}
				if err := os.Chtimes(path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
				if sweep && len(env.FileTracker.ScanExternalChanges(10)) != 1 {
					t.Fatal("expected change notification")
				}
				op := env.NewEditTool()
				if tc.write {
					op = env.NewWriteTool()
				}
				result, err := op.InvokableRun(t.Context(), tc.args)
				if err != nil || !strings.Contains(result, "conflict:") {
					t.Errorf("sweep=%v, stale write: %q %v", sweep, result, err)
				}
				if got, err := os.ReadFile(path); err != nil || string(got) != "A\nC\n" {
					t.Errorf("external change overwritten: %q %v", got, err)
				}
			}
		})
	}
}

// An editor can save between a tool's initial read and the final write.
type changingFileExecutor struct {
	Executor
	reads int
}

func (e *changingFileExecutor) ReadFile(ctx context.Context, path string) ([]byte, error) {
	data, err := e.Executor.ReadFile(ctx, path)
	e.reads++
	if e.reads == 2 {
		err = os.WriteFile(path, []byte("A\nexternal\n"), 0600)
	}
	return data, err
}
func TestMutationRechecksBeforeWriting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "x")
	if err := os.WriteFile(path, []byte("A\nB\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env := NewEnv(dir, runtime.GOOS)
	env.Exec = &changingFileExecutor{Executor: env.Exec}
	if _, err := env.NewReadTool().InvokableRun(t.Context(), `{"file_path":"x"}`); err != nil {
		t.Fatal(err)
	}
	out, err := env.NewEditTool().InvokableRun(t.Context(), `{"file_path":"x","old_string":"A","new_string":"a"}`)
	if err == nil && !strings.Contains(out, "conflict:") {
		t.Errorf("missed concurrent change: %q", out)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "A\nexternal\n" {
		t.Fatalf("external save overwritten: %q %v", got, err)
	}
}

func TestMutationLocksIndependentPathsAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		locks := fileLocks{active: make(map[fileTarget]chan struct{})}
		acquire := func(key fileTarget) func() {
			t.Helper()
			unlock, err := locks.acquire(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			return unlock
		}
		key := fileTarget{"a", "/x"}
		unlock := acquire(key)
		acquire(fileTarget{"b", "/x"})()
		acquire(fileTarget{"a", "/y"})()
		ctx, cancel := context.WithCancel(t.Context())
		var waitingErr error
		go func() {
			var release func()
			release, waitingErr = locks.acquire(ctx, key)
			if release != nil {
				release()
				t.Error("two owners of one file")
			}
		}()
		var entered bool
		go func() {
			release, err := locks.acquire(t.Context(), key)
			if err != nil {
				t.Error(err)
				return
			}
			entered = true
			release()
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if entered || !errors.Is(waitingErr, context.Canceled) {
			t.Errorf("cancelled waiter: %v next=%v", waitingErr, entered)
		}
		unlock()
		synctest.Wait()
		if !entered || len(locks.active) != 0 {
			t.Errorf("not released: next=%v active=%d", entered, len(locks.active))
		}
	})
}

func TestMutationCoordinatesAliasesAcrossSessions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "target")
	alias := filepath.Join(dir, "alias")
	if err := os.WriteFile(path, []byte("A B"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, alias); err != nil {
		t.Skip(err)
	}
	a, b := NewEnv(dir, runtime.GOOS), NewEnv(dir, runtime.GOOS)
	readBoth := func() {
		t.Helper()
		for _, e := range []*Env{a, b} {
			if _, err := e.NewReadTool().InvokableRun(t.Context(), `{"file_path":"alias"}`); err != nil {
				t.Fatal(err)
			}
		}
	}
	readBoth()
	first, err := a.beginMutation(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if first != nil {
			first.release()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if other, err := b.beginMutation(ctx, alias); !errors.Is(err, context.DeadlineExceeded) {
		if other != nil {
			other.release()
		}
		t.Fatalf("alias lock not shared: %v", err)
	}
	first.release()
	first = nil
	edit := func(e *Env, args string, want string) {
		t.Helper()
		out, err := e.NewEditTool().InvokableRun(t.Context(), args)
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("edit %s: %q %v", args, out, err)
		}
	}
	edit(a, `{"file_path":"target","old_string":"A","new_string":"a"}`, "Successfully")
	edit(b, `{"file_path":"alias","old_string":"B","new_string":"b"}`, "conflict:")
	readBoth()
	edit(b, `{"file_path":"alias","old_string":"B","new_string":"b"}`, "Successfully")
	if data, err := os.ReadFile(path); err != nil || string(data) != "a b" {
		t.Errorf("alias write: %q %v", data, err)
	}
	if got, err := os.Readlink(alias); err != nil || got != path {
		t.Errorf("lost alias: %q %v", got, err)
	}
}

type namedExecutor struct {
	Executor
	name string
}

func (n namedExecutor) Label() string { return n.name }

func TestMutationRemoteSnapshotsScopedByExecutor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "x")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	e := NewEnv(dir, runtime.GOOS)
	host := namedExecutor{e.Exec, "host-A"}
	e.Exec = host
	if _, err := e.NewReadTool().InvokableRun(t.Context(), `{"file_path":"x"}`); err != nil {
		t.Fatal(err)
	}
	e.Exec = namedExecutor{host.Executor, "host-B"}
	out, err := e.NewWriteTool().InvokableRun(t.Context(), `{"file_path":"x","content":"B"}`)
	if err != nil || !strings.Contains(out, "has not been read") {
		t.Fatalf("used another host's snapshot: %s %v", out, err)
	}
	if err := os.WriteFile(path, []byte("externally saved"), 0600); err != nil {
		t.Fatal(err)
	}
	e.Exec = host
	if len(e.FileTracker.tracked) != 0 || len(e.FileTracker.ScanExternalChanges(10)) != 0 {
		t.Fatal("remote path leaked into local tracker")
	}
	out, err = e.NewWriteTool().InvokableRun(t.Context(), `{"file_path":"x","content":"A"}`)
	if err != nil || !strings.Contains(out, "conflict:") {
		t.Fatalf("stale write: %s %v", out, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "externally saved" {
		t.Errorf("remote change lost: %s %v", got, err)
	}
}
