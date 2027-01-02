package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/cnjack/jcode/internal/automation"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/mode"
	"github.com/cnjack/jcode/internal/session"
)

// taskItem is the sidebar's view of a session: its persisted metadata plus a
// live-running flag, with created_at normalized from the on-disk start_time.
// Both the task list and the metadata-update endpoint return this exact shape so
// the web client can splice an updated task straight into its list without the
// field drifting (start_time vs created_at) that would blank created_at and
// scramble the recency sort.
type taskItem struct {
	UUID           string                `json:"uuid"`
	Project        string                `json:"project"`
	WorkspaceKind  session.WorkspaceKind `json:"workspace_kind"`
	CreatedAt      string                `json:"created_at"`
	UpdatedAt      string                `json:"updated_at,omitempty"`
	Provider       string                `json:"provider"`
	Model          string                `json:"model"`
	Agent          string                `json:"agent,omitempty"`
	Title          string                `json:"title,omitempty"`
	Pinned         bool                  `json:"pinned"`
	Archived       bool                  `json:"archived"`
	Unread         bool                  `json:"unread"`
	Status         string                `json:"status,omitempty"`
	Running        bool                  `json:"running"`
	ArtifactCount  int                   `json:"artifact_count,omitempty"`
	ArtifactUnseen bool                  `json:"artifact_unseen,omitempty"`
}

type sessionDeleteAutomation struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	HumanSchedule string `json:"human_schedule"`
	Enabled       bool   `json:"enabled"`
}

type sessionDeleteImpact struct {
	Automations []sessionDeleteAutomation `json:"automations"`
}

func deleteImpactFor(automations []*automation.Automation) sessionDeleteImpact {
	items := make([]sessionDeleteAutomation, 0, len(automations))
	for _, item := range automations {
		items = append(items, sessionDeleteAutomation{
			ID: item.ID, Name: item.Name, HumanSchedule: automation.HumanSchedule(item.Trigger), Enabled: item.Enabled,
		})
	}
	return sessionDeleteImpact{Automations: items}
}

func hasRunningAutomation(st *automation.Store, automations []*automation.Automation) bool {
	for _, item := range automations {
		if st.State(item.ID).LastStatus == automation.StatusRunning {
			return true
		}
	}
	return false
}

func (s *Server) handleSessionDeleteImpact(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session id is required"})
		return
	}
	meta, err := session.FindSessionMeta(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if meta == nil && s.resolveEngine(id) == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	if s.automations == nil {
		writeJSON(w, http.StatusOK, sessionDeleteImpact{Automations: []sessionDeleteAutomation{}})
		return
	}
	related, err := s.automations.ListByOwnerSession(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, deleteImpactFor(related))
}

func newTaskItem(m *session.SessionMeta, project string, running bool) taskItem {
	return taskItem{
		UUID:           m.UUID,
		Project:        project,
		WorkspaceKind:  effectiveSessionWorkspaceKind(m),
		CreatedAt:      m.StartTime,
		UpdatedAt:      m.UpdatedAt,
		Provider:       m.Provider,
		Model:          m.Model,
		Agent:          m.Agent,
		Title:          m.Title,
		Pinned:         m.Pinned,
		Archived:       m.Archived,
		Unread:         m.Unread,
		Status:         m.Status,
		Running:        running,
		ArtifactCount:  m.ArtifactCount,
		ArtifactUnseen: m.ArtifactUnseen,
	}
}

// isTaskRunning reports whether a live engine for this task id is mid-run.
func (s *Server) isTaskRunning(id string) bool {
	s.tasksMu.RLock()
	defer s.tasksMu.RUnlock()
	e := s.tasks[id]
	return e != nil && e.running.Load()
}

// handleListAllTasks returns every session across all projects (flat list,
// each tagged with its project path) so the web sidebar can render a
// Workspace > Project > Task tree without switching the active project.
func (s *Server) handleListAllTasks(w http.ResponseWriter, r *http.Request) {
	all, err := session.ListAllSessions()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// Snapshot which task ids are currently running (live engines) so the sidebar
	// can show a running indicator even on a fresh page load.
	running := make(map[string]bool)
	s.tasksMu.RLock()
	for id, e := range s.tasks {
		if e != nil && e.running.Load() {
			running[id] = true
		}
	}
	s.tasksMu.RUnlock()

	items := make([]taskItem, 0)
	for project, metas := range all {
		for i := range metas {
			m := &metas[i]
			// Automation runs are surfaced on the Automations page ("Recent
			// runs"), not the main task list — exclude them here so a nightly
			// automation doesn't bury the sidebar.
			if m.AutomationID != "" {
				continue
			}
			items = append(items, newTaskItem(m, project, running[m.UUID]))
		}
	}
	writeJSON(w, http.StatusOK, items)
}

