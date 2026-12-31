package web

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/worktree"
)

type reviewSnapshot struct {
	*sessionChanges
	Checks    []session.Verification `json:"checks"`
	Reviewed  string                 `json:"reviewed,omitempty"`
	DiffCheck string                 `json:"diff_check,omitempty"`
}

func inspectReview(ctx context.Context, sid, pwd string) (*reviewSnapshot, error) {
	base, err := worktree.Default().ReviewBase(ctx, pwd)
	if err != nil {
		return nil, err
	}
	changes, err := inspectSessionChangesFromBase(ctx, sid, base.Path, base.Base)
	if err != nil {
		return nil, err
	}
	if base.Base == "" {
		base.Base = changes.BaseSHA
		base.Branch = changes.Branch
	}
	if changes.Head == "" || base.Branch == "" || changes.Branch != base.Branch {
		changes.Revision = ""
	}
	if changes.Revision != "" {
		changes.Revision, err = worktree.Revision(ctx, base, changes.Revision)
		if err != nil {
			return nil, err
		}
	}
	return &reviewSnapshot{sessionChanges: changes, Checks: []session.Verification{}, Reviewed: base.Review, DiffCheck: base.Check}, nil
}

func (s *Server) handleReviewSnapshot(ctx context.Context, w http.ResponseWriter, sid, pwd string) {
	w.Header().Set("Cache-Control", "no-store")
	eng := s.resolveEngine(sid)
	if eng == nil || eng.taskID != sid || eng.pwd != pwd || eng.env == nil || eng.env.IsRemote() || eng.workspaceKind == session.WorkspaceScratch {
		writeJSON(w, 409, map[string]string{"error": "open a local project session before reviewing its changes"})
		return
	}
	snapshot, err := inspectReview(ctx, sid, pwd)
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	for _, check := range session.RecentVerifications(sid) {
		if verificationCommand(check.Command) && check.Completed != "" && len(check.Before) == 64 {
			snapshot.Checks = append(snapshot.Checks, check)
		}
	}
	writeJSON(w, 200, snapshot)
}

// Keep the recognizer small. Arguments with arbitrary values, shell pipelines,
// wrappers, environment assignments and secrets must not enter the review UI.
var checkCommand = regexp.MustCompile(`^(go (test|vet)( -race)?( -count=1)?( \./[a-zA-Z0-9_./-]+)?|make (test|lint|lint-web|lint-go|check)|npm (run )?(test|lint|check)|pnpm (run )?(test|lint|check)( --run)?|cargo (test|check|clippy)|pytest|python3? -m pytest|mvn test|bun test)$`)

func verificationCommand(cmd string) bool {
	return len(cmd) <= 200 && checkCommand.MatchString(cmd) && !strings.Contains(cmd, "../")
}

func (e *Engine) beginReviewCheck(ctx context.Context, pwd, command string) func(int) {
	if !verificationCommand(command) || pwd != e.pwd || e.workspaceKind == session.WorkspaceScratch {
		return nil
	}
	e.emu.Lock()
	rec := e.recorder
	e.emu.Unlock()
	if rec == nil {
		return nil
	}
	sid := rec.UUID()
	if sid == "" || sid != e.taskID {
		return nil
	}
	readRevision := func() string {
		readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if state, err := inspectReview(readCtx, sid, pwd); err == nil {
			return state.Revision
		}
		return ""
	}
	before := readRevision()
	if before == "" {
		return nil
	}
	return func(code int) {
		record := session.Verification{Command: command, Before: before, After: readRevision(), ExitCode: code, Completed: time.Now().UTC().Format(time.RFC3339Nano)}
		if err := rec.RecordVerification(sid, record); err != nil {
			config.Logger().Printf("record check for %s: %v", sid, err)
		}
	}
}

func staleReview(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]string{"code": "review_changed", "error": "refresh the changes and verify the selected lines"})
}

func (e *Engine) reviewCurrent(ctx context.Context, revision string) bool {
	if e.env == nil || e.env.IsRemote() || e.workspaceKind == session.WorkspaceScratch || len(revision) != 64 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	snap, err := inspectReview(ctx, e.taskID, e.pwd)
	return err == nil && snap.Revision == revision
}
