package model

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cnjack/jcode/internal/config"
)

func TestModelRolesMatchBackgroundAndDelegation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	cfg := &config.Config{Model: "p/main", SmallModel: "p/lite", Providers: map[string]*config.ProviderConfig{
		"p":       {APIKey: "MUST_NOT_APPEAR", BaseURL: "https://not-shared.invalid", Models: []string{"lite", "main"}, ReasoningEffort: "low"},
		"blocked": {APIKey: "MUST_NOT_APPEAR", Models: []string{"judge"}}}, DisabledProviders: []string{"blocked"}}
	bg := BackgroundModels(cfg, true)
	bg.Title = "p/lite"
	cfg.Model = "p/new"
	cfg.ApprovalReview = &config.ApprovalReviewConfig{Model: "blocked/judge", Policy: "MUST_NOT_APPEAR"}
	roles := map[string]config.AgentRoleConfig{"explainer": {Model: "small", Instructions: "MUST_NOT_APPEAR"}, "missing": {Model: "https://MUST_NOT_APPEAR.invalid/a?q=hello"}}
	rows := ModelRoles(cfg, nil, 12345, bg, roles)
	b, err := json.Marshal(rows)
	if err != nil || strings.Contains(string(b), "MUST_NOT_APPEAR") || strings.Contains(string(b), "not-shared") {
		t.Fatal("profile contains private configuration")
	}
	byRole := map[string]RoleTarget{}
	for _, r := range rows {
		byRole[r.Role] = r
	}
	for _, k := range []string{"main", "subagent", "summary"} {
		r := byRole[k]
		if r.Model != "new" || r.Source != "main" || r.Context != 12345 || r.Effort != "low" {
			t.Errorf("%s inherited %+v", k, r)
		}
	}
	if byRole["title"].Model != "lite" || byRole["agent/explainer"].Model != "lite" || byRole["memory"].Model != "main" || byRole["memory"].Source != "startup" || byRole["review"].Status != "missing" || byRole["agent/missing"].Status != "missing" {
		t.Fatalf("wrong source %+v", byRole)
	}
	if _, err := NewModelFactory(cfg, nil).GetModel(t.Context(), "blocked/judge"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("disabled provider: %v", err)
	}
	if _, err := NewBoundModelFactory(cfg, nil).GetModel(t.Context(), "p/lite"); err == nil {
		t.Fatal("fixed automation accepted override")
	}
}
func TestModelRolesLegacyDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	cfg := &config.Config{Model: "p/a"}
	roles := ModelRoles(cfg, nil, 123, BackgroundModels(cfg, false), nil)
	if roles[2].Status != "local" || roles[3].Source != "main" || roles[3].Model != "a" || roles[5].Status != "off" || roles[6].Status != "off" {
		t.Fatalf("defaults %+v", roles)
	}
	cfg.SmallModel = "p/b"
	if ref, src := ReviewerRef(cfg, SmallModelAlias); ref != "p/b" || src != "small" {
		t.Fatal("small alias ignored")
	}
}
