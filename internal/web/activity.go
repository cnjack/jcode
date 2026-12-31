package web

import (
	"net/http"
)

// Activity is a view of a live engine. Looking at a session must never
// create an engine, focus another task or restart work.
func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, child := r.PathValue("id"), r.PathValue("child")
	eng := s.resolveEngine(id)
	if id == "" || eng == nil || eng.taskID != id || eng.env == nil || eng.env.Subagents == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task not active"})
		return
	}
	m := eng.env.Subagents
	if child == "" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, m.Activities(""))
		return
	}
	t, err := m.Activity(child)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "activity not found"})
		return
	}
	if r.Method == http.MethodPost {
		if !t.Status.Terminal() {
			if err := m.StopActivity(child); err != nil {
				writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
				return
			}
			if current, err := m.Activity(child); err == nil {
				t = current
			} else {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		}
		t.Output = ""
	}
	writeJSON(w, http.StatusOK, t)
}
