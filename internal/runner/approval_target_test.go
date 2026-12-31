package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/cnjack/jcode/internal/handler"
	"github.com/cnjack/jcode/internal/tools"
)

func TestChangedTargetCannotPromoteSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, name := range []string{"write", "edit", "execute", "browser_act", "computer_act", "location", "symlink"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			env := tools.NewEnv(dir, runtime.GOOS)
			ctx := WithExecutionEnv(t.Context(), env)
			state := NewApprovalState(dir, false)
			write := func(filename, content string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("file", "old")
			action, args := name, `{"file_path":"file","content":"new"}`
			mutate := func() { write("file", "NEW") }
			switch name {
			case "edit":
				args = `{"changes":[{"action":"move","file_path":"file","destination":"dst"}]}`
				mutate = func() { write("dst", "other") }
			case "execute":
				args = `{"command":"touch out"}`
				mutate = func() { state.SetWorkpath(t.TempDir()) }
			case "location":
				action = "write"
				mutate = func() { env.Exec = tools.NewLocalExecutor(runtime.GOOS) }
			case "browser_act":
				args = `{"action":"click"}`
				origin := "https://original.example"
				state.SetBrowserOriginFunc(func() string { return origin })
				mutate = func() { origin = "https://other.example" }
			case "computer_act":
				args = `{"action":"click"}`
				target := "com.example.original"
				state.SetComputerTargetsFunc(func(string) []string { return []string{target} })
				mutate = func() { target = "com.example.other" }
			case "symlink":
				action = "write"
				args = `{"file_path":"alias/new","content":"new"}`
				path := filepath.Join(dir, "alias")
				if err := os.Symlink(t.TempDir(), path); err != nil {
					t.Skip(err)
				}
				mutate = func() {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(t.TempDir(), path); err != nil {
						t.Fatal(err)
					}
				}
			}
			called := false
			state.SetHandler(stubHandler{respond: func(req handler.ApprovalRequest) handler.ApprovalResponse {
				called = true
				if req.ValidateTarget == nil || req.ValidateTarget() != nil {
					t.Fatal("incorrect initial target")
				}
				mutate()
				return handler.ApprovalResponse{Approved: true, Mode: handler.ModeAuto}
			}})
			ok, err := state.RequestApproval(ctx, action, args)
			if !called || ok || !errors.Is(err, handler.ErrApprovalChanged) || state.GetMode() != handler.ModeManual {
				t.Fatalf("called=%v approved=%v mode=%v err=%v", called, ok, state.GetMode(), err)
			}
		})
	}
	s := NewApprovalState(home, false)
	before, _ := s.target(context.Background(), "execute", `{"command":"touch a"}`)
	after, _ := s.target(context.Background(), "execute", `{"command":"touch b"}`)
	if before.matches(after) {
		t.Fatal("command change retained original authorization")
	}
}
