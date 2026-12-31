package runner

import "testing"

// History can contain content from a different provider. Enabling discovery
// does not waive per-call approval in manual mode.
func TestSessionViewToolsRequireConsent(t *testing.T) {
	s := NewApprovalState("/tmp/workdir", false)

	tools := []string{"session_list", "session_search", "session_read"}
	args := []string{`{}`, `{"query":"flaky test"}`, `{"session_id":"3f2a1c9e-6b7d-4e8f-9a0b-1c2d3e4f5a6b","start":98}`}
	for i, name := range tools {
		if got := s.decide(name, args[i]); got != decisionPrompt {
			t.Errorf("%s: got %v want prompt", name, got)
		}
	}
}
