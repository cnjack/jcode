package agent

import (
	"context"

	"github.com/cnjack/jcode/internal/toolpolicy"
)

// Share the invocation identity with tool implementations without an import cycle.
func WithToolCallID(ctx context.Context, id string) context.Context {
	return toolpolicy.WithToolCallID(ctx, id)
}

func ToolCallIDFromContext(ctx context.Context) string {
	return toolpolicy.ToolCallIDFromContext(ctx)
}
