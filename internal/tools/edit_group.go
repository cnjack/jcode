package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"
	"github.com/cnjack/jcode/internal/toolpolicy"
)

const groupBytes = 4 << 20

type FileChange struct {
	Action      string  `json:"action"`
	FilePath    string  `json:"file_path"`
	Destination string  `json:"destination,omitempty"`
	OldString   string  `json:"old_string,omitempty"`
	NewString   *string `json:"new_string,omitempty"`
}

func groupSchema() *schema.ParameterInfo {
	return &schema.ParameterInfo{Type: schema.Array, Desc: "Local text file operations with whole-group preflight. Mutually exclusive with single-file arguments.", ElemInfo: &schema.ParameterInfo{
		Type: schema.Object, SubParams: map[string]*schema.ParameterInfo{
			"action":      {Type: schema.String, Required: true, Enum: []string{"create", "edit", "move", "delete"}},
			"file_path":   {Type: schema.String, Required: true, Desc: "Source path, or new file path for create"},
			"destination": {Type: schema.String, Desc: "Unused path for move"},
			"old_string":  {Type: schema.String, Desc: "Unique text to edit"},
			"new_string":  {Type: schema.String, Desc: "Required for edit and create"},
		},
	}}
}

// A group owns each path exactly once. Moves reserve two paths and publish
// the destination first so the source is retained on a publication failure.
type groupFile struct {
	name            string
	mutation        *fileMutation
	before, after   []byte
	existed, wanted bool
	mode            os.FileMode
	original        os.FileInfo
	saved           string
	published       os.FileInfo
	result          string
}

type editPlan struct {
	root  *os.Root
	files []*groupFile
}

func (g *editPlan) close() {
	for _, file := range g.files {
		if file.mutation != nil {
			file.mutation.release()
		}
	}
	_ = g.root.Close()
}

func (e *Env) editGroup(ctx context.Context, raw string, changes []FileChange) (string, error) {
	var args struct {
		Changes []FileChange `json:"changes"`
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return "", fmt.Errorf("group preflight failed, no writes: use only changes with supported fields: %w", err)
	}
	g, err := e.planGroup(ctx, changes)
	if err != nil {
		return "", fmt.Errorf("group preflight failed, no writes: %w", err)
	}
	defer g.close()
	return g.apply(ctx)
}

func groupKey(path string) string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func (e *Env) planGroup(ctx context.Context, changes []FileChange) (*editPlan, error) {
	if _, ok := e.Exec.(*LocalExecutor); !ok || e.FileTracker == nil || !filepath.IsAbs(e.pwd) {
		return nil, errors.New("group editing needs a tracked local workspace")
	}
	if len(changes) < 1 || len(changes) > 16 {
		return nil, errors.New("expected 1 to 16 changes")
	}
	root, err := os.OpenRoot(e.pwd)
	if err != nil {
		return nil, err
	}
	g := &editPlan{root: root}
	ready := false
	defer func() {
		if !ready {
			g.close()
		}
	}()
	unique := map[string]bool{}
	add := func(input string, existing, wanted bool) error {
		path := e.ResolvePath(input)
		rel, err := filepath.Rel(e.pwd, path)
		if err != nil || input == "" || rel == "." || !filepath.IsLocal(rel) || strings.ContainsAny(input, "\r\n\x00") || detectBinaryByExtension(rel) {
			return fmt.Errorf("expected a local text path, got %q", input)
		}
		if unique[groupKey(rel)] {
			return fmt.Errorf("path used more than once: %q", rel)
		}
		unique[groupKey(rel)] = true
		f := &groupFile{name: rel, existed: existing, wanted: wanted, mode: 0644, result: "not started"}
		g.files = append(g.files, f)
		return nil
	}
	for _, change := range changes {
		if (change.Action == "move") != (change.Destination != "") || (change.Action == "edit") != (change.OldString != "") || (change.Action == "edit" || change.Action == "create") != (change.NewString != nil) {
			return nil, fmt.Errorf("incompatible %s fields for %q", change.Action, change.FilePath)
		}
		switch change.Action {
		case "create", "edit", "delete":
		case "move":
			if err := add(change.Destination, false, true); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unsupported action %q", change.Action)
		}
		if err := add(change.FilePath, change.Action != "create", change.Action == "create" || change.Action == "edit"); err != nil {
			return nil, err
		}
	}
	// Match the canonical key used for concurrent one-file writes. Reject
	// aliases before acquiring any lock, including aliases of the same file.
	byKey := map[string]*groupFile{}
	keys := []string{}
	for _, file := range g.files {
		if err := g.checkParents(file.name); err != nil {
			return nil, err
		}
		target, err := localTarget(e.ResolvePath(file.name))
		if err != nil {
			return nil, err
		}
		key := groupKey(target)
		if byKey[key] != nil {
			return nil, fmt.Errorf("aliased path %q", file.name)
		}
		byKey[key] = file
		keys = append(keys, key)
	}
	sort.Strings(keys)
	total := 0
	for _, key := range keys {
		file := byKey[key]
		path := e.ResolvePath(file.name)
		k := fileTarget{fileScope(e.Exec), key}
		release, err := mutations.acquire(ctx, k)
		if err != nil {
			return nil, err
		}
		file.mutation = &fileMutation{exec: e.Exec, tracker: e.FileTracker, key: k, path: path, release: release}
		file.mutation.target, err = localTarget(path)
		if err != nil || groupKey(file.mutation.target) != key {
			return nil, fmt.Errorf("path changed: %q", file.name)
		}
		if err := g.prepare(file); err != nil {
			return nil, fmt.Errorf("%q: %w", file.name, err)
		}
		total += len(file.before)
		if total > groupBytes {
			return nil, errors.New("group exceeds 4 MiB")
		}
	}
	i := 0
	for _, change := range changes {
		file := g.files[i]
		i++
		switch change.Action {
		case "move":
			file.after = g.files[i].before
			file.mode = g.files[i].mode
			i++
		case "edit":
			if bytes.Count(file.before, []byte(change.OldString)) != 1 {
				return nil, fmt.Errorf("expected a unique match in %q", file.name)
			}
			file.after = bytes.Replace(file.before, []byte(change.OldString), []byte(*change.NewString), 1)
		case "create":
			file.after = []byte(*change.NewString)
		}
		total += len(file.after)
		if total > groupBytes || !validGroupText(file.after) {
			return nil, fmt.Errorf("binary data or group exceeds 4 MiB at %q", file.name)
		}
	}
	ready = true
	return g, nil
}

