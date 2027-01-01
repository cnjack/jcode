package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/tools"
	managedworkspace "github.com/cnjack/jcode/internal/workspace"
)

func TestNewScratchSessionAllocatesManagedWorkspace(t *testing.T) {
	s := stubFactoryServer(t)
	baseFactory := s.newEngine
	s.newScratchEngine = func(taskID, pwd, modeName string) (*EngineConfig, error) {
		cfg, err := baseFactory(taskID, pwd, modeName)
		if err != nil {
			return nil, err
		}
		cfg.WorkspaceKind = session.WorkspaceScratch
		if cfg.Recorder != nil {
			cfg.Recorder.SetWorkspaceKind(session.WorkspaceScratch)
		}
		return cfg, nil
	}

	create := func(body string) activationResult {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(
			http.MethodPost, "/api/sessions", strings.NewReader(body),
		)
		s.handleNewSession(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("create scratch: code=%d body=%q", rec.Code, rec.Body.String())
		}
		var result activationResult
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}

	first := create(`{"workspace_kind":"scratch"}`)
	// An older client sends an empty body for New Task. The active scratch
	// classification still requires a fresh managed directory.
	second := create("")
	if first.WorkspaceKind != session.WorkspaceScratch || second.WorkspaceKind != session.WorkspaceScratch {
		t.Fatalf("unexpected workspace kinds: first=%q second=%q", first.WorkspaceKind, second.WorkspaceKind)
	}
	if first.Pwd == second.Pwd {
		t.Fatalf("scratch sessions reused workspace %q", first.Pwd)
	}
	if _, err := os.Stat(first.Pwd); !os.IsNotExist(err) {
		t.Fatalf("empty outgoing scratch workspace was not reclaimed: path=%q err=%v", first.Pwd, err)
	}
	if err := managedworkspace.ValidateScratchPath(second.Pwd); err != nil {
		t.Fatalf("invalid active managed workspace %q: %v", second.Pwd, err)
	}
	if info, err := os.Stat(second.Pwd); err != nil || !info.IsDir() {
		t.Fatalf("active scratch workspace missing: path=%q info=%v err=%v", second.Pwd, info, err)
	}
	if got := s.activeEngine().workspaceKind; got != session.WorkspaceScratch {
		t.Fatalf("active engine kind=%q, want scratch", got)
	}

	// The activation endpoint is also used by Cloud/mobile new-chat commands.
	// With no explicit target it must inherit scratch semantics and allocate a
	// third directory, not build a project engine inside the active scratch path.
	activateRec := httptest.NewRecorder()
	activateReq := httptest.NewRequest(http.MethodPost, "/api/sessions/activate", strings.NewReader(`{}`))
	s.handleActivateSession(activateRec, activateReq)
	if activateRec.Code != http.StatusOK {
		t.Fatalf("activate scratch: code=%d body=%q", activateRec.Code, activateRec.Body.String())
	}
	var activated activationResult
	if err := json.Unmarshal(activateRec.Body.Bytes(), &activated); err != nil {
		t.Fatal(err)
	}
	if activated.WorkspaceKind != session.WorkspaceScratch || activated.Pwd == second.Pwd {
		t.Fatalf("activation did not allocate fresh scratch workspace: %+v", activated)
	}
	if err := managedworkspace.ValidateScratchPath(activated.Pwd); err != nil {
		t.Fatalf("invalid activated scratch workspace %q: %v", activated.Pwd, err)
	}
}

