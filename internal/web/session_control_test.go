package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSessionControlHandoffAndFencing(t *testing.T) {
	now := time.Unix(1200, 0)
	book := controlBook{now: func() time.Time { return now }}
	a, b, c := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	apply := func(actor, epoch, action, req string) controlView {
		t.Helper()
		v, _, err := book.change("s", actor, epoch, controlAction{Action: action, RequestID: req})
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		data, _ := json.Marshal(v)
		if strings.Contains(string(data), actor) {
			t.Fatal("exposed a private client id")
		}
		return v
	}
	no := func(actor, epoch, action, req string) {
		t.Helper()
		if _, _, err := book.change("s", actor, epoch, controlAction{Action: action, RequestID: req}); err == nil {
			t.Fatalf("accepted stale action %s", action)
		}
	}
	legacy := book.begin("s", "", "")
	no(a, "", "join", "")
	legacy()
	owner := apply(a, "", "join", "")
	epoch := owner.Epoch
	if owner.State != "controller" || epoch == "" || apply(b, "", "join", "").State != "observer" {
		t.Fatal("incorrect initial admission")
	}
	if book.begin("s", "", "") != nil || book.begin("s", b, epoch) != nil || book.begin("other", a, epoch) != nil {
		t.Fatal("unscoped write admitted")
	}
	no(b, epoch, "recover", "")
	apply(b, epoch, "request", "")
	old := apply(a, "", "status", "").RequestID
	no(c, epoch, "allow", old)
	no(c, epoch, "request", "")
	apply(a, epoch, "deny", old)
	if apply(b, "", "status", "").State != "denied" {
		t.Fatal("missing rejection")
	}
	apply(b, epoch, "request", "")
	p := apply(a, "", "status", "")
	no(a, epoch, "allow", old)
	end := book.begin("s", a, epoch)
	no(a, epoch, "allow", p.RequestID)
	end()
	if apply(a, epoch, "allow", p.RequestID).State != "observer" {
		t.Fatal("old owner retained control")
	}
	next := apply(b, "", "status", "")
	if next.State != "controller" || next.Epoch == epoch || book.begin("s", a, next.Epoch) != nil || book.begin("s", a, epoch) != nil || book.begin("s", b, epoch) != nil {
		t.Fatal("stale client or epoch admitted")
	}
	no(a, epoch, "renew", "")
	apply(c, next.Epoch, "request", "")
	expired := apply(b, "", "status", "").RequestID
	now = now.Add(requestDuration)
	no(b, next.Epoch, "allow", expired)
	now = now.Add(leaseDuration)
	if apply(b, "", "join", "").State != "expired" || book.begin("s", b, next.Epoch) != nil {
		t.Fatal("silent recovery")
	}
	var winners atomic.Int32
	var wg sync.WaitGroup
	for _, actor := range []string{a, b, c} {
		wg.Go(func() {
			if _, _, err := book.change("s", actor, next.Epoch, controlAction{Action: "recover"}); err == nil {
				winners.Add(1)
			}
		})
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("recovery winners %d", winners.Load())
	}
	var restart controlBook
	if restart.begin("s", b, next.Epoch) != nil {
		t.Fatal("old epoch survived restart")
	}
}

