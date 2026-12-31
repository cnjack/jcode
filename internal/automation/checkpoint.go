package automation

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/cnjack/jcode/internal/filelock"
	"github.com/cnjack/jcode/internal/flow"
)

const (
	StatusWaiting   = "waiting"
	StatusUnchanged = "unchanged"
	StatusCancelled = "cancelled"
	StatusExpired   = "expired"

	PhaseWaiting     = "waiting"
	PhaseReady       = "ready"
	PhaseReauthorize = "reauthorize"
	PhaseSending     = "sending"
	PhaseUncertain   = "uncertain"
	PhaseQuery       = "query"
	PhaseRunning     = "running"
)

var (
	errStale  = errors.New("this wait is no longer current; refresh the automation")
	errAccess = errors.New("authorization, workflow or target changed; review the automation before continuing")
	errActive = errors.New("finish or cancel the current run first")
)

// Checkpoint is the receipt for the current (or most recent) run. Only the
// transition into sending owns a POST. Seeing sending on disk never owns it.
type Checkpoint struct {
	RunID           string        `json:"run_id"`
	StepID          string        `json:"step_id"`
	AttemptID       string        `json:"attempt_id"`
	WaitID          string        `json:"wait_id"`
	ApprovalID      string        `json:"approval_id,omitempty"`
	EventID         string        `json:"event_id,omitempty"`
	RequestID       string        `json:"request_id,omitempty"`
	Kind            string        `json:"kind"`
	Wait            flow.WaitSpec `json:"wait"`
	Target          ModelTarget   `json:"target,omitzero"`
	Phase           string        `json:"phase"`
	Confirmed       string        `json:"confirmed"`
	Started         time.Time     `json:"started"`
	Deadline        time.Time     `json:"deadline"`
	Due             time.Time     `json:"due,omitzero"`
	Received        bool          `json:"received,omitempty"`
	Definition      string        `json:"definition,omitempty"`
	Binding         string        `json:"binding,omitempty"`
	ReceiverBinding string        `json:"receiver_binding,omitempty"`
	Revision        string        `json:"revision,omitempty"`
}

// Public strips even the digests of local credentials from API responses.
func (st RunState) Public() RunState {
	if st.Checkpoint != nil {
		c := *st.Checkpoint
		c.Binding, c.Definition, c.ReceiverBinding, c.Revision = "", "", "", ""
		st.Checkpoint = &c
	}
	return st
}

func (st RunState) Active() bool {
	return st.LastStatus == StatusRunning || st.LastStatus == StatusWaiting
}
func (st *RunState) finish(status, reason string) {
	st.LastStatus = status
	st.LastError = reason
	st.LastErrorCode = ""
	st.Checkpoint.Phase = status
}

type Decision struct {
	RunID   string `json:"run_id"`
	WaitID  string `json:"wait_id"`
	Action  string `json:"action"`
	Event   string `json:"event,omitempty"`
	EventID string `json:"event_id,omitempty"`
}

// Access exists only while checking a boundary. Identity is never persisted
// directly. The engine validates the same binding again against its own config.
type Access struct {
	Target   ModelTarget
	Identity string
	Receiver Receiver
}

type accessChecker interface {
	CheckAccess(ctx context.Context, a *Automation) (Access, error)
}
type workflowResolver interface {
	EntryWorkflow(a *Automation) (flow.Workflow, bool)
}

