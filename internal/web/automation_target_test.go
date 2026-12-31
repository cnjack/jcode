package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"

	"github.com/cnjack/jcode/internal/automation"
	"github.com/cnjack/jcode/internal/config"
)

func TestAutomationModelSelection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	inherited := config.ModelRef{Provider: "main", Model: "current"}
	cfg := &config.Config{Providers: map[string]*config.ProviderConfig{
		"main": {Models: []string{"current"}},
		"pin":  {Models: []string{"lab/version"}},
	}}
	for _, tc := range []struct {
		name, provider, model, backup, small, source, want string
	}{
		{"follow", "", "", "", "", "inherit", "main/current"},
		{"pinned", "pin", "lab/version", "main/current", "", "pinned", "pin/lab/version"},
		{"missing", "removed", "lab/version", "", "", "", ""},
		{"partial", "", "lab/version", "main/current", "", "", ""},
		{"no fuzzy match", "pin", "lab", "", "", "", ""},
		{"chosen backup", "pin", "removed", "main/current", "", "fallback", "main/current"},
		{"invalid backup", "pin", "removed", "other/current", "", "", ""},
		{"alias", "", "small", "", "pin/lab/version", "small", "pin/lab/version"},
		{"legacy alias", "", "small", "", "missing/version", "small_inherit", "main/current"},
		{"unset alias", "", "small", "", "", "small_inherit", "main/current"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg.SmallModel = tc.small
			got, err := resolveAutomationTarget(&automation.Automation{
				Provider: tc.provider, Model: tc.model, FallbackModel: tc.backup,
				Mode: "plan", Trigger: automation.Trigger{Type: automation.TriggerOnce},
			}, cfg, inherited)
			if (err != nil) != (tc.want == "") || err == nil && (got.Source != tc.source || got.Provider+"/"+got.Model != tc.want || got.Mode != "full_access") {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestAutomationPreviewAndFailedBuildArePrivate(t *testing.T) {
	s := stubFactoryServer(t)
	setupAutomationModels(t)
	store, err := automation.NewStoreDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.automations = store
	builds := 0
	s.rebuildForAutomation = func(cfg *config.Config, p, m string) (*adk.ChatModelAgent, error) {
		builds++
		if p != "pinned" || m != "target" || cfg.Providers[p] == nil {
			t.Fatalf("built %s/%s", p, m)
		}
		return nil, errors.New("401 DO-NOT-PERSIST")
	}
	a := &automation.Automation{ID: "sample", Provider: "pinned", Model: "target", FallbackModel: "foreground/working"}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	resp := httptest.NewRecorder()
	s.handlePreviewAutomation(resp, httptest.NewRequest(http.MethodPost, "/api/automations/preview", strings.NewReader(string(raw))))
	if resp.Code != 200 || !strings.Contains(resp.Body.String(), `"source":"pinned"`) || builds != 0 || len(s.tasks) != 0 || len(store.List()) != 0 {
		t.Fatalf("preview side effects or unexpected response %s", resp.Body.String())
	}
	_, _, err = s.prepareAutomation(t.Context(), a, s.Engine)
	if err == nil || strings.Contains(err.Error(), "DO-NOT-PERSIST") || builds != 1 || store.State(a.ID).LastTarget != nil {
		t.Fatalf("failed build leaked or rerouted: %v, calls=%d", err, builds)
	}
	if got := automationTerminalError(errors.New("provider response DO-NOT-PERSIST")); got == nil || strings.Contains(got.Error(), "DO-NOT-PERSIST") {
		t.Fatal("raw error leaked into notification")
	}
}
