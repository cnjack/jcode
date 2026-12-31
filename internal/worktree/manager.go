package worktree

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/filelock"
)

type Record struct {
	ID       string    `json:"id"`
	Owner    string    `json:"owner"`
	Source   string    `json:"source"`
	Path     string    `json:"path"`
	Common   string    `json:"common"`
	GitDir   string    `json:"git_dir"`
	Branch   string    `json:"branch"`
	Base     string    `json:"base"`
	Created  time.Time `json:"created"`
	Archived bool      `json:"archived"`
	Issue    string    `json:"issue,omitempty"`
	Review   string    `json:"review,omitempty"`
	Check    string    `json:"check,omitempty"`
}

type Manager struct{ dir string }

func Default() *Manager       { return New(filepath.Join(config.ConfigDir(), "worktrees")) }
func New(dir string) *Manager { return &Manager{dir: dir} }

var validID = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_-]{0,68}-[a-z2-7]{12}$`)
var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func shortName(name string) string {
	s := strings.Trim(unsafeName.ReplaceAllString(name, "-"), "-")
	if s == "" {
		return "task"
	}
	if len(s) > 28 {
		return s[:28]
	}
	return s
}

var errUnknown = errors.New("unknown isolated workspace in this project")
var errChanged = errors.New("workspace, ownership or branch changed; inspect it locally")
var errUsed = errors.New("workspace in use by another task or process")

func (m *Manager) folder(name string) (string, error) {
	path := filepath.Join(m.dir, name)
	if err := os.MkdirAll(path, 0700); err != nil {
		return "", fmt.Errorf("prepare worktree directory: %w", err)
	}
	for _, p := range []string{m.dir, path} {
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("worktree storage must be a local directory")
		}
	}
	return canonical(path)
}

func (m *Manager) path(id string, archived bool) (string, error) {
	if !validID.MatchString(id) {
		return "", errUnknown
	}
	kind := "active"
	if archived {
		kind = "recycled"
	}
	root, err := m.folder(kind)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, id), nil
}

func (m *Manager) save(r Record) error {
	dir, err := m.folder("records")
	if err != nil {
		return err
	}
	if !validID.MatchString(r.ID) {
		return errUnknown
	}
	f, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return fmt.Errorf("save workspace ownership: %w", err)
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err = json.NewEncoder(f).Encode(r); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("save workspace ownership: %w", err)
	}
	return os.Rename(f.Name(), filepath.Join(dir, r.ID+".json"))
}

func (m *Manager) read(id string) (Record, error) {
	var r Record
	if !validID.MatchString(id) {
		return r, errUnknown
	}
	dir, err := m.folder("records")
	if err != nil {
		return r, err
	}
	path := filepath.Join(dir, id+".json")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 64<<10 {
		return r, errUnknown
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &r) != nil || r.ID != id || r.Owner == "" {
		return Record{}, errUnknown
	}
	want, err := m.path(id, r.Archived)
	if err != nil || r.Path != want {
		return Record{}, errUnknown
	}
	return r, nil
}

func (m *Manager) repoLock(ctx context.Context, common string) (func(), error) {
	dir, err := m.folder("locks")
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(common))
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+".repo")
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		l, ok, err := filelock.Try(path)
		if err != nil {
			return nil, fmt.Errorf("lock repository: %w", err)
		}
		if ok {
			return func() { _ = l.Release() }, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (m *Manager) Create(ctx context.Context, source, owner, base, branch string) (Record, error) {
	root, common, err := repository(ctx, source)
	if err != nil {
		return Record{}, err
	}
	if owner == "" || base == "" {
		return Record{}, errors.New("a task and an inspected baseline are required")
	}
	dir, err := m.folder("active")
	if err != nil {
		return Record{}, err
	}
	if inside(root, dir) || inside(filepath.Dir(dir), root) {
		return Record{}, errors.New("choose the original repository outside managed worktree storage")
	}
	unlock, err := m.repoLock(ctx, common)
	if err != nil {
		return Record{}, err
	}
	defer unlock()
	head, err := git(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || head != base {
		return Record{}, errors.New("baseline changed; preview the project again")
	}
	nonce := strings.ToLower(rand.Text())
	if branch == "" {
		branch = "jcode/task-" + nonce[:10]
	}
	if strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "refs/") || strings.HasPrefix(branch, "@") || len(branch) > 160 {
		return Record{}, errors.New("choose an unused local branch name")
	}
	if out, err := git(ctx, root, "check-ref-format", "--branch", branch); err != nil || out != branch {
		return Record{}, errors.New("invalid local branch name")
	}
	if _, err := git(ctx, root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		return Record{}, errors.New("branch already exists; choose a new branch")
	}
	id := shortName(filepath.Base(root)) + "-" + shortName(filepath.Base(branch)) + "-" + nonce[10:22]
	path := filepath.Join(dir, id)
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return Record{}, errChanged
	}
	r := Record{ID: id, Owner: owner, Source: root, Path: path, Common: common, Base: head, Branch: branch, Created: time.Now().UTC(), Issue: "creation incomplete; inspect the recorded path"}
	if err := m.save(r); err != nil {
		return Record{}, err
	}
	if _, err := git(ctx, root, "worktree", "add", "--no-track", "-b", branch, path, head); err != nil {
		return r, fmt.Errorf("could not create %s at %s; check the branch and workspace: %w", branch, path, err)
	}
	gitdir, err := git(ctx, path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return r, err
	}
	gitdir, err = canonical(gitdir)
	if err != nil || filepath.Dir(gitdir) != filepath.Join(common, "worktrees") {
		return r, errChanged
	}
	r.GitDir = gitdir
	// A new Git checkout at the same path and branch cannot inherit ownership.
	marker, err := os.OpenFile(filepath.Join(gitdir, "jcode-owner"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return r, err
	}
	_, writeErr := marker.WriteString(id)
	if closeErr := marker.Close(); writeErr != nil || closeErr != nil {
		return r, errChanged
	}
	r.Issue = ""
	if err := verify(ctx, r); err != nil {
		return r, err
	}
	return r, m.save(r)
}

func inside(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

func verifyOwnership(ctx context.Context, r Record) error {
	if r.GitDir == "" || r.Issue != "" {
		return errChanged
	}
	// Check the worktree backlink too. A copied .git file must not authorize
	// an arbitrary directory to stand in for a moved or reused checkout.
	st, err := os.Lstat(r.Path)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errChanged
	}
	source, common, err := repository(ctx, r.Source)
	if err != nil || source != r.Source || common != r.Common {
		return errChanged
	}
	target, actual, err := repository(ctx, r.Path)
	if err != nil || target != r.Path || actual != common {
		return errChanged
	}
	gitdir, err := git(ctx, r.Path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return errChanged
	}
	gitdir, err = canonical(gitdir)
	if err != nil || gitdir != r.GitDir || filepath.Dir(gitdir) != filepath.Join(common, "worktrees") {
		return errChanged
	}
	marker, err := os.ReadFile(filepath.Join(gitdir, "jcode-owner"))
	if err != nil || string(marker) != r.ID {
		return errChanged
	}
	back, err := os.ReadFile(filepath.Join(gitdir, "gitdir"))
	if err != nil || filepath.Clean(strings.TrimSuffix(string(back), "\n")) != filepath.Join(r.Path, ".git") {
		return errChanged
	}
	return nil
}

func verify(ctx context.Context, r Record) error {
	if err := verifyOwnership(ctx, r); err != nil {
		return err
	}
	branch, err := git(ctx, r.Path, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || branch != "refs/heads/"+r.Branch {
		return errChanged
	}
	return nil
}

// Lookup scopes a record to its original project or the exact working tree.
func (m *Manager) Lookup(ctx context.Context, project, id string) (Record, error) {
	return m.lookup(ctx, project, id, verify)
}

type validator func(context.Context, Record) error

func (m *Manager) lookup(ctx context.Context, project, id string, check validator) (Record, error) {
	r, err := m.read(id)
	if err != nil {
		return Record{}, err
	}
	root, err := canonical(project)
	if err != nil || (root != r.Source && root != r.Path) {
		return Record{}, errUnknown
	}
	if err := check(ctx, r); err != nil {
		return r, err
	}
	return r, nil
}

func (m *Manager) List(ctx context.Context, project string) ([]Record, error) {
	root, err := canonical(project)
	if err != nil {
		return nil, err
	}
	dir, err := m.folder("records")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	records := []Record{}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		r, err := m.read(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil || root != r.Source && root != r.Path {
			continue
		}
		if r.Issue == "" && verify(ctx, r) != nil {
			// A shutdown between Git move and the final state write leaves the
			// old path missing. Recover only an exact registered destination.
			if recovered, ok := m.recoverMove(ctx, r); ok {
				r = recovered
			} else {
				r.Issue = errChanged.Error()
			}
		}
		records = append(records, r)
	}
	return records, nil
}

// Use owns the tree for a single agent or operation, even across processes.
func (m *Manager) Use(ctx context.Context, r Record) (func(), error) {
	return m.use(ctx, r, verify)
}

func (m *Manager) use(ctx context.Context, r Record, check validator) (func(), error) {
	if !validID.MatchString(r.ID) {
		return nil, errUnknown
	}
	dir, err := m.folder("locks")
	if err != nil {
		return nil, err
	}
	l, ok, err := filelock.Try(filepath.Join(dir, r.ID+".task"))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errUsed
	}
	unlock := func() { _ = l.Release() }
	actual, err := m.lookup(ctx, r.Source, r.ID, check)
	if err != nil || r != actual {
		unlock()
		return nil, errChanged
	}
	return unlock, nil
}

// Move is reversible. Neither direction deletes files, rewrites refs, force
// checks out a branch, contacts a remote or invokes Git's global prune.
func (m *Manager) Move(ctx context.Context, project, id, owner string, archive bool) (Record, error) {
	r, err := m.Lookup(ctx, project, id)
	if err != nil {
		return r, err
	}
	if r.Owner != owner || r.Archived == archive {
		return r, errChanged
	}
	unlock, err := m.repoLock(ctx, r.Common)
	if err != nil {
		return r, err
	}
	defer unlock()
	release, err := m.Use(ctx, r)
	if err != nil {
		return r, err
	}
	defer release()
	if archive {
		if err := canRecycle(ctx, r); err != nil {
			return r, err
		}
	}
	dest, err := m.path(id, archive)
	if err != nil {
		return r, err
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		return r, errChanged
	}
	if _, err := git(ctx, r.Source, "worktree", "move", r.Path, dest); err != nil {
		return r, err
	}
	r.Path, r.Archived = dest, archive
	if err := verify(ctx, r); err != nil {
		return r, err
	}
	return r, m.save(r)
}

func (m *Manager) recoverMove(ctx context.Context, r Record) (Record, bool) {
	if _, err := os.Lstat(r.Path); !os.IsNotExist(err) {
		return r, false
	}
	unlock, err := m.repoLock(ctx, r.Common)
	if err != nil {
		return r, false
	}
	defer unlock()
	current, err := m.read(r.ID)
	if err != nil {
		return r, false
	}
	if current != r {
		return current, verify(ctx, current) == nil
	}
	dest, err := m.path(r.ID, !r.Archived)
	if err != nil {
		return r, false
	}
	current.Path, current.Archived = dest, !r.Archived
	if verify(ctx, current) != nil || m.save(current) != nil {
		return r, false
	}
	return current, true
}