func TestSessionControlResumeHint(t *testing.T) {
	now := time.Unix(1200, 0)
	book := controlBook{now: func() time.Time { return now }}
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	change := func(client, epoch, action string, relay bool) controlView {
		t.Helper()
		v, _, err := book.change("s", client, epoch, controlAction{Action: action, Relay: relay})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	first := change(a, "", "join", false)
	end := book.begin("s", a, first.Epoch)
	if end == nil {
		t.Fatal("writer not admitted")
	}
	now = now.Add(13 * time.Hour)
	if change(a, "", "status", false).CanResume {
		t.Fatal("offered recovery during an in-flight write")
	}
	end()
	for _, action := range []string{"status", "join"} {
		v := change(a, "", action, false)
		if v.State != "expired" || !v.CanResume || v.Epoch != first.Epoch || book.begin("s", a, first.Epoch) != nil {
			t.Fatal("reading an idle owner's lease should only offer recovery")
		}
		if change(b, "", action, false).CanResume || change(a, "", action, true).CanResume {
			t.Fatal("offered automatic recovery to a different window or relay")
		}
	}
	resumed := change(a, first.Epoch, "recover", false)
	if resumed.State != "controller" || resumed.CanResume || resumed.Epoch == first.Epoch || book.begin("s", a, first.Epoch) != nil {
		t.Fatal("recovery did not fence the old lease")
	}
	now = now.Add(leaseDuration - time.Second)
	change(b, resumed.Epoch, "request", false)
	now = now.Add(time.Second)
	if change(a, "", "status", false).CanResume {
		t.Fatal("automatic recovery would discard a pending handoff")
	}
	now = now.Add(requestDuration)
	if !change(a, "", "status", false).CanResume {
		t.Fatal("expired handoff kept blocking the original controller")
	}
	change(b, resumed.Epoch, "recover", true)
	book.expireRelay()
	if change(b, "", "status", false).CanResume || change(a, "", "status", false).CanResume {
		t.Fatal("a revoked relay cannot be resumed automatically")
	}
	if _, _, err := book.change("s", a, resumed.Epoch, controlAction{Action: "recover"}); err != errControlChanged {
		t.Fatal("a stale recovery won after a handoff")
	}
}

func TestSessionControlHTTPGuards(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	s, a, _ := newTaskScopedControlServer(t)
	client := strings.Repeat("a", 64)
	control := httptest.NewRequest("POST", "/", strings.NewReader(`{"action":"join"}`))
	control.SetPathValue("id", a.taskID)
	control.Header.Set(clientHeader, client)
	control.Header.Set(sessionHeader, a.taskID)
	out := httptest.NewRecorder()
	s.handleSessionControl(out, control)
	var state controlView
	if json.Unmarshal(out.Body.Bytes(), &state) != nil || state.State != "controller" || state.Directory != a.pwd {
		t.Fatal(out.Body.String())
	}
	for _, tc := range []struct {
		name, body string
		run        http.HandlerFunc
	}{
		{"chat", `{"message":"test","session_id":"task-a"}`, s.handleChat},
		{"stop", `{}`, s.handleStop},
		{"approval", `{"id":"1","approved":true}`, s.handleApproval},
		{"ask", `{"id":"1","answers":[]}`, s.handleAskUser},
		{"mode", `{"mode":"plan"}`, s.handleSwitchMode},
		{"agent", `{"agent":"reviewer"}`, s.handleSwitchAgent},
		{"model", `{"provider":"a","model":"b"}`, s.handleSwitchModel},
		{"exec", `{"command":"true"}`, s.handleExec},
		{"pty", `{}`, s.handleCreatePTY},
		{"activity", `{}`, s.guardedTask(s.handleActivity)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, identity := range []string{"", strings.Repeat("b", 64), client} {
				req := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
				req.SetPathValue("id", a.taskID)
				if identity != "" {
					req.Header.Set(clientHeader, identity)
					req.Header.Set(sessionHeader, a.taskID)
					req.Header.Set(epochHeader, state.Epoch)
				}
				if identity == client {
					req.Header.Set(epochHeader, "old")
				}
				rec := httptest.NewRecorder()
				tc.run(rec, req)
				if rec.Code != 409 || !strings.Contains(rec.Body.String(), "control_changed") {
					t.Errorf("%d %s", rec.Code, rec.Body.String())
				}
			}
		})
	}
	req := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
	req.Header.Set(clientHeader, client)
	req.Header.Set(sessionHeader, a.taskID)
	req.Header.Set(epochHeader, state.Epoch)
	ok := httptest.NewRecorder()
	s.handleStop(ok, req)
	if ok.Code != 200 {
		t.Fatalf("owner: %d %s", ok.Code, ok.Body.String())
	}
}

func TestTerminalOutputIndependentOffsets(t *testing.T) {
	var o terminalOutput
	ctx := context.Background()
	o.append([]byte("abc"), false)
	first, p, _ := o.readAt(ctx, 0)
	if string(first) != "abc" || p != 0 {
		t.Fatal("initial")
	}
	o.append([]byte("123"), false)
	second, _, _ := o.readAt(ctx, 0)
	tail, _, _ := o.readAt(ctx, 3)
	if string(second) != "abc123" || string(tail) != "123" {
		t.Fatalf("offsets %s %s", second, tail)
	}
	o.append(bytes.Repeat([]byte("m"), maxTerminalReplay), true)
	rest, start, done := o.readAt(ctx, 3)
	if start != 6 || !done || len(rest) != maxTerminalReplay {
		t.Fatalf("lost offset %d %d", start, len(rest))
	}
}

func TestSessionEventResumeAndGap(t *testing.T) {
	b := NewWSBroker()
	send := func(id string) { b.Broadcast(WSEvent{Type: "agent_text", TaskID: id, Data: "body"}) }
	send("s")
	send("else")
	send("s")
	q := url.Values{"resume": {"s"}, "stream": {b.history("s").stream}, "after": {"1"}}
	read := func() WSEvent {
		_, client, unsub := b.register(nil, q)
		defer unsub()
		var ev WSEvent
		if len(client.sendCh) != 1 || json.Unmarshal(<-client.sendCh, &ev) != nil {
			t.Fatal("unexpected replay count")
		}
		return ev
	}
	if v := read(); v.Seq != 2 || v.TaskID != "s" || v.Type != "agent_text" {
		t.Fatal(v)
	}
	for range 170 {
		send("s")
	}
	if v := read(); v.Seq != 172 || v.Type != "replay_gap" {
		t.Fatal(v)
	}
	b.forget("s")
	if v := read(); v.Type != "replay_gap" || v.Stream != "" {
		t.Fatal(v)
	}
}

func TestSessionControlEffortRejectsRemovedTask(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	s, _, _ := newTaskScopedControlServer(t)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"provider":"a","model":"b","effort":"high"}`))
	req.Header.Set(sessionHeader, "removed")
	w := httptest.NewRecorder()
	s.handleSetModelEffort(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
}
