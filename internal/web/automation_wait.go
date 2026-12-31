package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cnjack/jcode/internal/automation"
	"github.com/cnjack/jcode/internal/cloud"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/flow"
	"github.com/cnjack/jcode/internal/session"
)

func (r automationRunner) EntryWorkflow(a *automation.Automation) (flow.Workflow, bool) {
	if !strings.HasPrefix(a.Prompt, "/") {
		return flow.Workflow{}, false
	}
	name, _, _ := strings.Cut(a.Prompt, " ")
	if r.s.skillLoader != nil && r.s.skillLoader.GetBySlash(name) != nil {
		return flow.Workflow{}, false
	}
	l := flow.NewLoader()
	if automationWorkspaceKind(a.ProjectPath) != session.WorkspaceScratch {
		l.LoadProject(a.ProjectPath)
	}
	return l.GetBySlash(name)
}

var errWaitAccess = errors.New("check the selected account and receiver in local settings")

func (r automationRunner) CheckAccess(ctx context.Context, a *automation.Automation) (automation.Access, error) {
	target, cfg, err := r.s.automationSelection(a, nil)
	if err != nil {
		return automation.Access{}, err
	}
	return r.s.automationAccess(ctx, a, target, cfg)
}

// Bind a managed login to its concrete account, including when the provider
// follows the default. Pin that account in this turn's private config copy.
func (s *Server) automationAccess(ctx context.Context, a *automation.Automation, t automation.ModelTarget, cfg *config.Config) (automation.Access, error) {
	result := automation.Access{Target: t}
	if name := a.Wait.Receiver; name != "" {
		receiver, ok := cfg.AutomationReceivers[name]
		if !ok {
			return automation.Access{}, errWaitAccess
		}
		result.Receiver.URL = receiver.URL
		if receiver.TokenEnv != "" {
			result.Receiver.Token = os.Getenv(receiver.TokenEnv)
			if result.Receiver.Token == "" {
				return automation.Access{}, errWaitAccess
			}
		}
	}
	p := cfg.GetProviders()[t.Provider]
	var account any
	switch {
	case t.Cloud:
		creds, err := cloud.LoadCredentials()
		if err != nil || creds == nil || creds.DeviceToken == "" || creds.DeviceID == "" {
			return automation.Access{}, errWaitAccess
		}
		account = []string{creds.CloudURL, creds.DeviceID, creds.DeviceToken}
	case p == nil:
		return automation.Access{}, errWaitAccess
	case p.Auth != nil:
		status := s.providerAuthStatus(ctx, p.Auth)
		if status == nil {
			return automation.Access{}, errWaitAccess
		}
		id := p.Auth.AccountID
		if id == "" {
			id = status.DefaultAccountID
		}
		for _, candidate := range status.Accounts {
			if candidate.ID == id && id != "" && !candidate.RequiresReauth {
				account = candidate
				break
			}
		}
		if account == nil {
			return automation.Access{}, errWaitAccess
		}
		p.Auth.AccountID = id
		if _, err := s.validateProviderBinding(ctx, t.Provider, p.Auth); err != nil {
			return automation.Access{}, errWaitAccess
		}
	}
	b, err := json.Marshal([]any{p, account, result.Receiver})
	if err != nil {
		return automation.Access{}, errWaitAccess
	}
	result.Identity = fmt.Sprintf("%x", sha256.Sum256(b))
	return result, nil
}

func (s *Server) handleAutomationWait(w http.ResponseWriter, r *http.Request) {
	st, ok := s.autoStore(w)
	if !ok {
		return
	}
	var d automation.Decision
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&d) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid wait decision"})
		return
	}
	id := r.PathValue("id")
	if st.Get(id) == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "automation not found"})
		return
	}
	runner := s.AutomationRunner()
	if err := automation.Decide(r.Context(), st, runner, id, d); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	state := st.State(id)
	if c := state.Checkpoint; c != nil && state.Active() && c.NeedsAdvance(time.Now()) {
		if ctx := s.rootCtx(); ctx != nil {
			automation.Resume(ctx, st, runner, id)
		}
	}
	writeJSON(w, http.StatusOK, state.Public())
}
