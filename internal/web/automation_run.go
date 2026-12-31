package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/cnjack/jcode/internal/automation"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/flow"
	"github.com/cnjack/jcode/internal/handler"
	"github.com/cnjack/jcode/internal/model"
	"github.com/cnjack/jcode/internal/session"
)

// AutomationRunner adapts the web Server to automation.Runner so the scheduler
// (and the CLI, via the web server) can execute a run by reusing the Engine.
func (s *Server) AutomationRunner() automation.Runner {
	return automationRunner{s: s}
}

type automationRunner struct{ s *Server }

func (r automationRunner) CanStart(a *automation.Automation) bool {
	if a.ContextPolicy != automation.ContextConversation || a.OwnerSessionID == "" {
		return true
	}
	eng := r.s.resolveEngine(a.OwnerSessionID)
	return eng == nil || !eng.running.Load()
}

func (r automationRunner) StartRun(ctx context.Context, a *automation.Automation, kind string) (string, error) {
	if r.s.automations != nil && !automation.HasExecution(ctx) {
		current := r.s.automations.Get(a.ID)
		if current == nil {
			return "", fmt.Errorf("automation %q no longer exists", a.ID)
		}
		if current.Wait.Kind != "" {
			return "", errors.New("automation now requires an entry wait; start a new run")
		}
		if wf, ok := r.EntryWorkflow(current); ok && wf.Meta.Wait.Kind != "" {
			return "", errors.New("workflow now requires an entry wait; start a new run")
		}
		a = current
	}
	return r.s.runAutomation(ctx, a, kind)
}

// doneCapture wraps an event handler to capture the run's terminal error while
// preserving the wrapped handler's behavior (it still drives WS broadcast and
// WeChat/BLE completion notifications). The terminal error is delivered exactly
// once on the buffered channel.
type doneCapture struct {
	handler.AgentEventHandler
	done chan error
}

func (d *doneCapture) OnAgentDone(err error) {
	// Provider errors can contain response bodies, headers or URLs. Use a
	// fixed message for both notifications and the persisted run state.
	err = automationTerminalError(err)
	d.AgentEventHandler.OnAgentDone(err)
	select {
	case d.done <- err:
	default:
	}
}

func automationTerminalError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	}
	switch model.ClassifyError(err) {
	case model.ErrCategoryAuth:
		return &automation.ModelError{Code: "model_auth", Message: "Model authorization failed. Check the selected provider's credentials."}
	case model.ErrCategoryQuota:
		return errors.New("model quota exhausted; check the selected provider's plan")
	case model.ErrCategoryRateLimit:
		return errors.New("model rate limit reached; try again later")
	case model.ErrCategoryRequestSize:
		return errors.New("request body too large, reduce attachment sizes")
	case model.ErrCategoryContextOverflow:
		return errors.New("context is too long; shorten the prompt or conversation")
	default:
		return errors.New("automation failed; check the run and the selected model's availability")
	}
}

