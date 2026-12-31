package toolpolicy

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

// Only the actual tool implementation can opt into concurrent reads. A tool
// named "read" from another source does not implicitly get this capability.
type parallelReader interface {
	ParallelRead(arguments string) bool
}

type batchOrder struct {
	*adk.BaseChatModelAgentMiddleware
}
type orderKey struct{}

// The agent is reusable. Keep the current batch on this run's context, never on
// the handler or in persistent session state. Each child gets a fresh scope.
type runOrder struct {
	readers map[string]parallelReader
	calls   map[string]*callGroup
	written sync.Map
}

// RecordBatchWrite and WrittenInBatch protect full replacements: the
// model decided their complete content before it saw any sibling results.
// A targeted edit, in contrast, is evaluated against the latest bytes.
func RecordBatchWrite(ctx context.Context, scope, target string) {
	if run, ok := ctx.Value(orderKey{}).(*runOrder); ok && run.calls != nil {
		run.written.Store([2]string{scope, target}, struct{}{})
	}
}

func WrittenInBatch(ctx context.Context, scope, target string) bool {
	run, ok := ctx.Value(orderKey{}).(*runOrder)
	if !ok {
		return false
	}
	_, ok = run.written.Load([2]string{scope, target})
	return ok
}

// A group is either one exclusive call or adjacent read-only calls. Only the
// predecessor is awaited, so an entire batch needs linear space and work.
type callGroup struct {
	prev         *callGroup
	done         chan struct{}
	pending      atomic.Int64
	failed       atomic.Bool
	hasSuccessor bool
}

// NewBatchOrder preserves model order across side effects without serializing
// independent reads. Install it outside hooks and approval.
func NewBatchOrder() adk.ChatModelAgentMiddleware {
	return &batchOrder{&adk.BaseChatModelAgentMiddleware{}}
}

func (*batchOrder) BeforeAgent(ctx context.Context, agent *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	run := &runOrder{readers: make(map[string]parallelReader)}
	for _, t := range agent.Tools {
		if r, ok := t.(parallelReader); ok {
			info, err := t.Info(ctx)
			if err != nil {
				return ctx, nil, fmt.Errorf("tool ordering: %w", err)
			}
			if info != nil {
				run.readers[info.Name] = r
			}
		}
	}
	return context.WithValue(ctx, orderKey{}, run), agent, nil
}

func (*batchOrder) AfterModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	run, ok := ctx.Value(orderKey{}).(*runOrder)
	if !ok || len(state.Messages) == 0 {
		return ctx, state, nil
	}
	last := state.Messages[len(state.Messages)-1]
	run.calls = nil
	run.written.Clear()
	if last == nil || len(last.ToolCalls) < 2 {
		return ctx, state, nil
	}
	calls := make(map[string]*callGroup, len(last.ToolCalls))
	var group *callGroup
	reading := false
	for _, call := range last.ToolCalls {
		if call.ID == "" || calls[call.ID] != nil {
			return ctx, nil, fmt.Errorf("tool ordering: missing or duplicate call ID in batch")
		}
		reader := run.readers[call.Function.Name]
		parallel := reader != nil && reader.ParallelRead(call.Function.Arguments)
		if !reading || !parallel {
			if group != nil {
				group.hasSuccessor = true
			}
			group = &callGroup{prev: group, done: make(chan struct{})}
		}
		reading = parallel
		group.pending.Add(1)
		calls[call.ID] = group
	}
	run.calls = calls
	return ctx, state, nil
}

func orderedCall[A, T any](ctx context.Context, tc *adk.ToolContext, next func(context.Context, A, ...tool.Option) (T, error)) func(context.Context, A, ...tool.Option) (T, error) {
	run, _ := ctx.Value(orderKey{}).(*runOrder)
	if run == nil || tc == nil || run.calls == nil {
		return next
	}
	g := run.calls[tc.CallID]
	return func(ctx context.Context, args A, opts ...tool.Option) (result T, err error) {
		if g == nil {
			return result, fmt.Errorf("tool ordering: unexpected call %q", tc.CallID)
		}
		success := false
		defer func() {
			if !success {
				g.failed.Store(true)
			}
			if g.pending.Add(-1) == 0 {
				close(g.done)
			}
		}()
		if prev := g.prev; prev != nil {
			select {
			case <-ctx.Done():
				return result, ctx.Err()
			case <-prev.done:
				if prev.failed.Load() {
					return result, fmt.Errorf("tool ordering: previous call failed")
				}
			}
		}
		if err = ctx.Err(); err != nil {
			return result, err
		}
		result, err = next(ctx, args, opts...)
		success = err == nil
		return result, err
	}
}

func (*batchOrder) WrapInvokableToolCall(ctx context.Context, next adk.InvokableToolCallEndpoint, tc *adk.ToolContext) (adk.InvokableToolCallEndpoint, error) {
	return orderedCall(ctx, tc, next), nil
}

func (*batchOrder) WrapEnhancedInvokableToolCall(ctx context.Context, next adk.EnhancedInvokableToolCallEndpoint, tc *adk.ToolContext) (adk.EnhancedInvokableToolCallEndpoint, error) {
	return orderedCall(ctx, tc, next), nil
}

// Eino consumes native tool streams only after every endpoint has returned.
// For a multi-call batch, consume the producer before unblocking its dependent
// calls. A lone stream and the usual invokable-to-stream adapter stay untouched.
func orderedStream[A, T any](ctx context.Context, tc *adk.ToolContext, next func(context.Context, A, ...tool.Option) (*schema.StreamReader[T], error)) func(context.Context, A, ...tool.Option) (*schema.StreamReader[T], error) {
	run, _ := ctx.Value(orderKey{}).(*runOrder)
	if run == nil || tc == nil || run.calls == nil {
		return next
	}
	if group := run.calls[tc.CallID]; group == nil || !group.hasSuccessor {
		return orderedCall(ctx, tc, next)
	}
	return orderedCall(ctx, tc, func(ctx context.Context, args A, opts ...tool.Option) (*schema.StreamReader[T], error) {
		s, err := next(ctx, args, opts...)
		if err != nil {
			return s, err
		}
		if s == nil {
			return nil, fmt.Errorf("tool ordering: empty stream for call %q", tc.CallID)
		}
		defer s.Close()
		var values []T
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			v, err := s.Recv()
			if err == io.EOF {
				return schema.StreamReaderFromArray(values), nil
			}
			if err != nil {
				return nil, err
			}
			// A native stream in the middle of a batch must be finite.
			// Fail closed rather than accumulate an unbounded sequence.
			const maxBufferedChunks = 16384
			if len(values) == maxBufferedChunks {
				return nil, fmt.Errorf("tool ordering: stream %q too long for a batch, run separately", tc.CallID)
			}
			values = append(values, v)
		}
	})
}

func (*batchOrder) WrapStreamableToolCall(ctx context.Context, next adk.StreamableToolCallEndpoint, tc *adk.ToolContext) (adk.StreamableToolCallEndpoint, error) {
	return orderedStream(ctx, tc, next), nil
}

func (*batchOrder) WrapEnhancedStreamableToolCall(ctx context.Context, next adk.EnhancedStreamableToolCallEndpoint, tc *adk.ToolContext) (adk.EnhancedStreamableToolCallEndpoint, error) {
	return orderedStream(ctx, tc, next), nil
}
