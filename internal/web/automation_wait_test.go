package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cnjack/jcode/internal/automation"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/flow"
)

func TestAutomationWaitApprovalScope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("TEST_WAIT_RECEIVER", "keep-private")
	s := newAutomationTestServer(t)
	s.requireAuth = true
	s.authToken = "web-token"
	cfg := &config.Config{Model: "demo/one", Providers: map[string]*config.ProviderConfig{"demo": {APIKey: "provider-secret", BaseURL: "https://example.org/v1", Models: []string{"one"}}}, AutomationReceivers: map[string]config.AutomationReceiver{"example": {URL: "https://private.example.org/jobs", TokenEnv: "TEST_WAIT_RECEIVER"}}}
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	a, err := s.automations.Create(automation.Automation{Name: "review", Prompt: "inspect", ProjectPath: t.TempDir(), Provider: "demo", Model: "one", Trigger: automation.Trigger{Type: automation.TriggerManual}, Wait: flow.WaitSpec{Kind: "approval", Receiver: "example"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := automation.ExecuteRun(t.Context(), s.automations, s.AutomationRunner(), a, automation.KindManual); err != nil {
		t.Fatal(err)
	}
	c := s.automations.State(a.ID).Checkpoint
	if c.Phase != automation.PhaseWaiting {
		t.Fatal(c.Phase)
	}
	b, err := json.Marshal(toItem(s.automations, a))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{c.Binding, c.ReceiverBinding, "private.example", "provider-secret", "keep-private"} {
		if strings.Contains(string(b), private) {
			t.Fatal("private data in wait payload")
		}
	}
	handler := corsMiddleware(s.authMiddleware(http.HandlerFunc(s.handleAutomationWait)))
	call := func(token, origin string, d automation.Decision, want int) {
		t.Helper()
		body, _ := json.Marshal(d)
		req := httptest.NewRequest(http.MethodPost, "/api/automations/"+a.ID+"/wait", bytes.NewReader(body))
		req.SetPathValue("id", a.ID)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("got %d, expected %d: %s", w.Code, want, w.Body.String())
		}
	}
	decision := automation.Decision{RunID: c.RunID, WaitID: c.WaitID, Action: "approve"}
	call("", "", decision, 401)
	call(s.authToken, "https://other.example", decision, 403)
	t.Setenv("TEST_WAIT_RECEIVER", "rotated")
	call(s.authToken, "", decision, 409)
	updated := s.automations.State(a.ID).Checkpoint
	if updated.Phase != automation.PhaseReauthorize || c.WaitID == updated.WaitID {
		t.Fatal("revocation not applied")
	}
	decision.Action = "reauthorize"
	decision.WaitID = updated.WaitID
	call(s.authToken, "", decision, 200)
	call(s.authToken, "", decision, 409)
	updated = s.automations.State(a.ID).Checkpoint
	if updated.Phase != automation.PhaseWaiting {
		t.Fatal("reauthorization submitted the job")
	}
	cfg.Providers["demo"].APIKey = "replacement"
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	decision.Action = "approve"
	decision.WaitID = updated.WaitID
	call(s.authToken, "", decision, 409)
}

func TestAutomationWaitWorkflowEdit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	setupAutomationModels(t)
	s := newAutomationTestServer(t)
	dir := t.TempDir()
	path := filepath.Join(dir, ".jcode", "workflows", "guard.js")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("export const meta={name:'guard',wait:{kind:'approval'}};"+body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("return 1")
	a, err := s.automations.Create(automation.Automation{Name: "guard", Prompt: "/guard args", Provider: "pinned", Model: "target", ProjectPath: dir, Trigger: automation.Trigger{Type: automation.TriggerManual}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := automation.ExecuteRun(t.Context(), s.automations, s.AutomationRunner(), a, automation.KindManual); err != nil {
		t.Fatal(err)
	}
	c := s.automations.State(a.ID).Checkpoint
	if c == nil || c.Phase != automation.PhaseWaiting || c.Revision == "" {
		t.Fatal("flow did not park")
	}
	write("return 2")
	if err := automation.Decide(t.Context(), s.automations, s.AutomationRunner(), a.ID, automation.Decision{RunID: c.RunID, WaitID: c.WaitID, Action: "approve"}); err == nil {
		t.Fatal("approved modified JS")
	}
	ctx := flow.WithGrant(t.Context(), flow.NewGrant(c.Revision))
	if verifyWorkflowResult(ctx, nil) == nil {
		t.Fatal("unexecuted workflow reported success")
	}
}