// projectItem is the sidebar's view of a project: its path plus the persisted
// last-activity timestamp. The timestamp lives at the project level (bumped on
// session create / turn start / turn end) and is deliberately NOT recomputed
// from the surviving sessions, so deleting a conversation never reorders the
// project list.
type projectItem struct {
	Path          string                `json:"path"`
	UpdatedAt     string                `json:"updated_at,omitempty"`
	WorkspaceKind session.WorkspaceKind `json:"workspace_kind"`
}

// handleListProjects returns every project that has persisted metadata (last
// activity timestamp) so the sidebar can order project groups by a stable,
// delete-resistant timestamp instead of re-deriving it from child sessions.
func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	meta, err := session.ListProjectMeta()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	items := make([]projectItem, 0, len(meta))
	for path, pm := range meta {
		items = append(items, projectItem{
			Path: path, UpdatedAt: pm.UpdatedAt,
			WorkspaceKind: session.NormalizeWorkspaceKind(pm.WorkspaceKind),
		})
	}
	writeJSON(w, http.StatusOK, items)
}

// handleUpdateTask applies a partial metadata update (pin/archive/unread/title)
// to a task by uuid across all projects.
func (s *Server) handleUpdateTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Pinned   *bool   `json:"pinned"`
		Archived *bool   `json:"archived"`
		Unread   *bool   `json:"unread"`
		Title    *string `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	meta, err := session.UpdateSessionMeta(id, func(m *session.SessionMeta) {
		if req.Pinned != nil {
			m.Pinned = *req.Pinned
		}
		if req.Archived != nil {
			m.Archived = *req.Archived
		}
		if req.Unread != nil {
			m.Unread = *req.Unread
		}
		if req.Title != nil {
			m.Title = *req.Title
		}
		// Deliberately do NOT bump UpdatedAt here. UpdatedAt is the "last activity"
		// key the sidebar sorts by, and activity means a real turn (a user prompt →
		// setTaskStatus on run start/end), not a metadata edit. Bumping it on
		// pin/archive/mark-read/rename made a task jump to the top of the recency
		// sort the instant it was opened (open marks it read), which is exactly the
		// reordering we don't want. Resuming/opening a session must not reorder it.
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if meta == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	// Echo the same normalized task shape the list endpoint returns (created_at,
	// running, …) — not the raw SessionMeta — so the client can splice the result
	// straight back into its task list without corrupting the recency sort.
	writeJSON(w, http.StatusOK, newTaskItem(meta, meta.Project, s.isTaskRunning(id)))
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	metas, err := session.ListSessions(s.activePwd())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	type sessionItem struct {
		UUID      string `json:"uuid"`
		CreatedAt string `json:"created_at"`
		Provider  string `json:"provider"`
		Model     string `json:"model"`
		Agent     string `json:"agent,omitempty"`
		Title     string `json:"title,omitempty"`
	}

	items := make([]sessionItem, 0, len(metas))
	for _, m := range metas {
		// Match /api/tasks: automation run sessions live only in Automations >
		// Recent runs. The active-project fallback must not reinsert them into the
		// conversation sidebar under their backing scratch directory.
		if m.AutomationID != "" {
			continue
		}
		items = append(items, sessionItem{
			UUID:      m.UUID,
			CreatedAt: m.StartTime,
			Provider:  m.Provider,
			Model:     m.Model,
			Agent:     m.Agent,
			Title:     m.Title,
		})
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// The UI keeps a small in-memory replay cache. Still authorize and read
	// every request; never persist conversation contents in an HTTP cache.
	w.Header().Set("Cache-Control", "private, no-store")
	previous, _ := strconv.Unquote(r.Header.Get("If-None-Match"))
	entries, revision, err := session.LoadSessionIfChanged(id, previous)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("ETag", `"`+revision+`"`)
	if previous == revision {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session id is required"})
		return
	}
	policy := automation.SessionAutomationPolicy(r.URL.Query().Get("automation_policy"))
	if policy != "" && policy != automation.SessionAutomationDelete && policy != automation.SessionAutomationDetach {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "automation_policy must be 'delete' or 'detach'"})
		return
	}
	if s.automations != nil {
		related, err := s.automations.ListByOwnerSession(id)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if hasRunningAutomation(s.automations, related) {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "a related automation is currently running", "code": "conversation_automation_running",
			})
			return
		}
		if len(related) > 0 && policy == "" {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": "conversation has related automations", "code": "conversation_has_automations",
				"automations": deleteImpactFor(related).Automations,
			})
			return
		}
	}
	// Serialize with activation, then atomically reject running tasks and detach
	// non-active engines under the lifecycle order taskCreateMu -> tasksMu -> mu.
	// Active engines stay live but have their recorder reset while run claims are
	// blocked, so the deleted file cannot be reopened between check and delete.
	s.taskCreateMu.Lock()
	s.tasksMu.Lock()
	s.mu.Lock()
	eng := s.tasks[id]
	if active := s.Engine; eng == nil && active != nil && active.taskID == id {
		eng = active
	}
	if eng != nil && !eng.retired.Load() && eng.running.Load() {
		s.mu.Unlock()
		s.tasksMu.Unlock()
		s.taskCreateMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "agent is currently running"})
		return
	}
	var automationSnapshot automation.SessionAutomationSnapshot
	if s.automations != nil {
		if policy == "" {
			// Re-check while activation/run claims are blocked. A conversation-bound
			// automation may have been created after the preflight response.
			related, err := s.automations.ListByOwnerSession(id)
			if err != nil {
				s.mu.Unlock()
				s.tasksMu.Unlock()
				s.taskCreateMu.Unlock()
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			if len(related) > 0 {
				s.mu.Unlock()
				s.tasksMu.Unlock()
				s.taskCreateMu.Unlock()
				writeJSON(w, http.StatusConflict, map[string]any{
					"error": "conversation has related automations", "code": "conversation_has_automations",
					"automations": deleteImpactFor(related).Automations,
				})
				return
			}
		} else {
			related, err := s.automations.ListByOwnerSession(id)
			if err != nil {
				s.mu.Unlock()
				s.tasksMu.Unlock()
				s.taskCreateMu.Unlock()
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			if hasRunningAutomation(s.automations, related) {
				s.mu.Unlock()
				s.tasksMu.Unlock()
				s.taskCreateMu.Unlock()
				writeJSON(w, http.StatusConflict, map[string]string{
					"error": "a related automation is currently running", "code": "conversation_automation_running",
				})
				return
			}
			automationSnapshot, err = s.automations.ResolveOwnerSession(id, policy)
			if err != nil {
				s.mu.Unlock()
				s.tasksMu.Unlock()
				s.taskCreateMu.Unlock()
				if errors.Is(err, automation.ErrOwnerAutomationRunning) {
					writeJSON(w, http.StatusConflict, map[string]string{
						"error": "a related automation is currently running", "code": "conversation_automation_running",
					})
					return
				}
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}
	}
	uploadLocked := eng != nil
	if uploadLocked {
		eng.uploadMu.Lock()
		eng.uploadGeneration++
	}
	var teardown *Engine
	if eng != nil && !eng.retired.Load() {
		if s.Engine == eng {
			eng.toolOverrideMu.Lock()
			eng.emu.Lock()
			if eng.recorder != nil && eng.recorder.UUID() == id {
				eng.recorder.Close()
				eng.recorder = nil
				eng.history = nil
			}
			eng.emu.Unlock()
			eng.toolOverrideMu.Unlock()
		} else if s.tasks[id] == eng {
			eng.retired.Store(true)
			delete(s.tasks, id)
			teardown = eng
		}
	}
	// Resolve the owning project across all projects while activation/run claims
	// remain blocked; otherwise a concurrent first message could resurrect it.
	_, deleteErr := session.DeleteSessionByUUID(id)
	if deleteErr == nil && eng != nil {
		eng.deleted.Store(true)
	}
	s.mu.Unlock()
	s.tasksMu.Unlock()
	s.taskCreateMu.Unlock()
	if teardown != nil {
		teardown.teardown()
	}
	if deleteErr == nil {
		removeLocalTaskUploads(id)
	}
	if uploadLocked {
		eng.uploadMu.Unlock()
	}
	if deleteErr != nil {
		if s.automations != nil {
			if rollbackErr := s.automations.RestoreSessionAutomations(automationSnapshot); rollbackErr != nil {
				config.Logger().Printf("[automation] failed to roll back session deletion policy for %s: %v", id, rollbackErr)
			}
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": deleteErr.Error()})
		return
	}
	if store, err := s.cloudSyncStoreLoad(); err != nil {
		config.Logger().Printf("[cloud] sync store unavailable while deleting session %s: %v", id, err)
	} else if err := store.Delete(id); err != nil {
		config.Logger().Printf("[cloud] failed to remove deleted session %s from sync store: %v", id, err)
	}
	if s.wsBroker != nil {
		s.wsBroker.forget(id)
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleTruncateHistory(w http.ResponseWriter, r *http.Request) {
	eng := s.activeEngine()
	endWrite := s.engineWrite(w, r, eng)
	if endWrite == nil {
		return
	}
	defer endWrite()
	if eng == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no active task"})
		return
	}
	if eng.running.Load() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "agent is currently running"})
		return
	}

	var req struct {
		// BeforeUserMessage: keep all history entries that come before the
		// Nth user message (0-indexed). Everything from that user message
		// onward is discarded. Pass 0 to clear everything.
		BeforeUserMessage int    `json:"before_user_message"`
		TaskID            string `json:"task_id,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}

	if req.TaskID != "" && req.TaskID != eng.taskID {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the active conversation changed"})
		return
	}
	if !s.tryStartEngine(eng) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the active conversation is busy or unavailable"})
		return
	}
	defer eng.running.Store(false)
	// Capture the recorder under eng.emu (same lock submitMessage uses) but do
	// file I/O outside the lock.
	eng.emu.Lock()
	rec := eng.recorder
	eng.emu.Unlock()
	sessionID := ""
	if rec != nil {
		sessionID = rec.UUID()
	}

	if req.TaskID != "" && sessionID != req.TaskID {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the original recording is unavailable"})
		return
	}

	// Persist first — if the file rewrite fails we abort without touching
	// the in-memory history so state never diverges.
	if rec != nil {
		if err := rec.TruncateAtUserMessage(req.BeforeUserMessage); err != nil {
			config.Logger().Printf("[truncate] rewrite session file failed: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to truncate session file"})
			return
		}
	}

	// Now truncate in-memory history under eng.emu.
	eng.emu.Lock()
	truncAt := 0
	if req.BeforeUserMessage > 0 {
		userCount := 0
		truncAt = len(eng.history) // default: keep all
		for i, msg := range eng.history {
			if msg.Role == schema.User {
				if userCount == req.BeforeUserMessage {
					truncAt = i
					break
				}
				userCount++
			}
		}
	}
	if truncAt == 0 {
		eng.history = nil
	} else {
		eng.history = eng.history[:truncAt]
	}
	eng.emu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"session_id": sessionID,
	})
}