// runAutomation executes one automation run to completion by building a fresh,
// throwaway headless Engine, injecting the prompt, and blocking until the agent
// is done. The run is recorded as a normal session tagged with the automation id
// and trigger kind. Because there is no idle-evict, the engine is torn down on
// completion. Auto-fired schedule and once definitions are forced to full_access
// (headless approvals would hang); ctx carries the liveness ceiling.
func (s *Server) runAutomation(ctx context.Context, a *automation.Automation, kind string) (string, error) {
	if a.ContextPolicy == automation.ContextConversation {
		return s.runConversationAutomation(ctx, a, kind)
	}
	if s.newEngine == nil {
		return "", fmt.Errorf("automation runs are unavailable (setup mode)")
	}
	if info, err := os.Stat(a.ProjectPath); err != nil || !info.IsDir() {
		return "", fmt.Errorf("project path is missing or not a directory: %s", a.ProjectPath)
	}

	mode := automationRunMode(a)

	// Construct privately. The normal local engine path also installs the
	// foreground role and model, which can override the automation choice.
	factory := s.newAutomationEngine
	if factory == nil {
		factory = s.newEngine
	}
	ec, err := factory("", a.ProjectPath, mode)
	if err != nil {
		return "", fmt.Errorf("prepare automation engine: %w", err)
	}
	eng := newEngine(ec)
	ag, target, err := s.prepareAutomation(ctx, a, eng)
	if err != nil {
		eng.teardown()
		return "", err
	}
	eng.applyModelSwitch(ag, target.Provider, target.Model)
	if err := s.registerEngine(eng); err != nil {
		eng.teardown()
		return "", err
	}
	sid := eng.taskID

	done := make(chan error, 1)
	eng.emu.Lock()
	baseHandler := eng.eventHandler
	eng.emu.Unlock()
	if baseHandler == nil {
		s.deleteEngine(sid)
		return sid, errors.New("automation handler is unavailable")
	}
	if !s.tryStartEngine(eng) {
		s.deleteEngine(sid)
		return sid, fmt.Errorf("engine busy")
	}
	if _, err := s.submitMessageWithOptions(eng, a.Prompt, mode, "automation", sid, nil, submitMessageOptions{
		Grant: flow.TurnGrant(ctx), Agent: ag, EventHandler: &doneCapture{AgentEventHandler: baseHandler, done: done},
		Model: config.ModelRef{Provider: target.Provider, Model: target.Model},
	}); err != nil {
		s.deleteEngine(sid)
		return sid, err
	}
	s.stampAutomationMeta(sid, a, kind)

	var runErr error
	completed := false
	select {
	case runErr = <-done:
		completed = true
	case <-ctx.Done():
		// Liveness ceiling hit or server shutting down: cancel the in-flight run,
		// then give it a moment to flush a terminal record.
		eng.emu.Lock()
		cancel := eng.runCancel
		eng.emu.Unlock()
		if cancel != nil {
			cancel()
		}
		select {
		case runErr = <-done:
			completed = true
		case <-time.After(3 * time.Second):
			runErr = ctx.Err()
		}
	}

	runErr = verifyWorkflowResult(ctx, runErr)
	s.finalizeAutomationMeta(sid, runErr)
	if completed {
		s.deleteEngine(sid)
	} else {
		// The run goroutine is still live after the cancel; tearing down now would
		// Close the recorder under a live writer and truncate the session. Drain in
		// the background and reclaim the engine only once the run actually finishes.
		go func() {
			<-done
			s.deleteEngine(sid)
		}()
	}
	return sid, runErr
}