func TestNewSessionRejectsUnknownWorkspaceKind(t *testing.T) {
	s := stubFactoryServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(
		http.MethodPost, "/api/sessions", strings.NewReader(`{"workspace_kind":"temporary"}`),
	)
	s.handleNewSession(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestNewProjectSessionRejectsActiveManagedScratchPath(t *testing.T) {
	s := stubFactoryServer(t)
	baseFactory := s.newEngine
	s.newScratchEngine = func(taskID, pwd, modeName string) (*EngineConfig, error) {
		cfg, err := baseFactory(taskID, pwd, modeName)
		if err != nil {
			return nil, err
		}
		cfg.WorkspaceKind = session.WorkspaceScratch
		cfg.Recorder.SetWorkspaceKind(session.WorkspaceScratch)
		return cfg, nil
	}

	createScratch := httptest.NewRecorder()
	s.handleNewSession(createScratch, httptest.NewRequest(
		http.MethodPost, "/api/sessions", strings.NewReader(`{"workspace_kind":"scratch"}`),
	))
	if createScratch.Code != http.StatusOK {
		t.Fatalf("create scratch: code=%d body=%q", createScratch.Code, createScratch.Body.String())
	}

	rec := httptest.NewRecorder()
	s.handleNewSession(rec, httptest.NewRequest(
		http.MethodPost, "/api/sessions", strings.NewReader(`{"workspace_kind":"project"}`),
	))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestActivateExplicitChatDoesNotChangeForeground(t *testing.T) {
	s := stubFactoryServer(t)
	foreground := s.activeEngine()
	baseFactory := s.newEngine
	s.newScratchEngine = func(taskID, pwd, modeName string) (*EngineConfig, error) {
		cfg, err := baseFactory(taskID, pwd, modeName)
		if err != nil {
			return nil, err
		}
		cfg.WorkspaceKind = session.WorkspaceScratch
		if cfg.Recorder != nil {
			cfg.Recorder.SetWorkspaceKind(session.WorkspaceScratch)
		}
		return cfg, nil
	}
	var previous string
	for range 2 {
		rec := httptest.NewRecorder()
		s.handleActivateSession(rec, httptest.NewRequest(http.MethodPost, "/api/sessions/activate", strings.NewReader(`{"workspace_kind":"scratch","source":"cloud"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%d: %s", rec.Code, rec.Body.String())
		}
		var result activationResult
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.WorkspaceKind != session.WorkspaceScratch || result.Pwd == previous {
			t.Fatalf("invalid scratch result: %+v", result)
		}
		if err := managedworkspace.ValidateScratchPath(result.Pwd); err != nil {
			t.Fatal(err)
		}
		if s.activeEngine() != foreground {
			t.Fatal("remote Chat changed Desktop foreground")
		}
		previous = result.Pwd
	}
	for _, body := range []string{`{"workspace_kind":"invalid"}`, `{"workspace_kind":"scratch","project_path":"/tmp/other"}`} {
		rec := httptest.NewRecorder()
		s.handleActivateSession(rec, httptest.NewRequest(http.MethodPost, "/api/sessions/activate", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid selection accepted: %d %s", rec.Code, rec.Body.String())
		}
	}
}

func TestReopenRecordedScratchAfterSwitch(t *testing.T) {
	for name, missing := range map[string]bool{"retained": false, "missing": true} {
		t.Run(name, func(t *testing.T) {
			s := stubFactoryServer(t)
			t.Cleanup(s.CloseAllEngines)
			base := s.newEngine
			s.newScratchEngine = func(id, pwd, mode string) (*EngineConfig, error) {
				cfg, err := base(id, pwd, mode)
				if err != nil {
					return nil, err
				}
				cfg.WorkspaceKind = session.WorkspaceScratch
				cfg.Recorder.SetWorkspaceKind(session.WorkspaceScratch)
				cfg.TodoStore = cfg.Env.TodoStore
				cfg.TodoStore.OnUpdate = func([]tools.TodoItem) {
					t.Error("replaying saved todos triggered an extra write to the journal")
				}
				return cfg, nil
			}
			path, err := managedworkspace.CreateScratch(time.Now())
			if err != nil {
				t.Fatal(err)
			}
			rec, err := session.NewRecorder(path, "prov", "model")
			if err != nil {
				t.Fatal(err)
			}
			rec.SetWorkspaceKind(session.WorkspaceScratch)
			rec.RecordUser("persisted history")
			rec.RecordTodoSnapshot([]session.TodoSnapshotItem{{ID: 1, Title: "saved", Status: "pending"}})
			id := rec.UUID()
			rec.Close()
			if missing {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			open := func() activationResult {
				t.Helper()
				result, err := s.ensureConversationKind(t.Context(), id, t.TempDir(), "", session.WorkspaceProject)
				if err != nil {
					t.Fatal(err)
				}
				if result.Pwd != path || result.WorkspaceKind != session.WorkspaceScratch || result.SessionID != id {
					t.Fatalf("wrong target: %+v", result)
				}
				eng := s.resolveEngine(id)
				s.setActiveEngine(eng)
				if items := eng.todoStore.Items(); len(items) != 1 || items[0].Title != "saved" {
					t.Fatalf("todos were not restored: %v", items)
				}
				return result
			}
			if got := open().ScratchRecreated; got != missing {
				t.Fatalf("recovery flag = %v, want %v", got, missing)
			}
			if info, err := os.Stat(path); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Fatalf("scratch not restored privately: %v %v", info, err)
			}
			next, err := s.ensureConversationKind(t.Context(), "", "", "", session.WorkspaceScratch)
			if err != nil {
				t.Fatal(err)
			}
			s.setActiveEngine(s.resolveEngine(next.SessionID))
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("switching away deleted recorded scratch: %v", err)
			}
			if open().ScratchRecreated {
				t.Fatal("repeated activation should not recreate scratch")
			}
			entries, err := session.LoadSession(id)
			if err != nil || len(entries) != 3 {
				t.Fatalf("history changed after reopening: %d entries, %v", len(entries), err)
			}
		})
	}
}

func TestScratchRestoreNoticeSurvivesFailedActivation(t *testing.T) {
	s := stubFactoryServer(t)
	t.Cleanup(s.CloseAllEngines)
	dir, err := managedworkspace.CreateScratch(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := session.NewRecorder(dir, "prov", "model")
	if err != nil {
		t.Fatal(err)
	}
	rec.SetWorkspaceKind(session.WorkspaceScratch)
	rec.RecordUser("persisted")
	id := rec.UUID()
	rec.Close()
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}

	// A failed factory might already have written data into the new folder.
	file := filepath.Join(dir, "keep")
	s.newScratchEngine = func(_, _, _ string) (*EngineConfig, error) {
		if err := os.WriteFile(file, []byte("saved"), 0o600); err != nil {
			t.Fatal(err)
		}
		return nil, errors.New("configuration unavailable")
	}
	if _, err := s.ensureConversation(t.Context(), id, ""); err == nil {
		t.Fatal("expected activation failure")
	}
	s.newScratchEngine = func(id, pwd, mode string) (*EngineConfig, error) {
		cfg, err := s.newEngine(id, pwd, mode)
		if err != nil {
			return nil, err
		}
		cfg.WorkspaceKind = session.WorkspaceScratch
		cfg.Recorder.SetWorkspaceKind(session.WorkspaceScratch)
		return cfg, nil
	}
	for _, want := range []bool{true, false} {
		result, err := s.ensureConversation(t.Context(), id, "")
		if err != nil || result.ScratchRecreated != want {
			t.Fatalf("retry recovery notice = %v, want %v, err = %v", result.ScratchRecreated, want, err)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "saved" {
		t.Fatalf("lost a file during recovery: %v", err)
	}
}
