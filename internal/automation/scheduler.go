package automation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/filelock"
)

// schedulerLockFile is held by the single process that owns periodic firing. It
// is intentionally SEPARATE from the storage write lock (automation.lock): the
// election lock is held for the whole process lifetime, while storage writes
// take their lock briefly — conflating them would let the long-held election
// lock starve short writes.
const schedulerLockFile = "automation-scheduler.lock"

// ScheduledRunCeiling bounds a scheduled (headless) run's wall-clock time. This
// is a liveness bound, not a safety guardrail: with ask_user/automation_create
// excluded from headless runs, the remaining hang vector is an agent loop, and
// an unbounded run would hold an engine forever. Manual runs are not capped.
const ScheduledRunCeiling = 30 * time.Minute

// manualRunStaleWindow bounds how long a manual run may sit in "running" before
// reconciliation treats it as a zombie. Manual runs are uncapped and bypass the
// scheduler election, so on restart we can't prove one is dead the way we can a
// scheduled run; we only reset clearly-stale ones (older than this window).
const manualRunStaleWindow = 2 * time.Hour

// Runner executes one automation run to completion. Implementations (internal/web)
// reuse the Engine: build a headless engine for the automation's project + mode,
// inject the prompt, and block until the agent is done. The returned sessionID
// identifies the recorded session.
type Runner interface {
	StartRun(ctx context.Context, a *Automation, kind string) (sessionID string, err error)
}

// RunnerReadiness is an optional pre-claim gate. Conversation-backed runners
// use it to keep a due trigger pending while its owner conversation is busy,
// matching cron reinjection semantics without consuming a once trigger.
type RunnerReadiness interface {
	CanStart(a *Automation) bool
}

// SkipNotifier is called when the scheduler skips a fire without running (e.g.
// the bound project is gone). Optional.
type SkipNotifier func(a *Automation, reason string)

// Scheduler owns periodic firing for the process that wins the election lock.
// Non-owner processes can still manage definitions and trigger manual runs
// (which bypass the scheduler entirely).
type Scheduler struct {
	store    *Store
	runner   Runner
	interval time.Duration
	onSkip   SkipNotifier

	mu       sync.Mutex
	inflight map[string]bool
}

// NewScheduler builds a scheduler. interval<=0 defaults to 30s.
func NewScheduler(store *Store, runner Runner) *Scheduler {
	return &Scheduler{
		store:    store,
		runner:   runner,
		interval: 30 * time.Second,
		inflight: map[string]bool{},
	}
}

// Run blocks until ctx is cancelled. It first contends for the election lock; if
// another process owns it, Run returns immediately (this process won't fire
// scheduled runs, but manual runs still work). The flock is released by the OS
// on process exit, so a crashed owner never deadlocks the election.
func (s *Scheduler) Run(ctx context.Context) {
	lockPath := filepath.Join(s.store.dir, schedulerLockFile)
	lock, ok, err := filelock.Try(lockPath)
	if err != nil {
		config.Logger().Printf("[automation] scheduler lock error, not scheduling: %v", err)
		return
	}
	if !ok {
		config.Logger().Printf("[automation] another process owns scheduling; periodic runs disabled here")
		return
	}
	defer func() { _ = lock.Release() }()
	config.Logger().Printf("[automation] scheduler started (owner)")

	// Acquiring the election lock means any prior owner is gone: reconcile runs
	// it left marked "running" (zombies) so skip-if-running and the UI recover.
	s.reconcileStale()

	t := time.NewTicker(s.interval)
	defer t.Stop()
	s.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx)
		}
	}
}

// reconcileStale resets run-state left in "running" by a crashed owner so
// skip-if-running and the UI recover. Scheduled runs are reset unconditionally:
// winning the election lock proves the prior SCHEDULER owner is gone. Manual
// runs need a time heuristic instead — one may be executing right now in a
// DIFFERENT process (manual runs bypass the election), so resetting a fresh one
// would briefly show a bogus "interrupted" for a live cross-process run; only
// runs older than manualRunStaleWindow are treated as zombies.
func (s *Scheduler) reconcileStale() {
	now := nowFunc()
	for _, a := range s.store.List() {
		st := s.store.State(a.ID)
		if st.LastStatus != StatusRunning || st.Checkpoint != nil {
			continue
		}
		// Scheduled runs — schedule AND once, both auto-fired — are reset
		// unconditionally: winning the election lock proves the prior
		// SCHEDULER owner is gone. Manual runs need a time heuristic instead —
		// one may be executing right now in a DIFFERENT process (manual runs
		// bypass the election), so resetting a fresh one would briefly show a
		// bogus "interrupted" for a live cross-process run; only runs older
		// than manualRunStaleWindow are treated as zombies.
		if a.Trigger.Type != TriggerSchedule && a.Trigger.Type != TriggerOnce {
			if t, err := time.Parse(time.RFC3339, st.LastRunAt); err == nil && now.Sub(t) < manualRunStaleWindow {
				continue
			}
		}
		_ = s.store.UpdateState(a.ID, func(st *RunState) {
			st.LastStatus = StatusInterrupted
			st.LastError = "previous run interrupted (process restart)"
		})
	}
}

