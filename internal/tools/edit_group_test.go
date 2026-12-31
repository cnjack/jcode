package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func groupedFixture(t *testing.T) (*Env, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	env, dir := newTestEnv(t)
	for _, name := range []string{"a", "b", "c"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("hello "+name), 0600); err != nil {
			t.Fatal(err)
		}
		trackFile(t, env, path)
	}
	return env, dir
}

func checkGroupDisk(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != len(want) {
		t.Fatalf("unexpected files: %v %v", files, err)
	}
	for name, text := range want {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != text {
			t.Fatalf("%s: %q %v", name, data, err)
		}
	}
}

const fullPatch = `{"changes":[
 {"action":"edit","file_path":"a","old_string":"hello","new_string":"hi"},
 {"action":"create","file_path":"d","new_string":"new"},
 {"action":"move","file_path":"b","destination":"e"},
 {"action":"delete","file_path":"c"}
]}`

func TestEditGroupFourOperations(t *testing.T) {
	env, dir := groupedFixture(t)
	out, err := env.NewEditTool().InvokableRun(t.Context(), fullPatch)
	if err != nil || !strings.Contains(out, "applied") {
		t.Fatal(out, err)
	}
	checkGroupDisk(t, dir, map[string]string{"a": "hi a", "d": "new", "e": "hello b"})
	if _, err := env.NewEditTool().InvokableRun(t.Context(), `{"file_path":"e","old_string":"hello","new_string":"bye"}`); err != nil {
		t.Fatal(err)
	}
}

func TestEditGroupPreflightRejectsWithoutWrites(t *testing.T) {
	for _, op := range []string{
		`{"action":"move","file_path":"b","destination":"c"}`,
		`{"action":"edit","file_path":"c","old_string":"absent","new_string":"hi"}`,
		`{"action":"delete","file_path":"a"}`,
		`{"action":"create","file_path":"./a","new_string":"oops"}`,
		`{"action":"create","file_path":"../outside","new_string":"oops"}`,
		`{"action":"create","file_path":".git/config","new_string":"oops"}`,
		`{"action":"create","file_path":"nonexistent/file","new_string":"oops"}`,
		`{"action":"delete","file_path":"c","new_string":"x"}`,
		`{"action":"edit","file_path":"c","old_string":"h"}`,
		`{"action":"delete","file_path":"b","typo":true}`,
	} {
		t.Run(op, func(t *testing.T) {
			env, dir := groupedFixture(t)
			_, err := env.NewEditTool().InvokableRun(t.Context(), `{"changes":[{"action":"delete","file_path":"a"},`+op+`]}`)
			if err == nil || !strings.Contains(err.Error(), "preflight") {
				t.Fatalf("unsafe: %s %v", op, err)
			}
			checkGroupDisk(t, dir, map[string]string{"a": "hello a", "b": "hello b", "c": "hello c"})
		})
	}
}

func TestEditGroupConflictAndBoundaries(t *testing.T) {
	for _, kind := range []string{"binary", "symlink", "readonly", "unread", "external", "huge", "ambiguous"} {
		t.Run(kind, func(t *testing.T) {
			env, dir := groupedFixture(t)
			path := filepath.Join(dir, "a")
			switch kind {
			case "symlink":
				if runtime.GOOS == "windows" {
					t.Skip("requires symlink privilege")
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("b", path); err != nil {
					t.Fatal(err)
				}
				trackFile(t, env, path)
			case "readonly":
				if err := os.Chmod(path, 0400); err != nil {
					t.Fatal(err)
				}
			case "unread":
				env.FileTracker = NewFileTracker(nil)
			default:
				text := map[string]string{"binary": "hello\x00", "external": "hello new", "huge": strings.Repeat("x", groupBytes+1) + "hello", "ambiguous": "hello hello"}[kind]
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
				if kind != "external" {
					trackFile(t, env, path)
				}
			}
			if _, err := env.NewEditTool().InvokableRun(t.Context(), fullPatch); err == nil || !strings.Contains(err.Error(), "preflight") {
				t.Fatalf("%v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "d")); !os.IsNotExist(err) {
				t.Fatal("created d")
			}
		})
	}
}

func TestEditGroupRecheckRollback(t *testing.T) {
	env, dir := groupedFixture(t)
	var input EditInput
	if err := json.Unmarshal([]byte(fullPatch), &input); err != nil {
		t.Fatal(err)
	}
	group, err := env.planGroup(t.Context(), input.Changes)
	if err != nil {
		t.Fatal(err)
	}
	defer group.close()
	if err := os.WriteFile(filepath.Join(dir, "c"), []byte("manual"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = group.apply(t.Context())
	if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), "c") {
		t.Fatalf("%v", err)
	}
	checkGroupDisk(t, dir, map[string]string{"a": "hello a", "b": "hello b", "c": "manual"})
}

func TestEditGroupCancelAfterPreflight(t *testing.T) {
	env, dir := groupedFixture(t)
	var input EditInput
	if err := json.Unmarshal([]byte(fullPatch), &input); err != nil {
		t.Fatal(err)
	}
	group, err := env.planGroup(t.Context(), input.Changes)
	if err != nil {
		t.Fatal(err)
	}
	defer group.close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = group.apply(ctx); err == nil {
		t.Fatal("ran after cancellation")
	}
	checkGroupDisk(t, dir, map[string]string{"a": "hello a", "b": "hello b", "c": "hello c"})
}

func TestEditGroupRollbackPreservesNewOwner(t *testing.T) {
	env, dir := groupedFixture(t)
	var input EditInput
	if err := json.Unmarshal([]byte(fullPatch), &input); err != nil {
		t.Fatal(err)
	}
	group, err := env.planGroup(t.Context(), input.Changes)
	if err != nil {
		t.Fatal(err)
	}
	defer group.close()
	first := group.files[0]
	if err := group.publish(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "a")
	// Replaced by another writer, even with the same bytes.
	if err := os.Rename(path, path+".previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, first.after, 0600); err != nil {
		t.Fatal(err)
	}
	group.undo(first)
	if !strings.Contains(first.result, "manual recovery") || !strings.Contains(first.result, first.saved) {
		t.Fatal(first.result)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "hi a" {
		t.Fatal(err, string(data))
	}
	before, err := os.ReadFile(filepath.Join(dir, first.saved))
	if err != nil || string(before) != "hello a" {
		t.Fatal(err, string(before))
	}
}

func TestEditGroupKeepsOrdinaryArgumentsAndRemoteScopeSeparate(t *testing.T) {
	env, dir := groupedFixture(t)
	mixed := strings.Replace(fullPatch, "{", `{"file_path":"a",`, 1)
	if _, err := env.NewEditTool().InvokableRun(t.Context(), mixed); err == nil {
		t.Fatal("accepted top-level file_path")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	env.Exec = &treeFiles{root: root, dir: dir, platform: runtime.GOOS}
	if _, err := env.NewEditTool().InvokableRun(t.Context(), fullPatch); err == nil {
		t.Fatal("bypassed constrained executor")
	}
	checkGroupDisk(t, dir, map[string]string{"a": "hello a", "b": "hello b", "c": "hello c"})
}