// runConversationAutomation resumes the owning conversation and injects the
// automation prompt as a synthetic user turn. It uses a one-turn headless agent
// over the conversation's current history, leaving the interactive agent and
// saved mode untouched. If the conversation is busy, the claimed automation
// waits for that turn to finish instead of opening a parallel history writer.
func (s *Server) runConversationAutomation(
	ctx context.Context,
	a *automation.Automation,
	kind string,
) (string, error) {
	if a.OwnerSessionID == "" {
		return "", fmt.Errorf("conversation automation %q has no owner session", a.ID)
	}

	var eng *Engine
	for {
		// Activation and the running claim share taskCreateMu with session deletion.
		// Without this lock span, deletion could clear the recorder after activation
		// but before the claim, and this run would recreate the deleted session.
		s.taskCreateMu.Lock()
		result, err := s.ensureConversationLocked(ctx, a.OwnerSessionID, a.ProjectPath, "automation", "")
		if err != nil {
			s.taskCreateMu.Unlock()
			return "", fmt.Errorf("resume automation conversation %q: %w", a.OwnerSessionID, err)
		}
		if result.Project != a.ProjectPath {
			s.taskCreateMu.Unlock()
			return "", fmt.Errorf(
				"automation conversation %q belongs to project %q, not %q",
				a.OwnerSessionID, result.Project, a.ProjectPath,
			)
		}
		eng = s.resolveEngine(a.OwnerSessionID)
		if eng == nil {
			s.taskCreateMu.Unlock()
			return "", fmt.Errorf("automation conversation %q has no runtime", a.OwnerSessionID)
		}
		claimed := s.tryStartEngine(eng)
		s.taskCreateMu.Unlock()
		if claimed {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}

	submitted := false
	defer func() {
		if !submitted {
			eng.running.Store(false)
		}
	}()
	automationAgent, target, err := s.prepareAutomation(ctx, a, eng)
	if err != nil {
		return "", err
	}

	done := make(chan error, 1)
	eng.emu.Lock()
	baseHandler := eng.eventHandler
	eng.emu.Unlock()
	if baseHandler == nil {
		return "", fmt.Errorf("conversation automation handler is unavailable")
	}
	capture := &doneCapture{AgentEventHandler: baseHandler, done: done}
	sid, err := s.submitMessageWithOptions(
		eng,
		firedMessage(ctx, a, kind),
		"full_access",
		"automation",
		a.OwnerSessionID,
		nil,
		submitMessageOptions{Grant: flow.TurnGrant(ctx), Agent: automationAgent, EventHandler: capture,
			Model: config.ModelRef{Provider: target.Provider, Model: target.Model}},
	)
	if err != nil {
		return sid, err
	}
	submitted = true

	select {
	case runErr := <-done:
		return sid, verifyWorkflowResult(ctx, runErr)
	case <-ctx.Done():
		eng.emu.Lock()
		cancel := eng.runCancel
		eng.emu.Unlock()
		if cancel != nil {
			cancel()
		}
		select {
		case runErr := <-done:
			return sid, verifyWorkflowResult(ctx, runErr)
		case <-time.After(3 * time.Second):
			return sid, ctx.Err()
		}
	}
}

func verifyWorkflowResult(ctx context.Context, err error) error {
	if g := flow.TurnGrant(ctx); g != nil && err == nil && !g.Completed() {
		return errors.New("the selected workflow did not finish; inspect the conversation before starting another run")
	}
	return err
}

func firedMessage(ctx context.Context, a *automation.Automation, kind string) string {
	if flow.TurnGrant(ctx) != nil {
		return a.Prompt
	}
	return conversationAutomationPrompt(a, kind)
}

func conversationAutomationPrompt(a *automation.Automation, kind string) string {
	return fmt.Sprintf(
		"<automation-fire id=%q kind=%q>\n%s\n</automation-fire>",
		a.ID, kind, a.Prompt,
	)
}

func automationRunMode(a *automation.Automation) string {
	mode := a.Mode
	if a.ContextPolicy == automation.ContextConversation || a.Trigger.Type == automation.TriggerSchedule || a.Trigger.Type == automation.TriggerOnce || mode == "" {
		return "full_access" // headless: Ask/Plan would block forever on approvals
	}
	return mode
}

// stampAutomationMeta tags a run's session with its automation id, trigger kind
// and a title, so it surfaces in "Recent runs" and is excluded from the main
// task list.
func (s *Server) stampAutomationMeta(sessionID string, a *automation.Automation, kind string) {
	_, _ = session.UpdateSessionMeta(sessionID, func(m *session.SessionMeta) {
		m.AutomationID = a.ID
		m.TriggerKind = kind
		if m.Title == "" {
			m.Title = a.Name
		}
		m.UpdatedAt = time.Now().Format(time.RFC3339)
	})
}

// finalizeAutomationMeta records the run-outcome audit fields used by the Status
// (Success/Failed) filter.
func (s *Server) finalizeAutomationMeta(sessionID string, runErr error) {
	_, _ = session.UpdateSessionMeta(sessionID, func(m *session.SessionMeta) {
		m.EndTime = time.Now().Format(time.RFC3339)
		m.UpdatedAt = m.EndTime
		if runErr != nil {
			m.TerminalStatus = automation.StatusError
			m.ErrorReason = truncateReason(runErr.Error(), 300)
		} else {
			m.TerminalStatus = automation.StatusSuccess
		}
	})
}

func truncateReason(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