func (s *Scheduler) tick(ctx context.Context) {
	if err := s.store.Refresh(); err != nil {
		config.Logger().Printf("[automation] refresh failed: %v", err)
		return
	}
	now := nowFunc()
	for _, a := range s.store.List() {
		// Manual triggers never auto-fire; schedule and once do.
		st := s.store.State(a.ID)
		if st.Active() && st.Checkpoint != nil {
			if st.Checkpoint.NeedsAdvance(now) {
				Resume(ctx, s.store, s.runner, a.ID)
			}
			continue
		}
		auto := a.Trigger.Type == TriggerSchedule || a.Trigger.Type == TriggerOnce
		if !a.Enabled || !auto {
			continue
		}

		next, err := time.Parse(time.RFC3339, st.NextRunAt)
		if st.NextRunAt == "" || err != nil {
			// First sight (or state reset). A once trigger seeds LATE-DELIVERY:
			// it fires exactly once even if its pinned time already passed
			// (same-minute picks, scheduler downtime). The consumed-slot latch
			// blocks re-seeding only while it matches the CURRENT pin —
			// retargeting At to a new time re-arms the one-shot. Recurring
			// triggers with no future fire (corrupt expression) are skipped
			// WITHOUT writing — writing "" here would re-persist the same
			// state every tick.
			if a.Trigger.Type == TriggerOnce {
				if at, perr := time.Parse(time.RFC3339, a.Trigger.At); perr == nil {
					if st.LastFiredSlot != SlotKey(at) {
						_ = s.store.UpdateState(a.ID, func(rs *RunState) {
							rs.NextRunAt = at.Format(time.RFC3339)
						})
					}
				}
				continue
			}
			seed, ok := ComputeNextRun(now, a.Trigger)
			if !ok {
				continue
			}
			_ = s.store.UpdateState(a.ID, func(rs *RunState) {
				rs.NextRunAt = seed.Format(time.RFC3339)
			})
			continue
		}
		if now.Before(next) {
			continue // not due yet
		}

		slot := SlotKey(next)
		if slot == st.LastFiredSlot {
			// Already fired this wall-clock minute (DST fall-back guard); advance.
			_ = s.store.UpdateState(a.ID, func(rs *RunState) {
				rs.NextRunAt = nextRunString(now, a.Trigger)
			})
			continue
		}

		s.mu.Lock()
		busy := s.inflight[a.ID]
		s.mu.Unlock()
		// Skip if a scheduled run is still in flight (s.inflight) OR a manual run
		// is currently executing (LastStatus), so a scheduled fire can't overlap a
		// manual "Run Now" that races it. A crashed-run zombie left at "running" is
		// cleared by reconcileStale on the next owner election.
		if busy || st.LastStatus == StatusRunning {
			continue
		}
		if readiness, ok := s.runner.(RunnerReadiness); ok && !readiness.CanStart(a) {
			continue
		}

		// Fire-time precheck: the bound project must still exist locally.
		if !projectUsable(a.ProjectPath) {
			s.skipAndMaybeDisable(a, "project path is missing or not local: "+a.ProjectPath)
			_ = s.store.UpdateState(a.ID, func(rs *RunState) {
				rs.NextRunAt = nextRunString(now, a.Trigger)
			})
			continue
		}

		s.fire(ctx, a, slot, now)
	}
}

func (s *Scheduler) fire(ctx context.Context, a *Automation, slot string, now time.Time) {
	s.mu.Lock()
	s.inflight[a.ID] = true
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.inflight, a.ID)
			s.mu.Unlock()
		}()
		runCtx, cancel := context.WithTimeout(ctx, ScheduledRunCeiling)
		defer cancel()
		_, _ = executeRun(runCtx, s.store, s.runner, a, KindScheduled, slot, now)
	}()
}

func (s *Scheduler) skipAndMaybeDisable(a *Automation, reason string) {
	// State mutation and the conditional auto-disable happen in one lock scope so
	// a concurrent successful run can't reset ConsecutiveFails between them.
	_, _ = s.store.UpdateStateAndMaybeDisable(a.ID, func(rs *RunState) {
		if rs.Active() {
			return
		}
		rs.LastStatus = StatusSkipped
		rs.LastErrorCode = ""
		rs.LastError = reason
		rs.LastRunAt = nowFunc().Format(time.RFC3339)
		rs.ConsecutiveFails++
	})
	if s.onSkip != nil {
		s.onSkip(a, reason)
	}
}

