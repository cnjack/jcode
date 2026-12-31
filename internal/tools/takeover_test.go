package tools

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/cnjack/jcode/internal/browser"
	"github.com/cnjack/jcode/internal/computer"
)

func TestTakeoverStopsWholeTurn(t *testing.T) {
	for _, cause := range []error{browser.ErrControlInterrupted, computer.ErrControlInterrupted, computer.ErrScreenLocked} {
		ctx, stop := WithTakeoverStop(t.Context())
		next, cancel := context.WithCancel(ctx)
		stopOnTakeover(next, errors.New("ordinary tool error"))
		if ctx.Err() != nil {
			t.Fatal("stopped on ordinary error")
		}
		stopOnTakeover(next, fmt.Errorf("action: %w", cause))
		stop()
		if !errors.Is(context.Cause(ctx), ErrTakeover) || !errors.Is(context.Cause(next), ErrTakeover) {
			t.Fatal("missing stop reason")
		}
		cancel()
	}
}