func validGroupText(data []byte) bool { return utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 }

func (g *editPlan) checkParents(name string) error {
	dir := "."
	for _, part := range strings.Split(name, string(filepath.Separator)) {
		if strings.EqualFold(strings.TrimRight(part, " ."), ".git") || strings.Contains(part, ":") {
			return fmt.Errorf("reserved path %q", name)
		}
		dir = filepath.Join(dir, part)
		st, err := g.root.Lstat(dir)
		if dir == name && os.IsNotExist(err) {
			break
		}
		if err != nil || st.Mode()&os.ModeSymlink != 0 || dir != name && !st.IsDir() {
			return fmt.Errorf("invalid or linked path %q", dir)
		}
	}
	parent, err := g.root.Stat(filepath.Dir(name))
	if err != nil || !parent.IsDir() || parent.Mode().Perm()&0222 == 0 {
		return fmt.Errorf("parent is missing or read-only for %q", name)
	}
	return nil
}

func (g *editPlan) read(name string) ([]byte, os.FileInfo, error) {
	st, err := g.root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > groupBytes {
		return nil, nil, fmt.Errorf("expected a regular file up to 4 MiB: %q", name)
	}
	fd, err := g.root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = fd.Close() }()
	actual, err := fd.Stat()
	if err != nil || !os.SameFile(st, actual) {
		return nil, nil, fmt.Errorf("file replaced: %q", name)
	}
	b, err := io.ReadAll(io.LimitReader(fd, groupBytes+1))
	if err != nil || len(b) > groupBytes || !validGroupText(b) {
		return nil, nil, fmt.Errorf("unreadable, binary or oversized file %q", name)
	}
	return b, actual, nil
}

func (g *editPlan) prepare(file *groupFile) error {
	if !file.existed {
		if _, err := g.root.Lstat(file.name); !os.IsNotExist(err) {
			return errors.New("destination must not exist")
		}
		return nil
	}
	data, st, err := g.read(file.name)
	if err != nil {
		return err
	}
	if st.Mode().Perm()&0222 == 0 {
		return errors.New("file is read-only")
	}
	for _, prev := range g.files {
		if prev.original != nil && os.SameFile(prev.original, st) {
			return fmt.Errorf("same file as %q", prev.name)
		}
	}
	if err := file.mutation.checkConflict(data); err != nil {
		return err
	}
	file.before, file.mode, file.original = data, st.Mode().Perm(), st
	return nil
}