// ExecuteRun runs an automation through the runner and records terminal state.
// It blocks until completion. Shared by the scheduler (scheduled fires) and the
// manual ▶ path so state bookkeeping is identical. For scheduled runs, repeated
// errors increment ConsecutiveFails and auto-disable past the threshold.
func ExecuteRun(ctx context.Context, store *Store, runner Runner, a *Automation, kind string) (string, error) {
	return executeRun(ctx, store, runner, a, kind, "", time.Time{})
}

func executeRun(ctx context.Context, store *Store, runner Runner, a *Automation, kind, slot string, now time.Time) (string, error) {
	// A scheduled once is claimed and consumed against the CURRENT persisted pin
	// in one cross-process transaction. This rejects a copied definition when a
	// user retargets it between tick and this goroutine, and returns the latest
	// definition snapshot for the actual run. Manual once runs remain previews.
	plan := planRun(ctx, runner, a, kind)
	if slot != "" && a.Trigger.Type == TriggerSchedule {
		// Consume a recurring slot in the same state write as its wait or run.
		plan.slot, plan.next = slot, nextRunString(now, a.Trigger)
	}
	if kind == KindScheduled && a.Trigger.Type == TriggerOnce {
		current, claimed, err := store.tryClaimScheduledOnce(a.ID, a.Trigger.At, &plan)
		if err != nil {
			return "", fmt.Errorf("claim scheduled once %q: %w", a.ID, err)
		}
		if !claimed {
			return "", fmt.Errorf("scheduled once automation %q is no longer claimable", a.ID)
		}
		a = current
	} else {
		// Atomically claim every other run. If a run for this automation is
		// already in progress (a scheduled fire racing a manual "Run Now", or
		// another process), refuse rather than overlap it.
		claimed, err := store.tryMarkRunning(a.ID, &plan)
		if err != nil {
			return "", fmt.Errorf("claim automation run %q: %w", a.ID, err)
		}
		if !claimed {
			return "", fmt.Errorf("a run is already in progress for automation %q", a.ID)
		}
	}

	if plan.reason != "" {
		return "", errors.New(plan.reason)
	}
	if plan.checkpoint != nil {
		return "", nil
	}
	return runClaimed(ctx, store, runner, a, kind)
}

func runClaimed(ctx context.Context, store *Store, runner Runner, a *Automation, kind string) (string, error) {
	sessionID, err := safeStartRun(ctx, runner, a, kind)
	if (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) && HasExecution(ctx) {
		if saveErr := store.UpdateState(a.ID, func(st *RunState) {
			st.LastSessionID = sessionID
			st.finish(StatusInterrupted, "execution interrupted")
		}); saveErr != nil {
			return sessionID, errors.Join(err, saveErr)
		}
		return sessionID, err
	}
	var targetErr *ModelError
	var errorCode string
	if errors.As(err, &targetErr) {
		errorCode = targetErr.Code
	}

	if err != nil && kind == KindScheduled {
		// Scheduled failure: increment ConsecutiveFails and auto-disable past the
		// threshold atomically (single lock scope) so a concurrent success can't
		// race the disable.
		_, saveErr := store.UpdateStateAndMaybeDisable(a.ID, func(rs *RunState) {
			if rs.Checkpoint != nil {
				rs.Checkpoint.Phase = StatusError
			}
			rs.LastSessionID = sessionID
			rs.LastStatus = StatusError
			rs.LastErrorCode = errorCode
			rs.LastError = truncate(err.Error(), 300)
			rs.ConsecutiveFails++
		})
		return sessionID, errors.Join(err, saveErr)
	}

	saveErr := store.UpdateState(a.ID, func(rs *RunState) {
		rs.LastSessionID = sessionID
		rs.LastErrorCode = errorCode
		if err != nil {
			// Manual failure: record the error but never auto-disable (manual runs
			// don't increment the failure counter).
			rs.LastStatus = StatusError
			rs.LastError = truncate(err.Error(), 300)
		} else {
			rs.LastStatus = StatusSuccess
			rs.LastError = ""
			rs.ConsecutiveFails = 0
		}
		if cp := rs.Checkpoint; cp != nil {
			cp.Phase = rs.LastStatus
			if err == nil {
				cp.Confirmed = "completed"
			}
		}
	})
	if saveErr != nil {
		return sessionID, errors.Join(err, saveErr)
	}
	return sessionID, err
}

// safeStartRun runs the runner with a recover guard so a panic in one
// automation run (the agent/engine stack is large and concurrent) becomes a
// recorded StatusError instead of crashing the whole host process — which would
// take down the web UI / TUI / scheduler with it.
func safeStartRun(ctx context.Context, runner Runner, a *Automation, kind string) (sessionID string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("automation run panicked: %v", r)
		}
	}()
	return runner.StartRun(ctx, a, kind)
}

func nextRunString(after time.Time, t Trigger) string {
	if n, ok := ComputeNextRun(after, t); ok {
		return n.Format(time.RFC3339)
	}
	return ""
}

func projectUsable(p string) bool {
	if !IsLocalPath(p) {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
