package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cnjack/jcode/internal/handler"
	"github.com/cnjack/jcode/internal/tools"
)

// A grant belongs to the invocation after hook rewrites. Only digests live in
// the approval path. File contents and browser URLs never enter a transport.
type approvalTarget struct {
	Call                [32]byte
	CWD, Location, View string
	Files               [][32]byte
	Apps                []string
}

func (s *ApprovalState) target(ctx context.Context, name, args string) (approvalTarget, error) {
	s.mu.Lock()
	work, origin, apps := s.workpath, s.browserOrigin, s.computerTargets
	s.mu.Unlock()
	t := approvalTarget{Call: sha256.Sum256([]byte(name + "\x00" + args)), CWD: work}
	if ctx.Err() != nil {
		return t, ctx.Err()
	}
	env, _ := ctx.Value(executionEnvKey{}).(*tools.Env)
	if env != nil {
		t.Location = fmt.Sprintf("%T/%p/%s/%s", env.Exec, env.Exec, env.Exec.Label(), env.Pwd())
	}
	switch {
	case strings.HasPrefix(name, "browser_"):
		if origin != nil {
			t.View = origin()
		}
		if env != nil {
			view, err := env.BrowserApprovalTarget(ctx)
			if err != nil {
				return t, handler.ErrApprovalChanged
			}
			t.View += "\x00" + view
		}
	case name == "computer_act":
		if apps != nil {
			t.Apps = slices.Clone(apps(args))
		}
		if env != nil {
			t.View = env.ComputerApprovalTarget()
		}
	case (name == "write" || name == "edit") && env != nil:
		var input tools.EditInput
		if json.Unmarshal([]byte(args), &input) != nil || len(input.Changes) > 16 {
			return t, handler.ErrApprovalChanged
		}
		names := []string{input.FilePath}
		for _, c := range input.Changes {
			names = append(names, c.FilePath, c.Destination)
		}
		for _, raw := range names {
			if raw == "" {
				continue
			}
			v, err := targetFile(ctx, env, env.ResolvePath(raw))
			if err != nil {
				return t, handler.ErrApprovalChanged
			}
			t.Files = append(t.Files, v)
		}
	}
	return t, nil
}

func targetFile(ctx context.Context, e *tools.Env, path string) ([32]byte, error) {
	var zero [32]byte
	h := sha256.New()
	_, _ = fmt.Fprintln(h, path)
	if e.IsRemote() {
		st, err := e.Exec.Stat(ctx, path)
		if err != nil || st == nil || st.IsDir {
			return zero, handler.ErrApprovalChanged
		}
		if st.Exists {
			b, err := e.Exec.ReadFile(ctx, path)
			if err != nil {
				return zero, err
			}
			_, _ = h.Write([]byte("existing\x00"))
			_, _ = h.Write(b)
		}
	} else {
		// Observe the containing directory even when creating a new file. Resolve
		// through the nearest existing ancestor to detect symlink retargeting.
		ancestor := path
		for {
			info, err := os.Lstat(ancestor)
			if os.IsNotExist(err) && filepath.Dir(ancestor) != ancestor {
				ancestor = filepath.Dir(ancestor)
				continue
			}
			if err != nil {
				return zero, err
			}
			resolved, err := filepath.EvalSymlinks(ancestor)
			if err != nil {
				return zero, err
			}
			_, _ = fmt.Fprintf(h, "%q %q %v\n", ancestor, resolved, info.Mode())
			if ancestor == path {
				info, err = os.Stat(path)
				if err != nil || !info.Mode().IsRegular() {
					return zero, handler.ErrApprovalChanged
				}
				_, _ = fmt.Fprintf(h, "%d %v %d\n", info.Size(), info.Mode(), info.ModTime().UnixNano())
				f, err := os.Open(path)
				if err != nil {
					return zero, err
				}
				n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
				_ = f.Close()
				if err != nil || n != info.Size() {
					return zero, handler.ErrApprovalChanged
				}
			}
			break
		}
	}
	copy(zero[:], h.Sum(nil))
	return zero, nil
}

func (a approvalTarget) matches(b approvalTarget) bool {
	return a.Call == b.Call && a.CWD == b.CWD && a.Location == b.Location && a.View == b.View && slices.Equal(a.Files, b.Files) && slices.Equal(a.Apps, b.Apps)
}

func (s *ApprovalState) bindTarget(ctx context.Context, name, args string) (func() error, error) {
	original, err := s.target(ctx, name, args)
	if err != nil {
		return nil, err
	}
	return func() error {
		current, err := s.target(ctx, name, args)
		if err != nil || !original.matches(current) {
			return handler.ErrApprovalChanged
		}
		return nil
	}, nil
}
