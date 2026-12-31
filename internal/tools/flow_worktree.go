package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cnjack/jcode/internal/worktree"
)

// treeFiles deliberately offers file operations only. A plain local executor
// would also accept absolute paths into the caller's dirty checkout.
type treeFiles struct {
	root          *os.Root
	dir, platform string
}

func (f *treeFiles) relative(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(f.dir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s is outside the isolated workspace", path)
	}
	var current string
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if strings.EqualFold(part, ".git") {
			return "", errors.New("isolated agents cannot access Git metadata")
		}
		current = filepath.Join(current, part)
		st, err := f.root.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if st.Mode()&os.ModeSymlink != 0 || (!st.IsDir() && !st.Mode().IsRegular()) {
			return "", fmt.Errorf("unsupported link or special file: %s", path)
		}
	}
	return rel, nil
}
func (f *treeFiles) Label() string    { return "worktree:" + f.dir }
func (f *treeFiles) Platform() string { return f.platform }
func (f *treeFiles) Exec(context.Context, string, string, time.Duration) (string, string, error) {
	return "", "", errors.New("shell commands are unavailable in an isolated Flow step")
}
func (f *treeFiles) ReadFile(ctx context.Context, path string) ([]byte, error) {
	rel, err := f.relative(ctx, path)
	if err != nil {
		return nil, err
	}
	return f.root.ReadFile(rel)
}
func (f *treeFiles) Stat(ctx context.Context, path string) (*FileInfo, error) {
	rel, err := f.relative(ctx, path)
	if err != nil {
		return nil, err
	}
	st, err := f.root.Stat(rel)
	if os.IsNotExist(err) {
		return &FileInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	return &FileInfo{Exists: true, IsDir: st.IsDir()}, nil
}
func (f *treeFiles) MkdirAll(ctx context.Context, path string, perm os.FileMode) error {
	rel, err := f.relative(ctx, path)
	if err != nil {
		return err
	}
	return f.root.MkdirAll(rel, perm)
}
func (f *treeFiles) WriteFile(ctx context.Context, path string, data []byte, perm os.FileMode) error {
	rel, err := f.relative(ctx, path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(rel)
	if err := f.root.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if existing, err := f.root.Stat(rel); err == nil {
		perm = existing.Mode().Perm()
	}
	temp := filepath.Join(dir, ".jcode-"+rand.Text())
	out, err := f.root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	defer func() { _ = f.root.Remove(temp) }()
	if _, err = out.Write(data); err == nil {
		err = out.Sync()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.root.Rename(temp, rel)
}

// ListDirectory serves read on directories without exposing a shell.
func (f *treeFiles) ListDirectory(ctx context.Context, path string) (string, error) {
	rel, err := f.relative(ctx, path)
	if err != nil {
		return "", err
	}
	dir, err := f.root.Open(rel)
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	var out strings.Builder
	fmt.Fprintf(&out, "Directory %s\n", path)
	for count := 0; count < 512; count++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		entries, err := dir.ReadDir(1)
		if errors.Is(err, io.EOF) {
			return out.String(), nil
		}
		if err != nil {
			return "", err
		}
		entry := entries[0]
		if strings.EqualFold(entry.Name(), ".git") || (!entry.IsDir() && !entry.Type().IsRegular()) {
			continue
		}
		name := entry.Name()
		if entry.IsDir() {
			name += "/"
		}
		out.WriteString(strconv.Quote(name) + "\n")
	}
	out.WriteString("[directory listing limited to 512 entries]\n")
	return out.String(), nil
}

// FlowWorktrees belongs to one workflow invocation. Close registration and
// drain only in-flight checkout creation, not agents or model calls.
type FlowWorktrees struct {
	mu      sync.Mutex
	closed  bool
	pending sync.WaitGroup
	rows    []string
}

func (f *FlowWorktrees) begin() bool {
	if f == nil {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return false
	}
	f.pending.Add(1)
	return true
}

func (f *FlowWorktrees) finish(r worktree.Record) {
	if f == nil {
		return
	}
	defer f.pending.Done()
	if r.ID == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	row := fmt.Sprintf("%s · %s · %s", r.ID, r.Branch, r.Path)
	if r.Issue != "" {
		row += " · " + r.Issue
	}
	f.rows = append(f.rows, row)
}

func (f *FlowWorktrees) Summary() string {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.pending.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.rows) == 0 {
		return ""
	}
	return "\n\nIsolated workspaces (kept locally)\n" + strings.Join(f.rows, "\n")
}

func (d FlowSpawnDeps) isolatedEnv(ctx context.Context) (*Env, func(), error) {
	if d.Env.IsRemote() {
		return nil, nil, errors.New("worktree isolation requires a local repository root")
	}
	owner := ""
	if d.Env.SessionIDFn != nil {
		owner = d.Env.SessionIDFn()
	}
	if owner == "" && d.Recorder != nil {
		owner = d.Recorder.UUID()
	}
	if owner == "" {
		return nil, nil, errors.New("worktree isolation requires a session owner")
	}
	source := d.Env.ResolvePath(".")
	p, err := worktree.Preview(ctx, source)
	if err != nil {
		return nil, nil, err
	}
	m := worktree.Default()
	if !d.Worktrees.begin() {
		return nil, nil, errors.New("workflow has finished")
	}
	r, err := m.Create(ctx, source, owner, p.Base, "")
	d.Worktrees.finish(r)
	if err != nil {
		return nil, nil, err
	}
	release, err := m.Use(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(r.Path)
	if err != nil {
		release()
		return nil, nil, err
	}
	child := NewEnv(r.Path, d.Env.Exec.Platform())
	child.Depth = d.Env.Depth + 1
	child.Exec = &treeFiles{root: root, dir: r.Path, platform: d.Env.Exec.Platform()}
	return child, func() { _ = root.Close(); release() }, nil
}
