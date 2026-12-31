package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/model"
)

func TestAgentProfileOnlyFollowsInstalledAgents(t *testing.T) {
	p := &AgentProfiles{}
	e := &Engine{profiles: p, mode: "approval"}
	build := func(name string) *adk.ChatModelAgent {
		a := new(adk.ChatModelAgent)
		p.Record(a, AgentProfile{Roles: []model.RoleTarget{{Role: "main", Model: name}}})
		return a
	}
	if _, ok := e.profile(); ok {
		t.Fatal("advertised a model before setup")
	}
	old := build("stale")
	e.applyModelSwitch(build("new"), "q", "new")
	if e.installAgentIfRevision(old, 0) {
		t.Fatal("late build installed")
	}
	got, ok := e.profile()
	if !ok || got.Version != 1 || got.Revision != 1 || got.Roles[0].Model != "new" {
		t.Fatalf("%+v", got)
	}
	e.catalogFailed.Store(true)
	if got, _ := e.profile(); !got.Stale {
		t.Fatal("stale catalog presented as current")
	}
}

func TestToolRestrictionDoesNotLoseConfigOrReviveProjectTools(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := &config.Config{Model: "p/a", Providers: map[string]*config.ProviderConfig{"p": {APIKey: "PRIVATE_KEY", BaseURL: "https://example.invalid", Models: []string{"a", "b"}}}}
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	live, err := config.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{taskID: "one", profiles: &AgentProfiles{}, mode: "approval"}
	s := &Server{Engine: e, cfg: live}
	e.createAgent = func(_, _ string) (*adk.ChatModelAgent, error) {
		a := new(adk.ChatModelAgent)
		p := AgentProfile{Disabled: append([]string{"local-only"}, live.DisabledTools...)}
		if !slices.Contains(live.DisabledTools, "write") {
			p.Tools = []RuntimeTool{{Name: "write"}}
		}
		e.profiles.Record(a, p)
		return a, nil
	}
	ag, _ := e.createAgent("p", "a")
	e.setAgent(ag)
	post := func(name string, disable bool, rev int, want int) {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"task_id": "one", "tool": name, "revision": rev, "disable": disable})
		w := httptest.NewRecorder()
		s.handleToolRestriction(w, httptest.NewRequest(http.MethodPost, "/api/tool-restriction", strings.NewReader(string(data))))
		if w.Code != want {
			t.Fatalf("%s status %d: %s", name, w.Code, w.Body.String())
		}
	}
	post("local-only", false, 1, 409)
	post("unknown", true, 1, 409)
	e.running.Store(true)
	post("write", true, 1, 409)
	e.running.Store(false)
	if _, err := config.MutateConfig(func(c *config.Config) error { c.SmallModel = "p/b"; return nil }); err != nil {
		t.Fatal(err)
	}
	post("write", true, 1, 200)
	post("write", false, 1, 409)
	live.Model = "p/b"
	if err := config.SaveConfig(live); err != nil {
		t.Fatalf("next preference conflicted with local change: %v", err)
	}
	saved, err := config.LoadConfig()
	if err != nil || saved.Model != "p/b" || saved.SmallModel != "p/b" || !slices.Equal(saved.DisabledTools, []string{"write"}) {
		t.Fatal("lost preference")
	}
	w := httptest.NewRecorder()
	s.handleAgentProfile(w, httptest.NewRequest(http.MethodGet, "/api/model-profile?task_id=one", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "PRIVATE_KEY") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unsafe profile")
	}
	post("write", false, 2, 200)
	if len(live.DisabledTools) != 0 {
		t.Fatal("user exclusion still present")
	}
	post("local-only", false, 3, 409)
	if _, _, err := s.controls.change("one", strings.Repeat("a", 64), "", controlAction{Action: "join"}); err != nil {
		t.Fatal(err)
	}
	post("write", true, 3, 409)
	if len(live.DisabledTools) != 0 {
		t.Fatal("observer changed tool policy")
	}
}
