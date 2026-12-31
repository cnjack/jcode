package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/flow"
)

type gateRunner struct {
	fakeRunner
	identity string
	receiver Receiver
}

func (r *gateRunner) CheckAccess(_ context.Context, _ *Automation) (Access, error) {
	if r.identity == "" {
		return Access{}, errors.New("revoked")
	}
	return Access{Identity: r.identity, Target: ModelTarget{Provider: "local", Model: "test"}, Receiver: r.receiver}, nil
}
func gate(t *testing.T, spec flow.WaitSpec) (*Store, *Automation, *gateRunner, Decision) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	s, err := NewStoreDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Create(Automation{Name: "night", Prompt: "inspect", Enabled: true, Trigger: Trigger{Type: TriggerManual}, ProjectPath: t.TempDir(), Wait: spec})
	if err != nil {
		t.Fatal(err)
	}
	r := &gateRunner{identity: "original", fakeRunner: fakeRunner{sid: "session"}}
	if spec.Receiver != "" {
		r.receiver = Receiver{URL: "http://127.0.0.1:1", Token: "secret"}
	}
	if _, err = ExecuteRun(t.Context(), s, r, a, KindManual); err != nil {
		t.Fatal(err)
	}
	st := s.State(a.ID)
	c := st.Checkpoint
	if st.LastStatus != StatusWaiting || c == nil || c.RunID == "" || c.WaitID == "" || c.StepID == "" || c.AttemptID == "" || r.count() != 0 {
		t.Fatalf("not parked: %+v", st)
	}
	return s, a, r, Decision{RunID: c.RunID, WaitID: c.WaitID, Action: "approve"}
}

