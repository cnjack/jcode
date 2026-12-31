package usage

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cnjack/jcode/internal/config"
)

const maxRecent = 50

// Price is the exact provider/model registry quote at request time (USD per
// million tokens). Never apply a fuzzy alias or an adjacent model's price.
type Price struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
}

func (p *Price) estimate(e Event) *float64 {
	if p == nil || e.Basis == "unknown" || e.Total <= 0 ||
		e.Prompt < 0 || e.Completion < 0 || e.Cached < 0 || e.CacheWrite < 0 ||
		e.Prompt+e.Completion != e.Total || e.Cached+e.CacheWrite > e.Prompt ||
		(e.Prompt > 0 && p.Input <= 0) || (e.Completion > 0 && p.Output <= 0) ||
		(e.Cached > 0 && p.CacheRead <= 0) || (e.CacheWrite > 0 && p.CacheWrite <= 0) {
		return nil
	}
	plain := e.Prompt - e.Cached - e.CacheWrite
	v := (float64(plain)*p.Input + float64(e.Completion)*p.Output + float64(e.Cached)*p.CacheRead + float64(e.CacheWrite)*p.CacheWrite) / 1e6
	return &v
}

// Summary keeps the complete totals and a bounded drill-down. No prompts,
// tool input, credentials or responses are persisted in the usage log.
type Summary struct {
	Total       int64   `json:"total"`
	Reported    int64   `json:"reported"`
	Estimated   int64   `json:"estimated"`
	Unknown     int     `json:"unknown"`
	Calls       int     `json:"calls"`
	Unpriced    int     `json:"unpriced"`
	USD         float64 `json:"priced_usd"`
	Limit       int64   `json:"limit"`
	Reserved    int64   `json:"reserved"`
	Shortfall   int64   `json:"shortfall,omitempty"`
	Unavailable bool    `json:"unavailable,omitempty"`
	Recent      []Event `json:"recent,omitempty"`
}

// Summarize consumes deduplicated store events without returning a request log.
func Summarize(events []Event) Summary {
	var summary Summary
	for _, ev := range events {
		summary.add(ev)
	}
	summary.Recent = nil
	return summary
}

func (s *Summary) add(e Event) {
	s.Total += int64(e.Total)
	s.Calls += max(1, e.Calls)
	switch e.Basis {
	case "estimated":
		s.Estimated += int64(e.Total)
	case "unknown":
		s.Unknown++
	default:
		s.Reported += int64(e.Total)
	}
	if e.USD != nil {
		s.USD += *e.USD
	} else {
		s.Unpriced += max(1, e.Calls)
	}
	if len(s.Recent) == maxRecent {
		s.Recent = s.Recent[1:]
	}
	s.Recent = append(s.Recent, e)
}

// Ledger is scoped to one live session engine. Only admission and settlement
// take the lock. Model I/O and UI callbacks never run under it.
type Ledger struct {
	mu               sync.Mutex
	store            *Store
	session, project string
	loadOnce         sync.Once
	resume           bool
	summary          Summary
	readErr          error
	limitErr         error
}

func NewLedger(store *Store, session, project string, resume bool) *Ledger {
	return &Ledger{store: store, session: session, project: project, resume: resume}
}

func (l *Ledger) limitPath() (string, error) {
	if l.store == nil || l.store.path == "" || !filepath.IsLocal(l.session) || filepath.Base(l.session) != l.session || l.session == "." {
		return "", errors.New("missing session usage storage")
	}
	return filepath.Join(filepath.Dir(l.store.path), "limits", l.session+".json"), nil
}

func (l *Ledger) load() {
	l.loadOnce.Do(func() {
		path, err := l.limitPath()
		if err != nil {
			l.readErr = err
			return
		}
		raw, err := os.ReadFile(path)
		switch {
		case err == nil:
			var limit int64
			if err = json.Unmarshal(raw, &limit); err != nil || limit <= 0 || limit > 1<<53-1 {
				l.limitErr = errors.New("cannot read session token limit")
			} else {
				l.summary.Limit = limit
			}
		case !errors.Is(err, os.ErrNotExist):
			l.limitErr = err
		}
		if l.resume || l.summary.Limit > 0 || l.limitErr != nil {
			events, loadErr := l.store.load("", l.session)
			if loadErr != nil {
				l.readErr = loadErr
				return
			}
			for _, ev := range events {
				l.summary.add(ev)
			}
		}
	})
}

func (l *Ledger) Snapshot() Summary {
	l.load()
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.summary
	out.Unavailable = l.readErr != nil || l.limitErr != nil
	out.Recent = append([]Event(nil), out.Recent...)
	return out
}

// SetLimit is a user control. Publish the new cap only after its durable
// replacement succeeds. Zero removes this session's optional cap.
func (l *Ledger) SetLimit(limit int64) error {
	if limit < 0 || limit > 1<<53-1 {
		return errors.New("invalid session token limit")
	}
	l.load()
	l.mu.Lock()
	defer l.mu.Unlock()
	path, err := l.limitPath()
	if err != nil {
		return err
	}
	if limit == 0 {
		if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
		if l.readErr != nil {
			return fmt.Errorf("usage unavailable: %w", l.readErr)
		}
		dir := filepath.Dir(path)
		if err = os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		f, createErr := os.CreateTemp(dir, "limit-*")
		if createErr != nil {
			return createErr
		}
		defer func() { _ = os.Remove(f.Name()) }()
		if _, err = fmt.Fprintln(f, limit); err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		if err = os.Rename(f.Name(), path); err != nil {
			return err
		}
	}
	l.limitErr = nil
	l.summary.Limit = limit
	l.summary.Shortfall = 0
	return nil
}

