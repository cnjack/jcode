package automation

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/flow"
)

// NeedsAdvance is a scheduling hint only. Advance re-reads under the per-run
// lock, including after a different scheduler or UI process handled a wake.
func (c Checkpoint) NeedsAdvance(now time.Time) bool {
	switch c.Phase {
	case PhaseReady, PhaseSending, PhaseQuery, PhaseRunning:
		return true
	case PhaseWaiting, PhaseReauthorize:
		return !now.Before(c.Deadline) || c.Phase == PhaseWaiting && c.Wait.Kind == "timer" && !now.Before(c.Due)
	}
	return false
}

func Advance(ctx context.Context, s *Store, r Runner, id string) error {
	unlock, err := lockRun(s, id)
	if err != nil {
		return err
	}
	defer unlock()
	a, c, err := snapshot(s, id)
	if err != nil {
		return err
	}
	switch c.Phase {
	case PhaseRunning:
		// We own the lock now, so the process that started this engine is gone.
		return transition(s, id, c, func(st *RunState) {
			st.finish(StatusInterrupted, "execution interrupted; check the last confirmed step before starting a new run")
		})
	case PhaseSending:
		return recordReceipt(s, id, c, "")
	case PhaseQuery:
		checker, ok := r.(accessChecker)
		if !ok {
			return recordReceipt(s, id, c, "")
		}
		access, err := checker.CheckAccess(ctx, a)
		if err != nil || digest(access.Receiver) != c.ReceiverBinding {
			if err := recordReceipt(s, id, c, ""); err != nil {
				return err
			}
			return errAccess
		}
		if err := recordReceipt(s, id, c, access.Receiver.deliver(ctx, c, true)); err != nil {
			return err
		}
		if c.Phase != PhaseReady {
			return nil
		}
	case PhaseWaiting, PhaseReauthorize:
		if !nowFunc().Before(c.Deadline) {
			return expire(s, id, c)
		}
		if !c.NeedsAdvance(nowFunc()) {
			return nil
		}
		if err := transition(s, id, c, func(st *RunState) { st.Checkpoint.Phase = PhaseReady; st.Checkpoint.Confirmed = "timer" }); err != nil {
			return err
		}
	case PhaseReady:
	default:
		return nil
	}
	if !nowFunc().Before(c.Deadline) {
		return expire(s, id, c)
	}
	if ready, ok := r.(RunnerReadiness); ok && !ready.CanStart(a) {
		return nil
	}
	access, binding, err := checkAccess(ctx, r, a, c)
	if err != nil || binding != c.Binding {
		return revoke(s, id, c)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !nowFunc().Before(c.Deadline) {
		return expire(s, id, c)
	}
	if c.Wait.Receiver != "" && !c.Received {
		if c.RequestID != "" {
			return recordReceipt(s, id, c, "")
		}
		if err := recordIntent(s, id, c); err != nil {
			return err
		}
		// Persisting the intent is the commit point for the ONLY POST.
		if err := recordReceipt(s, id, c, access.Receiver.deliver(ctx, c, false)); err != nil {
			return err
		}
		if c.Phase != PhaseReady {
			return nil
		}
		access, binding, err = checkAccess(ctx, r, a, c)
		if err != nil || binding != c.Binding {
			return revoke(s, id, c)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !nowFunc().Before(c.Deadline) {
		return expire(s, id, c)
	}
	if err := transition(s, id, c, func(st *RunState) {
		st.LastStatus = StatusRunning
		cp := st.Checkpoint
		cp.Phase, cp.StepID, cp.AttemptID = PhaseRunning, rand.Text(), rand.Text()
	}); err != nil {
		return err
	}
	ctx = context.WithValue(ctx, executionKey{}, execution{access.Target, access.Identity})
	if c.Revision != "" {
		ctx = flow.WithGrant(ctx, flow.NewGrant(c.Revision))
	}
	_, err = runClaimed(ctx, s, r, a, c.Kind)
	return err
}

func recordReceipt(s *Store, id string, c *Checkpoint, status string) error {
	return transition(s, id, c, func(st *RunState) {
		cp := st.Checkpoint
		cp.WaitID = rand.Text()
		switch status {
		case "completed":
			cp.Received, cp.Confirmed, cp.Phase = true, "receipt", PhaseReady
			st.LastError = ""
		case "unchanged":
			cp.Received, cp.Confirmed = true, "unchanged"
			st.finish(StatusUnchanged, "")
			st.ConsecutiveFails = 0
		case "failed":
			cp.Received, cp.Confirmed = true, "failed"
			st.finish(StatusError, "receiver reported failure")
		default:
			cp.Phase = PhaseUncertain
			st.LastError = ""
		}
	})
}

// Resume schedules only the admitted continuation. It holds no worker or
// engine while a gate is parked and is safe to race against another process.
func Resume(ctx context.Context, s *Store, r Runner, id string) {
	go func() {
		runCtx, cancel := context.WithTimeout(ctx, ScheduledRunCeiling)
		defer cancel()
		// A duplicate decision may be checking its stale IDs for a few
		// milliseconds. Retry lock acquisition only. Never retry a dispatch.
		for delay := 20 * time.Millisecond; ; delay *= 2 {
			err := Advance(runCtx, s, r, id)
			if !errors.Is(err, errActive) {
				if err != nil && !errors.Is(err, errStale) && !errors.Is(err, errAccess) {
					config.Logger().Printf("[automation] could not advance %q", id)
				}
				return
			}
			if delay > 400*time.Millisecond {
				return
			}
			select {
			case <-runCtx.Done():
				return
			case <-time.After(delay):
			}
		}
	}()
}

func recordIntent(s *Store, id string, c *Checkpoint) error {
	return transition(s, id, c, func(st *RunState) {
		cp := st.Checkpoint
		cp.Phase, cp.RequestID = PhaseSending, rand.Text()
		cp.StepID, cp.AttemptID = rand.Text(), rand.Text()
	})
}
