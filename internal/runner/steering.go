package runner

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
)

// TurnInbox belongs to one interactive turn. Its single slot provides back
// pressure. The client owns a pending message until the durable append wins.
type TurnInbox struct {
	pending chan *supplement
	closed  chan struct{}
}

type supplement struct {
	ctx    context.Context
	text   string
	commit func() error
	reply  chan error
}

type inboxKey struct{}
type boundaryKey struct{}

var ErrNextTurn = errors.New("no safe insertion point, send after this turn")

func WithTurnInbox(ctx context.Context) (context.Context, *TurnInbox) {
	in := &TurnInbox{pending: make(chan *supplement, 1), closed: make(chan struct{})}
	return context.WithValue(ctx, inboxKey{}, in), in
}

// Close is called once, by the owner of the turn.
func (in *TurnInbox) Close() { close(in.closed) }

// Offer waits until the main agent can take a supplement at a model boundary.
// A canceled HTTP request only cancels a pending offer, never a tool call.
func (in *TurnInbox) Offer(ctx context.Context, text string, commit func() error) error {
	req := &supplement{ctx: ctx, text: text, commit: commit, reply: make(chan error, 1)}
	select {
	case in.pending <- req:
	default:
		return ErrNextTurn
	}
	select {
	case err := <-req.reply:
		return err
	case <-in.closed:
		select {
		case err := <-req.reply:
			return err
		default:
			return ErrNextTurn
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

type insertion struct {
	offset  int
	message *schema.Message
}

// The Eino middleware and the event reader can run on different goroutines.
// Only insert after the event reader has persisted every trailing tool result.
// Keep the same relative order in live history as in the JSONL transcript.
type modelBoundary struct {
	in         *TurnInbox
	mu         sync.Mutex
	tools      map[string]int
	advanced   chan struct{}
	insertions []insertion
	closed     bool
}

func withModelBoundary(ctx context.Context) (context.Context, *modelBoundary) {
	in, _ := ctx.Value(inboxKey{}).(*TurnInbox)
	if in == nil {
		return ctx, nil
	}
	b := &modelBoundary{in: in, tools: make(map[string]int), advanced: make(chan struct{}, 1)}
	return context.WithValue(ctx, boundaryKey{}, b), b
}

func (b *modelBoundary) recorded(id string, offset int) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.tools[id] = offset
	b.mu.Unlock()
	select {
	case b.advanced <- struct{}{}:
	default:
	}
}

func (b *modelBoundary) finish(history []adk.Message) []adk.Message {
	if b == nil {
		return history
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	if len(b.insertions) == 0 {
		return history
	}
	out := make([]adk.Message, 0, len(history)+len(b.insertions))
	start := 0
	for _, item := range b.insertions {
		out = append(out, history[start:item.offset]...)
		out = append(out, item.message)
		start = item.offset
	}
	return append(out, history[start:]...)
}

type steeringMiddleware struct {
	*adk.BaseChatModelAgentMiddleware
}

// NewSteeringMiddleware is installed only on interactive Web root agents.
// Subagents, workflows and unattended turns cannot consume this inbox.
func NewSteeringMiddleware() adk.ChatModelAgentMiddleware {
	return &steeringMiddleware{&adk.BaseChatModelAgentMiddleware{}}
}

func (*steeringMiddleware) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	b, _ := ctx.Value(boundaryKey{}).(*modelBoundary)
	if b == nil || state == nil || len(b.in.pending) == 0 {
		return ctx, state, nil
	}
	var ids []string
	for i := len(state.Messages) - 1; i >= 0; i-- {
		msg := state.Messages[i]
		if msg == nil || msg.Role != schema.Tool || msg.ToolCallID == "" {
			break
		}
		ids = append(ids, msg.ToolCallID)
	}
	if len(ids) == 0 {
		return ctx, state, nil
	}
	var req *supplement
	select {
	case req = <-b.in.pending:
	default:
		return ctx, state, nil
	}
	// Never stall a model indefinitely if a tool stream could not be paired.
	ceiling := time.NewTimer(2 * time.Second)
	defer ceiling.Stop()
	for {
		b.mu.Lock()
		after := 0
		for _, id := range ids {
			pos, ok := b.tools[id]
			if !ok {
				after = 0
				break
			}
			after = max(after, pos)
		}
		if b.closed || req.ctx.Err() != nil || ctx.Err() != nil {
			b.mu.Unlock()
			break
		}
		if after > 0 && (len(b.insertions) == 0 || after > b.insertions[len(b.insertions)-1].offset) {
			err := req.commit()
			if err == nil {
				msg := schema.UserMessage(req.text)
				state.Messages = append(state.Messages, msg)
				b.insertions = append(b.insertions, insertion{offset: after, message: msg})
			}
			b.mu.Unlock()
			req.reply <- err
			return ctx, state, nil
		}
		b.mu.Unlock()
		select {
		case <-b.advanced:
			continue
		case <-ctx.Done():
		case <-req.ctx.Done():
		case <-ceiling.C:
		}
		break
	}
	req.reply <- ErrNextTurn
	return ctx, state, nil
}
