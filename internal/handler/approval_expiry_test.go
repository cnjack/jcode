package handler

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWebApprovalExpiresAndDoesNotSurviveRestart(t *testing.T) {
	var old string
	for _, stale := range []bool{true, false} {
		h := NewWebHandler()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		promoted := false
		h.SetModePromotionCallback(func() error { promoted = true; return nil })
		result := make(chan error, 1)
		go func() {
			_, err := h.RequestApproval(ctx, ApprovalRequest{ToolName: "execute", ValidateTarget: func() error {
				if stale {
					return ErrApprovalChanged
				}
				return nil
			}})
			result <- err
		}()
		var id string
		select {
		case ev := <-h.Events():
			id = ev.Data.(WebApprovalRequestData).ID
		case <-ctx.Done():
			t.Fatal("missed request")
		}
		if old != "" && (old == id || h.ResolveApproval(old, true, true) == nil) {
			t.Fatal("old id reused")
		}
		old = id
		err := h.ResolveApproval(id, true, true)
		if stale != errors.Is(err, ErrApprovalChanged) || promoted == stale {
			t.Fatal(promoted, err)
		}
		if err := h.ResolveApproval(id, true, false); err == nil {
			t.Fatal("already resolved")
		}
		if err := <-result; stale != errors.Is(err, ErrApprovalChanged) {
			t.Fatal(err)
		}
	}
}