type scopeKey struct{}
type scope struct {
	ledger               *Ledger
	turn, source, worker string
	bindCharge           func() func(int64)
	attempt              *attempt
}

type attempt struct {
	mu     sync.Mutex
	number int
}

func WithLedger(ctx context.Context, l *Ledger, turn string, bindCharge func() func(int64)) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope{ledger: l, turn: turn, source: "agent", bindCharge: bindCharge, attempt: &attempt{}})
}

// Detach copies only the billing scope to a worker with independent lifecycle.
// Approval, credentials, traces and cancellation stay with the originating run.
func Detach(ctx context.Context, source, worker string) context.Context {
	s, ok := ctx.Value(scopeKey{}).(scope)
	if !ok {
		return context.Background()
	}
	return WithSource(context.WithValue(context.Background(), scopeKey{}, s), source, worker)
}

func HasLedger(ctx context.Context) bool {
	s, _ := ctx.Value(scopeKey{}).(scope)
	return s.ledger != nil
}

func WithSource(ctx context.Context, source, worker string) context.Context {
	s, _ := ctx.Value(scopeKey{}).(scope)
	if s.ledger == nil {
		return ctx
	}
	s.source = source
	if worker != "" {
		s.worker = worker
	}
	s.attempt = &attempt{}
	return context.WithValue(ctx, scopeKey{}, s)
}

// MarkRetry is called only when the framework grants an actual retry.
func MarkRetry(ctx context.Context) {
	if s, ok := ctx.Value(scopeKey{}).(scope); ok {
		s.attempt.mu.Lock()
		s.attempt.number++
		s.attempt.mu.Unlock()
	}
}

// A Reservation has exactly one terminal event. Cancellation may release the
// estimate early. A late real report is still counted once.
type Reservation struct {
	scope             scope
	event             Event
	charge            func(int64)
	prompt            int
	released, settled bool // under ledger.mu
	stop              func() bool
}

var ErrLimit = errors.New("session budget exhausted")

const LimitHelp = "The session budget cannot cover the next request. Adjust the session token limit in Context capacity in the Web UI to continue."

func Reserve(ctx context.Context, provider, model string, price *Price, prompt, output int) (*Reservation, error) {
	s, _ := ctx.Value(scopeKey{}).(scope)
	if s.ledger == nil {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var charge func(int64)
	if s.bindCharge != nil {
		charge = s.bindCharge()
	}
	l := s.ledger
	l.load()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.limitErr != nil {
		return nil, fmt.Errorf("session budget unavailable: %w", l.limitErr)
	}
	if l.readErr != nil && l.summary.Limit > 0 {
		return nil, fmt.Errorf("session usage unavailable: %w", l.readErr)
	}
	estimate := int64(max(1, prompt)) + int64(max(1, output))
	if remaining := l.summary.Limit - l.summary.Total - l.summary.Reserved; l.summary.Limit > 0 && estimate > remaining {
		l.summary.Shortfall = estimate - remaining
		return nil, fmt.Errorf("%w (used %d, reserved %d, requested %d, limit %d)", ErrLimit, l.summary.Total, l.summary.Reserved, estimate, l.summary.Limit)
	}
	s.attempt.mu.Lock()
	ordinal := s.attempt.number + 1
	s.attempt.mu.Unlock()
	l.summary.Reserved += estimate
	l.summary.Shortfall = 0
	r := &Reservation{scope: s, charge: charge, prompt: prompt, event: Event{
		Session: l.session, Project: l.project, Provider: provider, Model: model, Source: s.source, Worker: s.worker,
		CallID: rand.Text(), TurnID: s.turn, Attempt: ordinal, Price: price, Reserved: estimate, Calls: 1,
	}}
	r.stop = context.AfterFunc(ctx, func() {
		l.mu.Lock()
		r.release()
		l.mu.Unlock()
	})
	return r, nil
}

func (r *Reservation) release() {
	if !r.released {
		r.scope.ledger.summary.Reserved -= r.event.Reserved
		r.released = true
	}
}

// Finish reconciles a reported delta, a byte estimate for a successful
// unmetered response, or an unknown charge for a failed request.
func (r *Reservation) Finish(delta Event, outputBytes int, status string) {
	if r == nil {
		return
	}
	r.stop()
	l := r.scope.ledger
	l.mu.Lock()
	if r.settled {
		l.mu.Unlock()
		return
	}
	r.settled = true
	r.release()
	e := r.event
	now := time.Now()
	e.TS, e.Date, e.Status = now.Unix(), now.Format(dateLayout), status
	switch {
	case delta.Total > 0 && delta.Prompt >= 0 && delta.Completion >= 0:
		e.Prompt, e.Completion, e.Total = delta.Prompt, delta.Completion, delta.Total
		e.Cached, e.Reasoning, e.CacheWrite, e.CacheSeen = delta.Cached, delta.Reasoning, delta.CacheWrite, delta.CacheSeen
		e.Basis = "reported"
	case status == "ok":
		e.Basis = "estimated"
		e.Prompt, e.Completion = r.prompt, EstimateBytes(outputBytes)
		e.Total = e.Prompt + e.Completion
	default:
		e.Basis = "unknown"
	}
	e.USD = e.Price.estimate(e)
	l.summary.add(e)
	if err := l.store.Record(e); err != nil {
		l.readErr = err
		config.Logger().Printf("[usage] record session usage: %v", err)
	}
	l.mu.Unlock()
	if status == "ok" {
		r.scope.attempt.mu.Lock()
		r.scope.attempt.number = 0
		r.scope.attempt.mu.Unlock()
	}
	if r.charge != nil && e.Total > 0 {
		r.charge(int64(e.Total))
	}
}