func (g *editPlan) unchanged(f *groupFile, name string) bool {
	data, st, err := g.read(name)
	return err == nil && os.SameFile(f.original, st) && st.Mode().Perm() == f.mode && bytes.Equal(data, f.before)
}

// Keep the original inode until the whole group is committed. Use Link to
// publish without replacing a destination created since the last check.
func (g *editPlan) publish(ctx context.Context, f *groupFile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := g.checkParents(f.name); err != nil {
		return err
	}
	target, err := localTarget(f.mutation.path)
	if err != nil || target != f.mutation.target {
		return errors.New("path changed during editing")
	}
	tmp := filepath.Join(filepath.Dir(f.name), ".jcode-"+rand.Text())
	if f.wanted {
		fd, err := g.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.mode)
		if err != nil {
			return err
		}
		defer func() { _ = g.root.Remove(tmp) }()
		if _, err = fd.Write(f.after); err == nil {
			err = fd.Sync()
		}
		if closeErr := fd.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		if f.existed || f.mode != 0644 {
			if err := g.root.Chmod(tmp, f.mode); err != nil {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.existed {
		if !g.unchanged(f, f.name) {
			return errors.New("source changed since preflight")
		}
		saved := tmp + ".original"
		if err := g.root.Rename(f.name, saved); err != nil {
			return err
		}
		f.saved = saved
		if !g.unchanged(f, saved) {
			return errors.New("source changed before replacement")
		}
	}
	if f.wanted {
		st, err := g.root.Lstat(tmp)
		if err != nil || !st.Mode().IsRegular() {
			return errors.New("prepared file changed before publishing")
		}
		if err := g.root.Link(tmp, f.name); err != nil {
			return fmt.Errorf("could not publish new file: %w", err)
		}
		f.published = st
	}
	f.result = "applied"
	return nil
}

func (g *editPlan) undo(f *groupFile) {
	if f.published == nil && f.saved == "" {
		return
	}
	f.result = "manual recovery required"
	if f.saved != "" {
		f.result += fmt.Sprintf(" (original retained at %q)", f.saved)
	}
	if f.published != nil {
		matches := func(name string) bool {
			data, st, err := g.read(name)
			return err == nil && os.SameFile(f.published, st) && f.published.Mode() == st.Mode() && bytes.Equal(data, f.after)
		}
		if !matches(f.name) {
			return
		}
		// An external writer may replace a file after our read. Keep that
		// version if the displaced contents no longer match what we published.
		tmp := filepath.Join(filepath.Dir(f.name), ".jcode-"+rand.Text()+".rollback")
		if err := g.root.Rename(f.name, tmp); err != nil {
			return
		}
		if !matches(tmp) {
			if g.root.Link(tmp, f.name) == nil {
				_ = g.root.Remove(tmp)
			} else {
				f.result += fmt.Sprintf(" (external contents retained at %q)", tmp)
			}
			return
		}
		if err := g.root.Remove(tmp); err != nil {
			f.result += fmt.Sprintf(" (check %q)", tmp)
			return
		}
	}
	if f.saved != "" {
		if err := g.root.Link(f.saved, f.name); err != nil {
			return
		}
		if err := g.root.Remove(f.saved); err != nil {
			return
		}
		f.saved = ""
	}
	f.result = "rolled back"
}

func (g *editPlan) report() string {
	rows := make([]string, 0, len(g.files))
	for _, f := range g.files {
		rows = append(rows, fmt.Sprintf("%q: %s", f.name, f.result))
	}
	return strings.Join(rows, "\n")
}

func (g *editPlan) apply(ctx context.Context) (string, error) {
	for i, f := range g.files {
		if err := g.publish(ctx, f); err != nil {
			f.result = "not applied"
			for j := i; j >= 0; j-- {
				g.undo(g.files[j])
			}
			return "", fmt.Errorf("stopped at %q: %w. Inspect each path before retrying.\n%s", f.name, err, g.report())
		}
	}
	for _, f := range g.files {
		m := f.mutation
		if f.saved != "" {
			if !g.unchanged(f, f.saved) || g.root.Remove(f.saved) != nil {
				f.result += fmt.Sprintf(" (inspect retained original %q)", f.saved)
			}
		}
		if f.wanted {
			m.tracker.record(m.exec, m.path, m.target, f.after)
		}
		toolpolicy.RecordBatchWrite(ctx, m.key.scope, m.key.path)
	}
	return g.report(), nil
}
