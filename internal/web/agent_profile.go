package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"weak"

	"github.com/cloudwego/eino/adk"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/model"
	"github.com/cnjack/jcode/internal/toolpolicy"
)

type RuntimeTool struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Exposure string `json:"exposure"`
	Approval string `json:"approval"`
}

type AgentProfile struct {
	Version  int                `json:"version"`
	Revision uint64             `json:"revision"`
	Mode     string             `json:"mode"`
	Roles    []model.RoleTarget `json:"roles"`
	Tools    []RuntimeTool      `json:"tools"`
	Disabled []string           `json:"disabled"`
	Stale    bool               `json:"stale,omitempty"`
}

// AgentProfiles is owned by a single Engine. Candidate agents can be built
// concurrently and then discarded. Only return the profile for the agent the
// Engine actually installed, without holding old agents or their credentials.
type AgentProfiles struct {
	mu      sync.Mutex
	byAgent map[weak.Pointer[adk.ChatModelAgent]]AgentProfile
}

func (p *AgentProfiles) Record(ag *adk.ChatModelAgent, profile AgentProfile) {
	if ag == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byAgent == nil {
		p.byAgent = make(map[weak.Pointer[adk.ChatModelAgent]]AgentProfile)
	}
	for ref := range p.byAgent {
		if ref.Value() == nil {
			delete(p.byAgent, ref)
		}
	}
	profile.Version = 1
	p.byAgent[weak.Make(ag)] = profile
}

func (p *AgentProfiles) lookup(ag *adk.ChatModelAgent) (AgentProfile, bool) {
	if p == nil || ag == nil {
		return AgentProfile{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	result, ok := p.byAgent[weak.Make(ag)]
	return result, ok
}

func (e *Engine) profile() (AgentProfile, bool) {
	e.emu.Lock()
	defer e.emu.Unlock()
	snapshot, ok := e.profiles.lookup(e.agent)
	snapshot.Revision = e.agentRevision
	snapshot.Mode = e.mode
	snapshot.Stale = e.catalogFailed.Load()
	return snapshot, ok
}

func (s *Server) handleAgentProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	eng := s.resolveEngine(r.URL.Query().Get("task_id"))
	if eng == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task unavailable"})
		return
	}
	profile, ok := eng.profile()
	if !ok {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "no active model, choose an available provider"})
		return
	}
	writeJSON(w, http.StatusOK, profile)
}

// Tool exclusions are installation-wide. Apply a named delta to the current
// file so stale clients cannot replace unrelated settings. A project exclusion
// is never removed by toggling the user's preference.
func (s *Server) handleToolRestriction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID   string  `json:"task_id"`
		Revision *uint64 `json:"revision"`
		Tool     string  `json:"tool"`
		Disable  *bool   `json:"disable"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || req.Disable == nil || req.Tool == "" || req.TaskID == "" || req.Revision == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tool preference"})
		return
	}
	eng := s.resolveEngine(req.TaskID)
	if eng == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task unavailable"})
		return
	}
	end := s.engineWrite(w, r, eng)
	if end == nil {
		return
	}
	defer end()
	if !s.saveToolRestriction(w, eng, req.Tool, *req.Disable, *req.Revision) {
		return
	}
	if err := s.rebuildToolAgents(); err != nil {
		config.Logger().Printf("[tools] exclusions saved but rebuild failed")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "settings saved but reload failed", "code": "agent_refresh_failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) saveToolRestriction(w http.ResponseWriter, eng *Engine, name string, disable bool, revision uint64) bool {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	p, ok := eng.profile()
	valid := slices.ContainsFunc(p.Tools, func(t RuntimeTool) bool { return t.Name == name })
	if !disable {
		valid = slices.Contains(p.Disabled, name)
	}
	if s.cfg == nil || !ok || p.Stale || !valid || p.Revision != revision || eng.running.Load() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "refresh the profile of an idle task before changing exclusions"})
		return false
	}
	conflict := errors.New("preference already changed or set by project")
	saved, err := config.MutateConfig(func(cfg *config.Config) error {
		names := toolpolicy.Disable(cfg.DisabledTools).Names()
		if slices.Contains(names, name) == disable {
			return conflict
		}
		if disable {
			names = append(names, name)
		} else {
			names = slices.DeleteFunc(names, func(n string) bool { return n == name })
		}
		slices.Sort(names)
		cfg.DisabledTools = names
		return nil
	})
	if errors.Is(err, conflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "check the project restrictions or refresh the policy"})
		return false
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save tool restrictions"})
		return false
	}
	s.publishConfigSnapshotLocked(saved)
	return true
}
