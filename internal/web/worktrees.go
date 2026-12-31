package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"time"

	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/worktree"
)

type treeCommand struct {
	Action   string `json:"action"`
	ID       string `json:"id"`
	Base     string `json:"base"`
	Branch   string `json:"branch"`
	Owner    string `json:"owner"`
	Revision string `json:"revision"`
}

type treePreview struct {
	Plan  worktree.Plan     `json:"plan"`
	Trees []worktree.Record `json:"trees"`
}

func (s *Server) handleTaskWorktrees(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sid := req.PathValue("id")
	eng := s.resolveEngine(sid)
	if sid == "" || eng == nil || eng.taskID != sid || eng.env == nil || eng.env.IsRemote() || eng.workspaceKind == session.WorkspaceScratch || !filepath.IsAbs(eng.pwd) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "open a task at a local Git repository root"})
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 30*time.Second)
	defer cancel()
	var cmd treeCommand
	if req.Method == http.MethodPost {
		dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&cmd) != nil || dec.Decode(new(any)) != io.EOF || cmd.Action == "" {
			writeJSON(w, 400, map[string]string{"error": "invalid workspace action"})
			return
		}
	}
	result, err := s.taskWorktrees(ctx, eng, cmd)
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, result)
}

func (s *Server) taskWorktrees(ctx context.Context, eng *Engine, cmd treeCommand) (any, error) {
	m := worktree.Default()
	root, sid := eng.pwd, eng.taskID
	switch cmd.Action {
	case "":
		plan, err := worktree.Preview(ctx, root)
		if err != nil {
			return nil, err
		}
		rows, err := m.List(ctx, root)
		return treePreview{Plan: plan, Trees: rows}, err
	case "create":
		if eng.running.Load() {
			return nil, errors.New("wait for this task to finish before creating a workspace")
		}
		return m.Create(ctx, root, sid, cmd.Base, cmd.Branch)
	}
	r, err := m.Lookup(ctx, root, cmd.ID)
	if err != nil {
		return nil, err
	}
	if cmd.Action == "recycle" || cmd.Action == "restore" {
		if cmd.Owner == "" || cmd.Owner != r.Owner || s.treeBusy(r.Path) {
			return nil, errors.New("return to the source project and stop active tasks and terminals first")
		}
		return m.Move(ctx, root, cmd.ID, cmd.Owner, cmd.Action == "recycle")
	}
	if r.Archived {
		return nil, errors.New("restore this workspace before inspection")
	}
	if cmd.Action == "changes" {
		return treeChanges(ctx, sid, r)
	}
	if s.treeBusyForReview(r.Path) {
		return nil, errors.New("wait for active tasks to finish before recording a review")
	}
	return m.RecordEvidence(ctx, r, cmd.Action, cmd.Revision, func() (string, error) {
		changes, err := treeChanges(ctx, sid, r)
		if err != nil {
			return "", err
		}
		if cmd.Action == "review" {
			for _, file := range changes.Files {
				if file.Binary || file.Truncated {
					return "", errors.New("this change cannot be reviewed as text")
				}
			}
		}
		return changes.Revision, nil
	})
}

func treeChanges(ctx context.Context, sid string, r worktree.Record) (*sessionChanges, error) {
	changes, err := inspectSessionChangesFromBase(ctx, sid, r.Path, r.Base)
	if err != nil {
		return nil, err
	}
	changes.Revision, err = worktree.Revision(ctx, r, changes.Revision)
	return changes, err
}

func (s *Server) treeBusy(path string) bool {
	if active := s.activeEngine(); active != nil && sameProject(active.pwd, path) {
		return true
	}
	return s.treeBusyForReview(path)
}

func sameProject(a, b string) bool {
	if a == b {
		return true
	}
	resolved, err := filepath.EvalSymlinks(a)
	return err == nil && resolved == b
}

func (s *Server) treeBusyForReview(path string) bool {
	s.tasksMu.RLock()
	engines := make([]*Engine, 0, len(s.tasks))
	for _, eng := range s.tasks {
		engines = append(engines, eng)
	}
	s.tasksMu.RUnlock()
	for _, eng := range engines {
		if !sameProject(eng.pwd, path) {
			continue
		}
		if eng.running.Load() {
			return true
		}
		if eng.env != nil && eng.env.Subagents != nil {
			for _, task := range eng.env.Subagents.Activities("") {
				if !task.Status.Terminal() {
					return true
				}
			}
		}
		if s.ptyMgr != nil && s.ptyMgr.owns(eng.taskID) {
			return true
		}
	}
	return false
}
func (m *ptyManager) owns(task string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.sessions {
		if p.ownerID == task {
			return true
		}
	}
	return false
}
