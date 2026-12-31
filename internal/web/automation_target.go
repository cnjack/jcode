package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/cloudwego/eino/adk"

	"github.com/cnjack/jcode/internal/automation"
	"github.com/cnjack/jcode/internal/cloud"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/flow"
	"github.com/cnjack/jcode/internal/model"
)

// The same selection is used by preview and dispatch. Only the latter builds
// an agent. Never put a config, secret or provider error into a target/receipt.
type automationBuilder func(cfg *config.Config, provider, model string) (*adk.ChatModelAgent, error)

func automationModelAvailable(cfg *config.Config, provider, id string) bool {
	if provider == "" || id == "" {
		return false
	}
	if _, ok := cloud.ParseCloudProviderRef(provider); ok {
		// Cloud authorization and exact catalog membership are resolved by
		// the builder. A local preview does not fetch credentials or infer.
		return true
	}
	return model.ConfiguredChatModel(cfg, provider, id)
}

func resolveAutomationTarget(a *automation.Automation, cfg *config.Config, inherited config.ModelRef) (automation.ModelTarget, error) {
	t := automation.ModelTarget{Provider: a.Provider, Model: a.Model, Source: "pinned", Mode: automationRunMode(a)}
	inherit := func(source string) {
		t.Source, t.Provider, t.Model = source, inherited.Provider, inherited.Model
	}
	switch {
	case a.Provider == "" && a.Model == "":
		inherit("inherit")
	case a.Provider == "" && a.Model == model.SmallModelAlias:
		p, id, err := model.ParseProviderModel(cfg.SmallModel)
		if err != nil || !automationModelAvailable(cfg, p, id) {
			inherit("small_inherit")
		} else {
			t.Source, t.Provider, t.Model = "small", p, id
		}
	case strings.TrimSpace(a.Provider) == "" || strings.TrimSpace(a.Model) == "":
		return t, errors.New("automation needs both a provider and a model; edit the selection")
	case !automationModelAvailable(cfg, t.Provider, t.Model):
		// A substitute must be named explicitly in the definition. Never
		// retry a build, authentication failure or submitted request elsewhere.
		p, id, err := model.ParseProviderModel(a.FallbackModel)
		if err != nil || !automationModelAvailable(cfg, p, id) {
			return t, &automation.ModelError{Code: "model_unavailable", Message: "Selected model unavailable. Restore the provider or edit the automation."}
		}
		t.Source, t.Provider, t.Model = "fallback", p, id
	}
	if t.Provider == "" || t.Model == "" {
		return t, errors.New("no model selected; choose a model for this automation")
	}
	if _, cloudTarget := cloud.ParseCloudProviderRef(t.Provider); cloudTarget {
		t.Cloud = true
	} else if cfg.GetProviders()[t.Provider] == nil {
		return t, errors.New("inherited provider is unavailable; choose a model for this automation")
	}
	return t, nil
}

func (s *Server) automationSelection(a *automation.Automation, owner *Engine) (automation.ModelTarget, *config.Config, error) {
	cfg, err := config.LoadConfig()
	if err != nil {
		return automation.ModelTarget{}, nil, errors.New("could not load model settings; check providers before running the automation")
	}
	var ref config.ModelRef
	if a.ContextPolicy == automation.ContextConversation {
		if strings.TrimSpace(a.OwnerSessionID) == "" {
			return automation.ModelTarget{}, nil, errors.New("choose an owner conversation")
		}
		if owner == nil {
			owner = s.resolveEngine(a.OwnerSessionID)
		}
		if owner != nil && engineProject(owner) != a.ProjectPath {
			return automation.ModelTarget{}, nil, errors.New("choose a conversation in this project")
		}
		if owner == nil {
			meta, err := findAutomationConversationOwner(a.OwnerSessionID)
			if err != nil || meta.Project != a.ProjectPath {
				return automation.ModelTarget{}, nil, errors.New("select an available conversation in this project")
			}
			ref.Provider, ref.Model = meta.Provider, meta.Model
		}
	} else {
		owner = s.activeEngine()
	}
	if owner != nil {
		ref.Provider, ref.Model, _ = owner.modelSnapshot()
	}
	if ref.Provider == "" && ref.Model == "" && a.ContextPolicy != automation.ContextConversation {
		ref.Provider, ref.Model = cfg.GetProviderModel()
	}
	t, err := resolveAutomationTarget(a, cfg, ref)
	return t, cfg, err
}

func (s *Server) prepareAutomation(ctx context.Context, a *automation.Automation, eng *Engine) (*adk.ChatModelAgent, automation.ModelTarget, error) {
	t, cfg, err := s.automationSelection(a, eng)
	if err != nil {
		return nil, t, err
	}
	if automation.HasExecution(ctx) {
		access, err := s.automationAccess(ctx, a, t, cfg)
		if err != nil || automation.VerifyExecution(ctx, access) != nil {
			return nil, t, errWaitAccess
		}
		if grant := flow.TurnGrant(ctx); grant != nil {
			name, _, _ := strings.Cut(a.Prompt, " ")
			loader := s.flowLoaderFor(eng)
			if loader == nil {
				return nil, t, errWaitAccess
			}
			wf, ok := loader.GetBySlash(name)
			if !ok || !grant.Matches(wf) {
				return nil, t, errors.New("workflow version changed; reopen the conversation before running")
			}
		}
	}
	if eng.rebuildForAutomation == nil {
		return nil, t, errors.New("automation model builder is unavailable")
	}
	eng.rebuildMu.Lock()
	ag, err := eng.rebuildForAutomation(cfg, t.Provider, t.Model)
	eng.rebuildMu.Unlock()
	if err != nil || ag == nil {
		return nil, t, &automation.ModelError{Code: "model_setup", Message: "Check the selected provider, sign-in and model settings."}
	}
	if s.automations != nil {
		if err := s.automations.UpdateState(a.ID, func(st *automation.RunState) { st.LastTarget = &t }); err != nil {
			return nil, t, fmt.Errorf("record automation model: %w", err)
		}
	}
	return ag, t, nil
}

// Check configuration only. Do not start an engine, create a session, send a
// prompt, change the schedule or attempt a provider request.
func (s *Server) handlePreviewAutomation(w http.ResponseWriter, r *http.Request) {
	var a automation.Automation
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	t, _, err := s.automationSelection(&a, nil)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, t)
}