// writeResumeReply answers a resume request (POST /api/sessions with a
// session_id) with everything the client needs to repaint the conversation in
// ONE round trip: the raw JSONL entries it replays into its timeline, plus the
// server-truth state it would otherwise fetch with four more serial requests
// (status / goal / todos). entries is omitted when the session file could not
// be read; the client then falls back to GET /api/sessions/{id}. The server
// already loads the entries to reconstruct the engine state, so this reuses
// that read instead of doing a second one for the client.
func (s *Server) writeResumeReply(w http.ResponseWriter, eng *Engine, entries []session.Entry) {
	resp := s.statusSnapshot(eng)
	resp["status"] = "ok"
	resp["session_id"] = eng.taskID
	if entries != nil {
		savedAgent := session.ReconstructState(entries).Agent
		if currentAgent := eng.curAgentRole(); savedAgent != currentAgent {
			entries = append(append([]session.Entry(nil), entries...), session.Entry{
				Type: session.EntryAgentChange, Agent: currentAgent,
				Timestamp: time.Now().Format(time.RFC3339),
			})
		}
		resp["entries"] = entries
	}
	if eng.env != nil && eng.env.GoalStore != nil {
		resp["goal"] = eng.env.GoalStore.Get()
	} else {
		resp["goal"] = nil
	}
	if eng.todoStore != nil {
		resp["todos"] = eng.todoStore.Items()
	} else {
		resp["todos"] = []any{}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleNewSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID         string                `json:"session_id,omitempty"`
		Pwd               string                `json:"pwd,omitempty"`
		WorkspaceKind     session.WorkspaceKind `json:"workspace_kind,omitempty"`
		ExpectedSessionID *string               `json:"expected_session_id,omitempty"`
		RequireIdle       bool                  `json:"require_idle,omitempty"`
		// Source is the optional channel label ("console"/"mobile") the cloud
		// relay passes through when the session is created from the cloud —
		// such sessions are always stamped as cloud-synced (M19).
		Source string `json:"source,omitempty"`
	}
	// The body is optional (empty = brand-new task → EOF), but a non-empty
	// malformed body should be rejected rather than creating a zero-value task.
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil && err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if req.WorkspaceKind != "" && req.WorkspaceKind != session.WorkspaceProject && req.WorkspaceKind != session.WorkspaceScratch {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid workspace_kind"})
		return
	}

	guarded := req.ExpectedSessionID != nil || req.RequireIdle
	guardExpectedSessionID := req.ExpectedSessionID
	if guarded {
		// Keep task creation serialized through the authoritative focus check and
		// any candidate cleanup. The active pointer/running state can still change
		// during the slow build; focusEngineGuarded revalidates both at commit.
		s.taskCreateMu.Lock()
		defer s.taskCreateMu.Unlock()
		var failure activeEngineGuardFailure
		guardExpectedSessionID, failure = s.snapshotActiveEngineGuard(
			guardExpectedSessionID, req.RequireIdle,
		)
		if failure != "" {
			writeFreshSessionGuardConflict(w, failure)
			return
		}
	}

	// Build or recover the task without changing the foreground until every
	// remote connection and hydration step has succeeded. This is the same cold
	// activation path used by Cloud commands, so a persisted SSH/Docker UUID can
	// never silently fall back to a local engine.
	var (
		result activationResult
		err    error
	)
	if guarded {
		result, err = s.ensureConversationLocked(
			r.Context(), req.SessionID, req.Pwd, req.Source, req.WorkspaceKind,
		)
	} else {
		result, err = s.ensureConversationKind(
			r.Context(), req.SessionID, req.Pwd, req.Source, req.WorkspaceKind,
		)
	}
	if err != nil {
		writeConversationActivationError(w, err)
		return
	}
	eng := s.resolveEngine(result.SessionID)
	if eng == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "activated task is unavailable"})
		return
	}
	if guarded {
		if failure := s.focusEngineGuarded(eng, guardExpectedSessionID, req.RequireIdle); failure != "" {
			if result.Activated {
				s.discardEngineCandidate(
					eng,
					req.SessionID == "" && eng.workspaceKind == session.WorkspaceScratch,
				)
			}
			writeFreshSessionGuardConflict(w, failure)
			return
		}
	} else {
		s.setActiveEngine(eng)
	}

	if req.SessionID == "" {
		s.wsBroker.Broadcast(WSEvent{TaskID: eng.taskID, Type: "session_reset", Data: map[string]string{}})
		resp := s.statusSnapshot(eng)
		resp["status"] = "ok"
		resp["session_id"] = eng.taskID
		writeJSON(w, http.StatusOK, resp)
		return
	}

	entries, loadErr := session.LoadSession(req.SessionID)
	if loadErr != nil {
		config.Logger().Printf("[web] resume: embedded entries unavailable for %s (client falls back to GET): %v", req.SessionID, loadErr)
	}
	s.writeResumeReply(w, eng, entries)
}

func writeFreshSessionGuardConflict(w http.ResponseWriter, failure activeEngineGuardFailure) {
	message := "active task changed while creating a fresh task"
	if failure == activeEngineBusy {
		message = "active task started running while creating a fresh task"
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":  message,
		"code":   "fresh_session_guard_failed",
		"reason": failure,
	})
}

func restoredWebSessionMode(saved string) mode.SessionMode {
	restored := mode.Parse(saved)
	if restored == mode.Plan {
		return mode.Approval
	}
	return restored
}
