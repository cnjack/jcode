package runner

import (
	"testing"

	"github.com/cnjack/jcode/internal/handler"
	"github.com/cnjack/jcode/internal/hooks"
	"github.com/cnjack/jcode/internal/mode"
)

func TestExpandedDelegationNeedsPersonalGrant(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	for _, m := range []mode.SessionMode{mode.Approval, mode.Auto, mode.FullAccess} {
		s := NewApprovalStateWithMode(t.TempDir(), m)
		var requests []handler.ApprovalRequest
		s.SetHandler(stubHandler{requests: &requests})
		for _, op := range [][2]string{{"subagent", `{"agent_type":"explore","model":"small"}`}, {"subagent", `{"agent_type":"general"}`}, {"team_spawn", `{"model":"p/b"}`}} {
			allow, err := s.RequestApproval(hooks.WithPreApproved(t.Context()), op[0], op[1])
			if err != nil || allow != (m == mode.FullAccess) {
				t.Fatalf("%v: %s unexpected approval %v %v", m, op[0], allow, err)
			}
		}
		if (m != mode.FullAccess && len(requests) != 3) || (m == mode.FullAccess && len(requests) != 0) {
			t.Fatalf("%v: prompts %d", m, len(requests))
		}
	}
	if requiresPersonalGrant("subagent", `{"agent_type":"explore"}`) || !requiresPersonalGrant("subagent", `{`) {
		t.Fatal("bad grant classification")
	}
}
