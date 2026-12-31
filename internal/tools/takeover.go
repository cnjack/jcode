package tools

import (
	"context"
	"errors"

	"github.com/cnjack/jcode/internal/browser"
	"github.com/cnjack/jcode/internal/computer"
)

type takeoverKey struct{}

var ErrTakeover = errors.New("computer control paused after human input or screen lock; inspect the target before continuing")

// WithTakeoverStop cancels the enclosing turn, including a queued second
// action, even when the tool result itself is normalized to ordinary text.
func WithTakeoverStop(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	return context.WithValue(ctx, takeoverKey{}, cancel), func() { cancel(nil) }
}
func stopOnTakeover(ctx context.Context, err error) {
	if !errors.Is(err, computer.ErrControlInterrupted) && !errors.Is(err, computer.ErrScreenLocked) && !errors.Is(err, browser.ErrControlInterrupted) {
		return
	}
	if cancel, ok := ctx.Value(takeoverKey{}).(context.CancelCauseFunc); ok {
		cancel(ErrTakeover)
	}
}