func reopenGate(t *testing.T, s *Store) *Store {
	t.Helper()
	other, err := NewStoreDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	return other
}
func TestGateCompetingWakeAndRun(t *testing.T) {
	s, a, r, d := gate(t, flow.WaitSpec{Kind: "approval"})
	if _, err := ExecuteRun(t.Context(), s, r, a, KindManual); err == nil {
		t.Fatal("overwrote active wait")
	}
	if err := s.Delete(a.ID); err == nil {
		t.Fatal("lost wait on delete")
	}
	other := reopenGate(t, s)
	var n atomic.Int32
	var wg sync.WaitGroup
	stores := []*Store{s, other}
	for _, db := range stores {
		wg.Go(func() {
			if Decide(t.Context(), db, r, a.ID, d) == nil {
				n.Add(1)
			}
		})
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("accepted %d", n.Load())
	}
	for _, db := range stores {
		wg.Go(func() { _ = Advance(t.Context(), db, r, a.ID) })
	}
	wg.Wait()
	st := reopenGate(t, s).State(a.ID)
	if st.LastStatus != StatusSuccess || st.LastSessionID != "session" || r.count() != 1 || st.Checkpoint.Confirmed != "completed" {
		t.Fatalf("state=%+v calls=%d", st, r.count())
	}
	if Decide(t.Context(), s, r, a.ID, d) == nil {
		t.Fatal("accepted duplicate")
	}
}
func TestGateCancelledExpiredRevoked(t *testing.T) {
	for _, reason := range []string{"cancel", "expired", "changed", "revoked", "edit", "late"} {
		t.Run(reason, func(t *testing.T) {
			s, a, r, d := gate(t, flow.WaitSpec{Kind: "approval"})
			switch reason {
			case "expired":
				if err := s.UpdateState(a.ID, func(st *RunState) { st.Checkpoint.Deadline = time.Now().Add(-time.Minute) }); err != nil {
					t.Fatal(err)
				}
			case "revoked":
				r.identity = ""
			case "changed":
				r.identity = "replacement"
			case "edit":
				if _, err := s.Update(a.ID, func(a *Automation) { a.Prompt = "different" }); err != nil {
					t.Fatal(err)
				}
			case "late":
				if err := Decide(t.Context(), s, r, a.ID, d); err != nil {
					t.Fatal(err)
				}
				r.identity = "changed after approval"
			case "cancel":
				cancel := d
				cancel.Action = "cancel"
				if err := Decide(t.Context(), s, r, a.ID, cancel); err != nil {
					t.Fatal(err)
				}
			}
			if Decide(t.Context(), s, r, a.ID, d) == nil {
				t.Fatal("stale approval accepted")
			}
			s = reopenGate(t, s)
			_ = Advance(t.Context(), s, r, a.ID)
			if r.count() != 0 {
				t.Fatal("replayed")
			}
			if reason == "changed" || reason == "late" || reason == "revoked" {
				st := s.State(a.ID)
				c := st.Checkpoint
				if c.Phase != PhaseReauthorize || c.WaitID == d.WaitID {
					t.Fatalf("old wait remained live: %+v", c)
				}
				r.identity = "restored"
				rearm := Decision{Action: "reauthorize", RunID: c.RunID, WaitID: c.WaitID}
				if err := Decide(t.Context(), s, r, a.ID, rearm); err != nil {
					t.Fatal(err)
				}
				if Decide(t.Context(), s, r, a.ID, d) == nil || r.count() != 0 || s.State(a.ID).Checkpoint.Phase != PhaseWaiting {
					t.Fatal("rearm granted approval")
				}
			}
		})
	}
}
func TestGateEventTimerAndOnce(t *testing.T) {
	s, a, r, d := gate(t, flow.WaitSpec{Kind: "event", Event: "green"})
	for _, bad := range []Decision{d, {Action: "signal", RunID: d.RunID, WaitID: d.WaitID, Event: "wrong", EventID: "1"}, {Action: "signal", RunID: d.RunID, WaitID: "older", Event: "green", EventID: "1"}} {
		if Decide(t.Context(), s, r, a.ID, bad) == nil {
			t.Fatal("wrong event")
		}
	}
	d.Action = "signal"
	d.Event = "green"
	d.EventID = "1"
	if err := Decide(t.Context(), reopenGate(t, s), r, a.ID, d); err != nil {
		t.Fatal(err)
	}
	if Decide(t.Context(), s, r, a.ID, d) == nil {
		t.Fatal("duplicate event")
	}
	if err := Advance(t.Context(), s, r, a.ID); err != nil || r.count() != 1 {
		t.Fatal("event did not resume", err)
	}
	at := time.Now().Add(time.Hour)
	b, err := s.Create(Automation{Name: "once", Prompt: "p", Trigger: Trigger{Type: TriggerOnce, At: at.Format(time.RFC3339)}, Enabled: true, ProjectPath: t.TempDir(), Wait: flow.WaitSpec{Kind: "timer", Seconds: 60}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteRun(t.Context(), s, r, b, KindScheduled); err != nil {
		t.Fatal(err)
	}
	if s.Get(b.ID).Enabled {
		t.Fatal("once still armed")
	}
	_ = Advance(t.Context(), s, r, b.ID)
	if r.count() != 1 {
		t.Fatal("timer fired early")
	}
	if err := s.UpdateState(b.ID, func(st *RunState) { st.Checkpoint.Due = time.Now().Add(-time.Minute) }); err != nil {
		t.Fatal(err)
	}
	s = reopenGate(t, s)
	NewScheduler(s, r).tick(t.Context())
	waitFor(t, func() bool { return s.State(b.ID).LastStatus == StatusSuccess })
	if r.count() != 2 {
		t.Fatal("timer did not resume exactly once")
	}
}
func TestGateUnknownReceiptOnlyQueriesOriginal(t *testing.T) {
	var posts, gets atomic.Int32
	var id atomic.Value
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("auth")
		}
		if r.Method == http.MethodPost {
			posts.Add(1)
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["request_id"] == "" || body["prompt"] != "" {
				t.Error("bad body")
			}
			id.Store(body["request_id"])
			panic(http.ErrAbortHandler)
		}
		gets.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/jobs/"+id.Load().(string) {
			t.Error("wrong query")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "request_id": id.Load()})
	}))
	defer h.Close()
	s, a, r, d := gate(t, flow.WaitSpec{Kind: "approval", Receiver: "local"})
	r.receiver.URL = h.URL + "/jobs"
	if Decide(t.Context(), s, r, a.ID, d) == nil {
		t.Fatal("endpoint changed silently")
	}
	d.Action = "reauthorize"
	d.WaitID = s.State(a.ID).Checkpoint.WaitID
	if err := Decide(t.Context(), s, r, a.ID, d); err != nil {
		t.Fatal(err)
	}
	d.Action = "approve"
	d.WaitID = s.State(a.ID).Checkpoint.WaitID
	if err := Decide(t.Context(), s, r, a.ID, d); err != nil {
		t.Fatal(err)
	}
	_ = Advance(t.Context(), s, r, a.ID)
	s = reopenGate(t, s)
	_ = Advance(t.Context(), s, r, a.ID)
	c := s.State(a.ID).Checkpoint
	if c.Phase != PhaseUncertain || posts.Load() != 1 || gets.Load() != 0 || r.count() != 0 {
		t.Fatalf("unexpected retry: %+v", c)
	}
	if _, err := s.Update(a.ID, func(a *Automation) { a.Name = "changed" }); err == nil {
		t.Fatal("lost receipt")
	}
	b, _ := os.ReadFile(s.statePath)
	for _, secret := range []string{"secret", h.URL, "original"} {
		if strings.Contains(string(b), secret) {
			t.Fatal("sensitive state")
		}
	}
	d.Action = "query"
	d.WaitID = c.WaitID
	if err := Decide(t.Context(), s, r, a.ID, d); err != nil {
		t.Fatal(err)
	}
	if err := Advance(t.Context(), s, r, a.ID); err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 || gets.Load() != 1 || r.count() != 1 || s.State(a.ID).LastStatus != StatusSuccess {
		t.Fatal(fmt.Sprint("bad totals ", posts.Load(), gets.Load(), r.count()))
	}
}

func TestGateResumeAfterTransientLock(t *testing.T) {
	s, a, r, d := gate(t, flow.WaitSpec{Kind: "approval"})
	if err := Decide(t.Context(), s, r, a.ID, d); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockRun(s, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	Resume(t.Context(), s, r, a.ID)
	time.Sleep(60 * time.Millisecond)
	unlock()
	waitFor(t, func() bool { return s.State(a.ID).LastStatus == StatusSuccess })
	if r.count() != 1 {
		t.Fatal("unexpected dispatches")
	}
}
