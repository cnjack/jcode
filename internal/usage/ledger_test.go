package usage

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testLedger(t *testing.T) (*Ledger, *Store) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	store := NewStore(filepath.Join(t.TempDir(), "events.jsonl"))
	return NewLedger(store, "session-one", "fixture", false), store
}

func TestLedgerConcurrentAdmissionAndLateReport(t *testing.T) {
	l, store := testLedger(t)
	if err := l.SetLimit(1000); err != nil {
		t.Fatal(err)
	}
	var charged atomic.Int64
	ctx, cancel := context.WithCancel(WithLedger(t.Context(), l, "turn", func() func(int64) { return func(n int64) { charged.Add(n) } }))
	defer cancel()
	start := make(chan struct{})
	tickets := make(chan *Reservation, 16)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			<-start
			r, err := Reserve(WithSource(ctx, "subagent", "worker"), "provider", "model", nil, 600, 400)
			if err == nil {
				tickets <- r
			} else if !errors.Is(err, ErrLimit) {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	if len(tickets) != 1 || l.Snapshot().Reserved != 1000 {
		t.Fatalf("admitted %d, %+v", len(tickets), l.Snapshot())
	}
	cancel()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && l.Snapshot().Reserved != 0; {
		time.Sleep(time.Millisecond)
	}
	if l.Snapshot().Reserved != 0 {
		t.Fatal("cancel failed to release")
	}
	r := <-tickets
	for range 16 {
		wg.Go(func() { r.Finish(Event{Prompt: 1000, Completion: 100, Total: 1100}, 0, "cancelled") })
	}
	wg.Wait()
	if charged.Load() != 1100 || l.Snapshot().Total != 1100 {
		t.Fatal("late settlement dropped or repeated")
	}
	next := NewLedger(store, "session-one", "fixture", true)
	if snap := next.Snapshot(); snap.Calls != 1 || snap.Total != 1100 || snap.Limit != 1000 || snap.Recent[0].Worker != "worker" {
		t.Fatalf("restart: %+v", snap)
	}
	if _, err := Reserve(WithLedger(t.Context(), next, "another", nil), "p", "m", nil, 1, 1); !errors.Is(err, ErrLimit) {
		t.Fatal("overrun allowed more work")
	}
	if err := next.SetLimit(0); err != nil {
		t.Fatal(err)
	}
	if snap := NewLedger(store, "session-one", "fixture", true).Snapshot(); snap.Total != 1100 || snap.Limit != 0 {
		t.Fatalf("clear: %+v", snap)
	}
}

func TestLedgerSourceRetryQuotesAndLegacy(t *testing.T) {
	l, store := testLedger(t)
	ctx := WithLedger(t.Context(), l, "one", nil)
	price := &Price{Input: 10, Output: 20, CacheRead: 2, CacheWrite: 15}
	for _, source := range []string{"agent", "subagent", "flow", "summary", "review", "title", "team"} {
		scoped := WithSource(ctx, source, "")
		if source == "team" {
			scoped = Detach(ctx, source, "a")
		}
		first, err := Reserve(scoped, "p", "m", price, 100, 10)
		if err != nil {
			t.Fatal(err)
		}
		first.Finish(Event{}, 0, "failed")
		MarkRetry(scoped)
		retry, err := Reserve(scoped, "p", "m", price, 100, 10)
		if err != nil {
			t.Fatal(err)
		}
		retry.Finish(Event{Prompt: 100, Completion: 10, Cached: 40, CacheWrite: 20, Total: 110}, 4, "ok")
	}
	s := l.Snapshot()
	if s.Calls != 14 || s.Unpriced != 7 || s.Unknown != 7 || s.Reported != 770 || math.Abs(s.USD-7*0.00098) > 1e-10 || s.Recent[13].Attempt != 2 {
		t.Fatalf("accounting %+v", s)
	}
	if err := store.Record(s.Recent[13]); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(Event{Total: 55, Session: "session-one"}); err != nil {
		t.Fatal(err)
	}
	events, err := store.Load("")
	if err != nil {
		t.Fatal(err)
	}
	if a := Aggregate(events, Today()); a.Totals.Total != 825 || a.Totals.Turns != 2 || a.Totals.Calls != 14 {
		t.Fatalf("rollup %+v", a.Totals)
	}
	unquoted := Price{Input: 1, Output: 1}
	if unquoted.estimate(Event{Prompt: 3, Total: 3, Cached: 1}) != nil {
		t.Fatal("invented cache price")
	}
}

func TestLedgerUnknownEstimateAndCorruptLimit(t *testing.T) {
	l, store := testLedger(t)
	ctx := WithLedger(t.Context(), l, "turn", nil)
	for range 52 {
		r, err := Reserve(ctx, "p", "m", nil, 100, 10)
		if err != nil {
			t.Fatal(err)
		}
		r.Finish(Event{}, 16, "ok")
	}
	if s := l.Snapshot(); len(s.Recent) != 50 || s.Estimated != 52*104 || s.Total != 52*104 || s.Reported != 0 || s.Unpriced != 52 {
		t.Fatalf("snapshot %+v", s)
	}
	if err := l.SetLimit(10000); err != nil {
		t.Fatal(err)
	}
	path, err := l.limitPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	restore := NewLedger(store, "session-one", "fixture", true)
	if _, err = Reserve(WithLedger(ctx, restore, "next", nil), "p", "m", nil, 2, 1); err == nil {
		t.Fatal("unreadable cap bypassed")
	}
	if err = restore.SetLimit(5000); err != nil {
		t.Fatal(err)
	}
	if s := restore.Snapshot(); s.Unavailable || s.Total != 52*104 || s.Limit != 5000 {
		t.Fatalf("failed to repair persisted limit %+v", s)
	}
}