func digest(v any) string {
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func entry(r Runner, a *Automation) (flow.WaitSpec, string, error) {
	w := a.Wait
	if err := w.Validate(); err != nil {
		return w, "", err
	}
	if resolver, ok := r.(workflowResolver); ok {
		if wf, found := resolver.EntryWorkflow(a); found {
			if wf.Meta.Wait.Kind != "" {
				local := w
				local.Receiver = ""
				if local != (flow.WaitSpec{}) && local != wf.Meta.Wait {
					return w, "", errors.New("automation and workflow must use the same wait")
				}
				receiver := w.Receiver
				w = wf.Meta.Wait
				w.Receiver = receiver
				return w, wf.Revision(), w.Validate()
			}
			if w.Kind != "" {
				return w, wf.Revision(), nil
			}
		}
	}
	return w, "", nil
}

func checkAccess(ctx context.Context, r Runner, a *Automation, c *Checkpoint) (Access, string, error) {
	checker, ok := r.(accessChecker)
	if !ok || !projectUsable(a.ProjectPath) {
		return Access{}, "", errAccess
	}
	canonical, err := filepath.EvalSymlinks(a.ProjectPath)
	if err != nil {
		return Access{}, "", errAccess
	}
	w, revision, err := entry(r, a)
	if err != nil || c.Wait != w || c.Revision != revision {
		return Access{}, "", errAccess
	}
	access, err := checker.CheckAccess(ctx, a)
	if err != nil || access.Identity == "" {
		return Access{}, "", errAccess
	}
	if w.Receiver != "" && access.Receiver.validate() != nil {
		return Access{}, "", errAccess
	}
	return access, digest([]any{access.Identity, access.Target, canonical, revision, access.Receiver}), nil
}

// Compute the expensive part outside automation.lock. claim verifies the
// original definition and snapshots the persisted (possibly disarmed) one.
type claimPlan struct {
	slot, next string
	original   Automation
	checkpoint *Checkpoint
	reason     string
}

func planRun(ctx context.Context, r Runner, a *Automation, kind string) claimPlan {
	p := claimPlan{original: *a}
	w, rev, err := entry(r, a)
	if err != nil {
		p.reason = err.Error()
		return p
	}
	if w.Kind == "" {
		return p
	}
	now := nowFunc().UTC()
	c := &Checkpoint{RunID: rand.Text(), StepID: rand.Text(), AttemptID: rand.Text(), WaitID: rand.Text(), Kind: kind, Wait: w, Revision: rev, Started: now, Deadline: now.Add(w.Timeout()), Confirmed: "created", Phase: PhaseWaiting}
	if w.Kind == "timer" {
		c.Due = now.Add(time.Duration(w.Seconds) * time.Second)
	}
	access, binding, err := checkAccess(ctx, r, a, c)
	if err != nil {
		c.Phase = PhaseReauthorize
	} else {
		c.bind(access, binding)
	}
	p.checkpoint = c
	return p
}
func (c *Checkpoint) bind(a Access, binding string) {
	c.Target, c.Binding = a.Target, binding
	if c.Wait.Receiver != "" {
		c.ReceiverBinding = digest(a.Receiver)
	}
}
func (p *claimPlan) claim(a, persisted *Automation, st *RunState) error {
	if st.Checkpoint != nil {
		// Retain a bounded history of public receipts only. Never use it for retries.
		recent := []Checkpoint{*st.Public().Checkpoint}
		if st.History != nil {
			recent = append(recent, (*st.History)...)
		}
		if len(recent) > 10 {
			recent = recent[:10]
		}
		st.History = &recent
	}
	st.Checkpoint = nil
	if p == nil {
		return nil
	}
	if a == nil || *a != p.original {
		return errStale
	}
	if p.slot != "" {
		due, err := time.Parse(time.RFC3339, st.NextRunAt)
		if !a.Enabled || err != nil || SlotKey(due) != p.slot || st.LastFiredSlot == p.slot {
			return errStale
		}
		st.LastFiredSlot, st.NextRunAt = p.slot, p.next
	}
	if p.reason != "" {
		st.LastStatus, st.LastError = StatusError, p.reason
		return nil
	}
	if c := p.checkpoint; c != nil {
		c.Definition = digest(persisted)
		st.LastStatus, st.LastSessionID, st.Checkpoint = StatusWaiting, "", c
		if c.Phase == PhaseReauthorize {
			st.LastError = errAccess.Error()
		}
	}
	return nil
}

type executionKey struct{}
type execution struct {
	target   ModelTarget
	identity string
}

func VerifyExecution(ctx context.Context, a Access) error {
	expected, ok := ctx.Value(executionKey{}).(execution)
	if ok && (expected.target != a.Target || expected.identity != a.Identity) {
		return errAccess
	}
	return nil
}
func HasExecution(ctx context.Context) bool {
	_, ok := ctx.Value(executionKey{}).(execution)
	return ok
}

// Each run owns a per-automation advisory lock only while making a transition
// or executing work. A process exit releases it. No network call, engine, or
// human wait holds the shared store lock.
func lockRun(s *Store, id string) (func(), error) {
	l, ok, err := filelock.Try(filepath.Join(s.dir, "run-"+digest(id)+".lock"))
	if err != nil {
		return nil, fmt.Errorf("lock automation run: %w", err)
	}
	if !ok {
		return nil, errActive
	}
	return func() { _ = l.Release() }, nil
}

func snapshot(s *Store, id string) (*Automation, *Checkpoint, error) {
	if err := s.Refresh(); err != nil {
		return nil, nil, err
	}
	a := s.Get(id)
	st := s.State(id)
	if a == nil || !st.Active() || st.Checkpoint == nil {
		return nil, nil, errStale
	}
	if st.Checkpoint.Definition != digest(a) {
		// A restored or externally edited definition cannot own this run. Close
		// the old receipt without ever dispatching it under the replacement.
		err := s.withLock(false, true, func() error {
			current := s.state[id]
			if current == nil || !current.Active() || current.Checkpoint == nil || current.Checkpoint.RunID != st.Checkpoint.RunID || current.Checkpoint.Definition == digest(s.defs[id]) {
				return errStale
			}
			current.finish(StatusInterrupted, "definition changed outside the scheduler; check the last receipt")
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, errStale
	}
	return a, st.Checkpoint, nil
}

func transition(s *Store, id string, c *Checkpoint, apply func(*RunState)) error {
	return s.withLock(false, true, func() error {
		st := s.state[id]
		if st == nil || !st.Active() || st.Checkpoint == nil || st.Checkpoint.RunID != c.RunID || st.Checkpoint.WaitID != c.WaitID || st.Checkpoint.Phase != c.Phase || digest(s.defs[id]) != c.Definition {
			return errStale
		}
		apply(st)
		*c = *st.Checkpoint
		return nil
	})
}

func revoke(s *Store, id string, c *Checkpoint) error {
	if err := transition(s, id, c, func(st *RunState) {
		st.Checkpoint.Phase, st.Checkpoint.WaitID = PhaseReauthorize, rand.Text()
		st.Checkpoint.ApprovalID, st.Checkpoint.EventID = "", ""
		st.LastError = errAccess.Error()
	}); err != nil {
		return err
	}
	return errAccess
}

func expire(s *Store, id string, c *Checkpoint) error {
	return transition(s, id, c, func(st *RunState) { st.finish(StatusExpired, "") })
}

// Decide records a decision before dispatch. A stale button can never approve
// a replacement run. Reauthorizing refreshes the preview and resets the gate.
func Decide(ctx context.Context, s *Store, r Runner, id string, d Decision) error {
	unlock, err := lockRun(s, id)
	if err != nil {
		return err
	}
	defer unlock()
	a, c, err := snapshot(s, id)
	if err != nil {
		return err
	}
	if c.RunID != d.RunID || c.WaitID != d.WaitID || d.RunID == "" || d.WaitID == "" {
		return errStale
	}
	if c.Phase == PhaseRunning || c.Phase == PhaseSending {
		return errActive
	}
	if d.Action == "cancel" {
		return transition(s, id, c, func(st *RunState) { st.finish(StatusCancelled, "") })
	}
	if d.Action == "query" && c.Phase == PhaseUncertain {
		return transition(s, id, c, func(st *RunState) { st.Checkpoint.Phase = PhaseQuery; st.Checkpoint.WaitID = rand.Text() })
	}
	if c.Phase != PhaseWaiting && c.Phase != PhaseReauthorize {
		return errStale
	}
	if !nowFunc().Before(c.Deadline) {
		if err := expire(s, id, c); err != nil {
			return err
		}
		return errStale
	}
	switch d.Action {
	case "approve":
		if c.Phase != PhaseWaiting || c.Wait.Kind != "approval" {
			return errStale
		}
	case "signal":
		if c.Phase != PhaseWaiting || c.Wait.Kind != "event" || c.Wait.Event != d.Event || d.EventID == "" || len(d.EventID) > 128 {
			return errStale
		}
	case "reauthorize":
		if c.Phase != PhaseReauthorize {
			return errStale
		}
	default:
		return errStale
	}
	access, binding, err := checkAccess(ctx, r, a, c)
	if d.Action == "reauthorize" {
		if err != nil {
			return errAccess
		}
		return transition(s, id, c, func(st *RunState) {
			cp := st.Checkpoint
			cp.bind(access, binding)
			cp.Phase, cp.WaitID = PhaseWaiting, rand.Text()
			st.LastError = ""
		})
	}
	if err != nil || binding != c.Binding {
		return revoke(s, id, c)
	}
	if !nowFunc().Before(c.Deadline) {
		if err := expire(s, id, c); err != nil {
			return err
		}
		return errStale
	}
	return transition(s, id, c, func(st *RunState) {
		cp := st.Checkpoint
		cp.Phase = PhaseReady
		if d.Action == "approve" {
			cp.Confirmed = "approved"
			cp.ApprovalID = d.WaitID
		} else {
			cp.Confirmed = "event"
			cp.EventID = d.EventID
		}
	})
}
