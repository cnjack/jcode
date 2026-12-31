package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cnjack/jcode/internal/toolpolicy"
)

// Sessions in the same process coordinate only while modifying the same
// physical target. A waiting call can be cancelled independently of the owner.
type fileTarget struct{ scope, path string }

type fileLocks struct {
	mu     sync.Mutex
	active map[fileTarget]chan struct{}
}

var mutations = fileLocks{active: make(map[fileTarget]chan struct{})}

func (l *fileLocks) acquire(ctx context.Context, key fileTarget) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		l.mu.Lock()
		done := l.active[key]
		if done == nil {
			done = make(chan struct{})
			l.active[key] = done
			l.mu.Unlock()
			return func() {
				l.mu.Lock()
				delete(l.active, key)
				close(done)
				l.mu.Unlock()
			}, nil
		}
		l.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func fileScope(exec Executor) string {
	switch e := exec.(type) {
	case *DockerExecutor:
		return "docker://" + e.ContainerID()
	case RemoteExecutor:
		return e.ProjectLabel("/")
	default:
		return exec.Label()
	}
}

// For creation, resolve the closest existing parent. A dangling symlink
// isn't a missing file: creating at its textual path could replace the link.
func localTarget(path string) (string, error) {
	parent := path
	for {
		resolved, err := filepath.EvalSymlinks(parent)
		if err == nil {
			suffix, err := filepath.Rel(parent, path)
			if err != nil {
				return "", err
			}
			return filepath.Join(resolved, suffix), nil
		}
		if !os.IsNotExist(err) || parent == filepath.Dir(parent) {
			return "", err
		}
		if _, statErr := os.Lstat(parent); !os.IsNotExist(statErr) {
			return "", err
		}
		parent = filepath.Dir(parent)
	}
}

func mutationTarget(ctx context.Context, exec Executor, path string) (string, error) {
	switch exec.(type) {
	case *LocalExecutor:
		return localTarget(path)
	case *SSHExecutor, *DockerExecutor:
		// Resolve on the execution host. Do not use filepath or os.Stat on a
		// remote path. Preserve spaces and reject ambiguous command output.
		cmd := "p=" + ShellQuote(path) + `
suffix=
while [ ! -e "$p" ]; do
  [ ! -L "$p" ] && [ "$p" != / ] && [ -n "$p" ] || exit 1
  suffix="/${p##*/}$suffix"
  p=${p%/*}
  p=${p:-/}
done
if command -v realpath >/dev/null 2>&1; then
  root=$(realpath "$p") || exit 1
else
  root=$(readlink -f "$p") || exit 1
fi
printf '%s%s\n' "${root%/}" "$suffix"`
		out, _, err := ExecReadOnly(ctx, exec, cmd, "", 10*time.Second)
		if err != nil {
			return "", fmt.Errorf("resolve %s on %s: %w", path, exec.Label(), err)
		}
		target := strings.TrimSuffix(out, "\n")
		if !strings.HasPrefix(target, "/") || strings.ContainsAny(target, "\r\n") {
			return "", fmt.Errorf("cannot resolve file %s on %s", path, exec.Label())
		}
		return target, nil
	default:
		return path, nil
	}
}

type fileMutation struct {
	exec         Executor
	tracker      *FileTracker
	key          fileTarget
	path, target string
	release      func()
}

func (e *Env) beginMutation(ctx context.Context, path string) (*fileMutation, error) {
	target, err := mutationTarget(ctx, e.Exec, path)
	if err != nil {
		return nil, fmt.Errorf("resolve write target %s: %w", path, err)
	}
	key := fileTarget{fileScope(e.Exec), target}
	if !e.IsRemote() && (runtime.GOOS == "windows" || runtime.GOOS == "darwin") {
		key.path = strings.ToLower(target)
	}
	release, err := mutations.acquire(ctx, key)
	if err != nil {
		return nil, err
	}
	return &fileMutation{exec: e.Exec, tracker: e.FileTracker, key: key, path: path, target: target, release: release}, nil
}

// Remote snapshots are scoped to their executor and never enter the local
// filesystem sweep. Content observed in one session cannot authorize another.
func (ft *FileTracker) record(exec Executor, path, target string, data []byte) {
	if ft == nil {
		return
	}
	if _, local := exec.(*LocalExecutor); !local {
		key := fileTarget{fileScope(exec), target}
		hash := contentHash(data)
		ft.mu.Lock()
		ft.remote[key] = hash
		ft.mu.Unlock()
		return
	}
	var mod time.Time
	if info, err := os.Stat(target); err == nil {
		mod = info.ModTime()
	}
	ft.trackRead(target, path, data, mod)
}

func (m *fileMutation) checkConflict(data []byte) error {
	ft := m.tracker
	if ft == nil {
		return nil
	}
	var hash string
	if _, local := m.exec.(*LocalExecutor); !local {
		key := fileTarget{fileScope(m.exec), m.target}
		ft.mu.RLock()
		hash = ft.remote[key]
		ft.mu.RUnlock()
	} else if st, ok := ft.snapshot(m.target); ok {
		hash = st.ContentHash
	}
	if hash == "" {
		return fmt.Errorf("conflict: file %s has not been read yet. Use the read tool to read it before editing or overwriting", m.path)
	}
	if hash != contentHash(data) {
		return fmt.Errorf("conflict: file %s was modified externally since last read. Please re-read the file before editing", m.path)
	}
	return nil
}

// Re-check immediately before dispatch. The lock covers JCode sessions, not
// external processes. A transport failure after dispatch must not be retried.
func (m *fileMutation) commit(ctx context.Context, before, after []byte, create bool) (string, error) {
	var backup string
	if _, local := m.exec.(*LocalExecutor); local && !create && m.tracker != nil {
		backup, _ = m.tracker.CreateBackup(m.target, before)
	}
	target, err := mutationTarget(ctx, m.exec, m.path)
	if err != nil {
		return "", err
	}
	changed := target != m.target
	if !changed && create {
		info, err := m.exec.Stat(ctx, target)
		if err != nil {
			return "", fmt.Errorf("recheck %s before creating: %w", m.path, err)
		}
		changed = info == nil || info.Exists
	} else if !changed {
		current, err := m.exec.ReadFile(ctx, target)
		if err != nil {
			return "", fmt.Errorf("recheck %s before writing: %w", m.path, err)
		}
		changed = !bytes.Equal(current, before)
	}
	if changed {
		return "", fmt.Errorf("conflict: file %s changed during editing. Please re-read the file before retrying", m.path)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := m.exec.WriteFile(ctx, target, after, 0644); err != nil {
		return "", toolErrf("write_failed", hintWriteFailed, "failed to write file %s: %w", m.path, err)
	}
	m.tracker.record(m.exec, m.path, target, after)
	toolpolicy.RecordBatchWrite(ctx, m.key.scope, m.key.path)
	return backup, nil
}
