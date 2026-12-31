// Package worktree owns JCode-created local Git working trees. It never
// modifies a checkout to prepare a task and it never deletes a branch.
package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	utils "github.com/cnjack/jcode/internal/util"
)

type Plan struct {
	Base      string `json:"base"`
	Branch    string `json:"branch"`
	Staged    int    `json:"staged"`
	Unstaged  int    `json:"unstaged"`
	Untracked int    `json:"untracked"`
}

func gitEnv() []string {
	env := utils.ScrubbedGitEnv()
	return append(env, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
}

type capped struct{ buf bytes.Buffer }

func (b *capped) String() string { return b.buf.String() }

func (b *capped) Write(p []byte) (int, error) {
	if len(p)+b.buf.Len() > 4<<20 {
		return 0, errors.New("oversized Git output")
	}
	return b.buf.Write(p)
}
func git(ctx context.Context, pwd string, args ...string) (string, error) {
	flags := []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false"}
	cmd := exec.CommandContext(ctx, "git", append(flags, args...)...)
	cmd.Dir = pwd
	cmd.Env = gitEnv()
	var stdout, stderr capped
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("git %s in %s: %w", args[0], pwd, err)
	}
	return strings.TrimSuffix(stdout.String(), "\n"), nil
}

func canonical(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", errors.New("select a local project")
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", errors.New("project directory unavailable")
	}
	return filepath.Clean(root), nil
}

func repository(ctx context.Context, dir string) (string, string, error) {
	root, err := canonical(dir)
	if err != nil {
		return "", "", err
	}
	top, err := git(ctx, root, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", errors.New("open a local Git repository with a commit")
	}
	top, err = canonical(top)
	if err != nil || top != root {
		return "", "", errors.New("open the repository root to use an isolated task")
	}
	common, err := git(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", "", err
	}
	common, err = canonical(common)
	return root, common, err
}

func Preview(ctx context.Context, dir string) (Plan, error) {
	root, _, err := repository(ctx, dir)
	if err != nil {
		return Plan{}, err
	}
	var p Plan
	p.Base, err = git(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return p, errors.New("commit a baseline before creating an isolated task")
	}
	p.Branch, err = git(ctx, root, "branch", "--show-current")
	if err != nil {
		return p, err
	}
	status, err := git(ctx, root, "status", "--porcelain=v1", "--no-renames", "--untracked-files=all", "-z")
	if err != nil {
		return p, err
	}
	for _, row := range strings.Split(status, "\x00") {
		if len(row) < 3 {
			continue
		}
		if row[:2] == "??" {
			p.Untracked++
			continue
		}
		if row[0] != ' ' {
			p.Staged++
		}
		if row[1] != ' ' {
			p.Unstaged++
		}
	}
	return p, nil
}

func canRecycle(ctx context.Context, r Record) error {
	status, err := git(ctx, r.Path, "status", "--porcelain=v1", "--ignored", "--untracked-files=all", "--ignore-submodules=none", "-z")
	if err != nil {
		return err
	}
	if status != "" {
		return errors.New("keep this workspace until changes, conflicts, untracked and ignored files are resolved")
	}
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer", "BISECT_START", "index.lock", "locked"} {
		if _, err := os.Lstat(filepath.Join(r.GitDir, name)); !os.IsNotExist(err) {
			return errors.New("a Git operation or lock is still active")
		}
	}
	head, err := git(ctx, r.Path, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	if head != r.Base {
		remote, err := git(ctx, r.Path, "branch", "--remotes", "--contains", head)
		if err != nil || strings.TrimSpace(remote) == "" {
			return errors.New("keep this workspace until the commit is present on a remote-tracking branch")
		}
	}
	return nil
}
