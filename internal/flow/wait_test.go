package flow

import "testing"

func TestFlowGuardBoundToOneRevision(t *testing.T) {
	src := "export const meta = { name:'guard', wait:{kind:'approval'} }; return 42;"
	m, err := ParseMeta(src)
	if err != nil || m.Wait.Kind != "approval" {
		t.Fatal("missing wait", err)
	}
	e := New(nil, NopSink{})
	wf := Workflow{Meta: m, Source: src, Scope: ScopeUser}
	if _, err = e.Run(t.Context(), wf, RunOptions{}); err == nil {
		t.Fatal("missing approval")
	}
	ctx := WithGrant(t.Context(), NewGrant(wf.Revision()))
	changed := wf
	changed.Source += " "
	if _, err = e.Run(ctx, changed, RunOptions{}); err == nil {
		t.Fatal("accepted modified source")
	}
	if _, err = e.Run(ctx, wf, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Run(ctx, wf, RunOptions{}); err == nil {
		t.Fatal("replayed grant")
	}
	for _, src := range []string{"{kind:'unknown'}", "{kind:'approval',receiver:'private'}", "{kind:'timer',seconds:0}"} {
		if _, err := ParseMeta("export const meta = { name:'bad',wait:" + src + " };"); err == nil {
			t.Fatal(src)
		}
	}
}
