package runner

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/cnjack/jcode/internal/checks"
	"github.com/cnjack/jcode/internal/handler"
	"github.com/cnjack/jcode/internal/hooks"
	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/tools"
)

type executionEnvKey struct{}

// WithExecutionEnv binds the transport's live target to approvals and checks.
// A directory switch during a turn cannot move a local check to another host.
func WithExecutionEnv(ctx context.Context, env *tools.Env) context.Context {
	return context.WithValue(ctx, executionEnvKey{}, env)
}

func completionChecks(ctx context.Context, d hooks.Dispatcher, h handler.AgentEventHandler, rec *session.Recorder) error {
	if ctx.Err() != nil {
		return turnStopReason(ctx)
	}
	dir, specs := hooks.Completion(d)
	if len(specs) == 0 {
		return nil
	}
	env, _ := ctx.Value(executionEnvKey{}).(*tools.Env)
	if env == nil || env.IsRemote() || filepath.Clean(dir) != filepath.Clean(env.Pwd()) || rec == nil || rec.WorkspaceKind() == session.WorkspaceScratch {
		h.OnAgentText("\nChecks skipped · local workspace unavailable\n")
		for _, spec := range specs {
			if spec.Required {
				return fmt.Errorf("%w: local workspace unavailable", checks.ErrBlocked)
			}
		}
		return nil
	}
	r, err := checks.Run(ctx, rec.UUID(), dir, specs, "")
	if r != nil {
		text := "\n\n" + r.Summary() + "\n"
		if out, ok := h.(handler.CheckSummaryHandler); ok {
			out.OnCheckSummary(text)
		} else {
			h.OnAgentText(text)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return turnStopReason(ctx)
		}
		if r == nil {
			h.OnAgentText("\nCheck results unavailable\n")
		}
		for _, spec := range specs {
			if spec.Required {
				return fmt.Errorf("%w: %w", checks.ErrBlocked, err)
			}
		}
		return nil
	}
	if r.Blocked {
		return checks.ErrBlocked
	}
	return nil
}
