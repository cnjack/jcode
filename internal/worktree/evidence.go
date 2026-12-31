package worktree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Revision includes the actual index. A user may stage a different version
// while leaving both the worktree diff and porcelain status unchanged.
func Revision(ctx context.Context, r Record, diff string) (string, error) {
	if diff == "" {
		return "", nil
	}
	files, err := git(ctx, r.Path, "ls-files", "--stage", "-z")
	if err != nil {
		return "", err
	}
	for _, entry := range strings.Split(files, "\x00") {
		if entry == "" {
			continue
		}
		info, _, ok := strings.Cut(entry, "\t")
		if !ok || !strings.HasSuffix(info, " 0") || strings.HasPrefix(info, "160000 ") {
			return "", nil
		}
	}
	for _, name := range []string{"MERGE_HEAD", "REVERT_HEAD", "CHERRY_PICK_HEAD", "rebase-merge", "rebase-apply", "index.lock"} {
		if _, err := os.Lstat(filepath.Join(r.GitDir, name)); !os.IsNotExist(err) {
			return "", nil
		}
	}
	sum := sha256.Sum256([]byte(r.ID + "\x00" + r.Base + "\x00" + r.Branch + "\x00" + diff + "\x00" + files))
	return hex.EncodeToString(sum[:]), nil
}

// RecordEvidence binds the result to the same snapshot before and after the
// operation. An old record is kept so the panel can explain that it expired.
func (m *Manager) RecordEvidence(ctx context.Context, r Record, action, expected string, revision func() (string, error)) (Record, error) {
	release, err := m.Use(ctx, r)
	if err != nil {
		return r, err
	}
	defer release()
	if r.Archived || expected == "" {
		return r, errChanged
	}
	if actual, err := revision(); err != nil || actual != expected {
		return r, errChanged
	}
	switch action {
	case "check":
		if _, err := git(ctx, r.Path, "diff", "--no-ext-diff", "--no-textconv", "--check", r.Base, "--"); err != nil {
			return r, errors.New("tracked diff check failed, inspect the tracked changes for whitespace errors and conflict markers")
		}
		r.Check = expected
	case "review":
		r.Review = expected
	default:
		return r, errors.New("unknown review action")
	}
	if actual, err := revision(); err != nil || actual != expected {
		return r, errChanged
	}
	if err := verify(ctx, r); err != nil {
		return r, err
	}
	return r, m.save(r)
}

// AcquirePath is cheap for ordinary projects. Managed directories can only
// be used while registered, active and exclusively leased to this turn.
func (m *Manager) AcquirePath(ctx context.Context, pwd string) (func(), error) {
	r, err := m.activeAt(ctx, pwd, verifyOwnership)
	if err != nil || r == nil {
		return nil, err
	}
	return m.use(ctx, *r, verifyOwnership)
}

func (m *Manager) activeAt(ctx context.Context, pwd string, check validator) (*Record, error) {
	base := filepath.Clean(m.dir)
	clean := filepath.Clean(pwd)
	if !inside(base, clean) {
		dir, err := canonical(base)
		if err != nil {
			return nil, nil
		}
		// An archived workspace may now be missing at its previous path.
		// Check its canonical parent as well as aliases of existing trees.
		if !inside(dir, clean) {
			resolved, err := canonical(clean)
			if err != nil {
				if parent, err := canonical(filepath.Dir(clean)); err == nil && inside(dir, parent) {
					return nil, errChanged
				}
				return nil, nil
			}
			if !inside(dir, resolved) {
				return nil, nil
			}
			clean = resolved
		}
	}
	// A chat turn may repair a branch switch or detached HEAD. Evidence,
	// isolated agent creation and moves still require the recorded branch.
	r, err := m.lookup(ctx, clean, filepath.Base(clean), check)
	if err != nil || r.Archived || r.Path != clean {
		return nil, errChanged
	}
	return &r, nil
}

// ReviewBase keeps the isolated checkout's creation commit as its base.
// A regular project follows the current HEAD used by Session Changes.
func (m *Manager) ReviewBase(ctx context.Context, pwd string) (Record, error) {
	r, err := m.activeAt(ctx, pwd, verify)
	if err != nil {
		return Record{}, err
	}
	if r != nil {
		return *r, nil
	}
	root, _, err := repository(ctx, pwd)
	if err != nil {
		return Record{}, err
	}
	dir, err := git(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return Record{}, err
	}
	return Record{ID: root, Path: root, GitDir: dir}, nil
}
