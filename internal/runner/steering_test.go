package runner

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
)

func TestSteerWaitsForAllToolResultsAndPreservesOrder(t *testing.T) {
	ctx, in := WithTurnInbox(t.Context())
	defer in.Close()
	ctx, b := withModelBoundary(ctx)
	mw := NewSteeringMiddleware()
	state := &adk.ChatModelAgentState{Messages: []adk.Message{schema.UserMessage("first")}}
	committed := 0
	req := &supplement{ctx: ctx, text: "extra", commit: func() error { committed++; return nil }, reply: make(chan error, 1)}
	in.pending <- req
	_, _, err := mw.BeforeModelRewriteState(ctx, state, nil)
	if err != nil || len(in.pending) != 1 {
		t.Fatal("inserted before the initial model call")
	}
	tools := []adk.Message{schema.ToolMessage("one", "a"), schema.ToolMessage("two", "b")}
	state.Messages = append(state.Messages, tools...)
	b.recorded("b", 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = mw.BeforeModelRewriteState(ctx, state, nil)
	}()
	select {
	case <-done:
		t.Fatal("passed incomplete tool batch")
	case <-time.After(10 * time.Millisecond):
	}
	b.recorded("a", 2)
	<-done
	if err := <-req.reply; err != nil || committed != 1 || len(state.Messages) != 4 || state.Messages[3].Role != schema.User {
		t.Fatalf("supplement rejected: %v", err)
	}
	history := b.finish([]adk.Message{tools[1], tools[0], schema.AssistantMessage("done", nil)})
	if len(history) != 4 || history[2].Content != "extra" || history[3].Content != "done" {
		t.Fatalf("bad history: %+v", history)
	}
}

func TestInboxCancelAndRefuse(t *testing.T) {
	ctx, in := WithTurnInbox(t.Context())
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	commit := func() error { t.Error("unexpected commit"); return nil }
	if err := in.Offer(cancelled, "cancelled", commit); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	ctx, b := withModelBoundary(ctx)
	b.recorded("id", 1)
	state := &adk.ChatModelAgentState{Messages: []adk.Message{schema.ToolMessage("ok", "id")}}
	_, _, _ = NewSteeringMiddleware().BeforeModelRewriteState(ctx, state, nil)
	if len(state.Messages) != 1 {
		t.Fatal("cancelled offer changed model state")
	}
	in.Close()
	if err := in.Offer(ctx, "closed", commit); !errors.Is(err, ErrNextTurn) {
		t.Fatalf("closed: %v", err)
	}
}

func TestSteerCannotInjectWithoutDurableCommit(t *testing.T) {
	ctx, in := WithTurnInbox(t.Context())
	defer in.Close()
	ctx, b := withModelBoundary(ctx)
	b.recorded("id", 1)
	errWrite := errors.New("cannot persist")
	req := &supplement{ctx: ctx, text: "extra", commit: func() error { return errWrite }, reply: make(chan error, 1)}
	in.pending <- req
	state := &adk.ChatModelAgentState{Messages: []adk.Message{schema.ToolMessage("ok", "id")}}
	_, _, _ = NewSteeringMiddleware().BeforeModelRewriteState(ctx, state, nil)
	if err := <-req.reply; !errors.Is(err, errWrite) || len(state.Messages) != 1 || len(b.finish(state.Messages)) != 1 {
		t.Fatalf("commit error lost: %v", err)
	}
}
