package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/cnjack/jcode/internal/checks"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/hooks"
	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/worktree"
)

// A retry is a separate local run. It neither resubmits the old turn nor
// accepts a command, working directory or previous result from the client.
func (s *Server) handleTaskChecks(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sid := r.PathValue("id")
	eng := s.resolveEngine(sid)
	if sid == "" || eng == nil || eng.taskID != sid || eng.env == nil || eng.workspaceKind == session.WorkspaceScratch || eng.env.IsRemote() {
		if r.Method == http.MethodGet {
			writeJSON(w, 200, nil)
		} else {
			writeJSON(w, 409, map[string]string{"error": "checks require an open local project"})
		}
		return
	}
	ctx := r.Context()
	cwd := eng.env.Pwd()
	load := func() []hooks.CheckSpec {
		_, specs := hooks.Completion(hooks.NewSessionDispatcher(config.ConfigDir(), cwd, sid, config.Logger().Printf))
		return specs
	}
	if r.Method == http.MethodGet {
		report, err := checks.Latest(ctx, sid, cwd, load())
		if err != nil {
			writeJSON(w, 409, map[string]string{"error": "check report unavailable"})
			return
		}
		if report != nil && r.URL.Query().Get("logs") != report.ID {
			hideCheckLogs(report)
		}
		writeJSON(w, 200, report)
		return
	}
	var req struct {
		ID string `json:"report_id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || req.ID == "" {
		writeJSON(w, 400, map[string]string{"error": "expected a check report id"})
		return
	}
	// Authorize the transaction that claims the engine, like a chat turn.
	// Do not keep control locked for the lifetime of a long-running check.
	endWrite := s.engineWrite(w, r, eng)
	if endWrite == nil {
		return
	}
	eng.admissionMu.Lock()
	if !s.tryStartEngine(eng) {
		eng.admissionMu.Unlock()
		endWrite()
		writeJSON(w, 409, map[string]string{"error": "session is busy"})
		return
	}
	run, cancel := context.WithCancel(ctx)
	eng.emu.Lock()
	eng.runGen++
	gen := eng.runGen
	eng.runCancel = cancel
	eng.emu.Unlock()
	eng.admissionMu.Unlock()
	endWrite()
	s.setTaskStatus(eng, true)
	defer func() {
		cancel()
		eng.emu.Lock()
		current := gen == eng.runGen
		if current {
			eng.runCancel = nil
			eng.running.Store(false)
		}
		eng.emu.Unlock()
		if current {
			s.setTaskStatus(eng, false)
		}
	}()
	release, err := worktree.Default().AcquirePath(run, cwd)
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": "working directory unavailable"})
		return
	}
	if release != nil {
		defer release()
	}
	if eng.env.IsRemote() || eng.env.Pwd() != cwd {
		writeJSON(w, 409, map[string]string{"error": "session target changed"})
		return
	}
	report, err := checks.Run(run, sid, cwd, load(), req.ID)
	if err != nil && (report == nil || !errors.Is(err, context.Canceled)) {
		writeJSON(w, 409, map[string]string{"error": "check report or configuration changed, refresh before retrying"})
		return
	}
	hideCheckLogs(report)
	writeJSON(w, 200, report)
}

func hideCheckLogs(report *checks.Report) {
	for i := range report.Results {
		report.Results[i].Log = ""
	}
}
