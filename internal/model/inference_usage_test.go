package model

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/cnjack/jcode/internal/usage"
)

func TestSessionBudgetAtInferenceBoundary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var payload struct {
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		text := `{"id":"resp","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`
		meter := `{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}`
		responses := strings.HasSuffix(r.URL.Path, "/responses")
		w.Header().Set("Content-Type", "application/json")
		if payload.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		switch {
		case responses && payload.Stream:
			_, _ = io.WriteString(w, "data: "+`{"type":"response.completed","response":`+text+"}\n\n")
		case responses:
			_, _ = io.WriteString(w, text)
		case payload.Stream:
			chunk := "data: " + `{"choices":[],"usage":` + meter + "}\n\n"
			_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"ok"}}]}`+"\n\n"+chunk+chunk+"data: [DONE]\n\n")
		default:
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok","role":"assistant"}}],"usage":`+meter+"}")
		}
	}))
	defer server.Close()
	ctx := t.Context()
	chat, err := NewChatModel(ctx, &ChatModelConfig{APIKey: "synthetic", Provider: "test", Model: "chat", BaseURL: server.URL + "/v1"})
	if err != nil {
		t.Fatal(err)
	}
	response, err := NewResponsesModel(ctx, &ResponsesModelConfig{Model: "responses", Provider: "test", BaseURL: server.URL + "/v1", Credential: func(context.Context) (string, map[string]string, error) { return "synthetic", nil, nil }})
	if err != nil {
		t.Fatal(err)
	}
	ledger := usage.NewLedger(usage.NewStore(filepath.Join(t.TempDir(), "events.jsonl")), "test-id", "project", false)
	ctx = usage.WithLedger(ctx, ledger, "turn", nil)
	in := []*schema.Message{schema.UserMessage("hello")}
	for _, m := range []einomodel.ToolCallingChatModel{chat, response} {
		if _, err = m.Generate(ctx, in); err != nil {
			t.Fatal(err)
		}
		s, streamErr := m.Stream(ctx, in)
		if streamErr != nil {
			t.Fatal(streamErr)
		}
		for {
			_, err = s.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		s.Close()
	}
	if s := ledger.Snapshot(); s.Reported != 60 || s.Calls != 4 || s.Reserved != 0 || s.Unpriced != 4 {
		t.Fatalf("usage %+v", s)
	}
	if err = ledger.SetLimit(60); err != nil {
		t.Fatal(err)
	}
	for _, m := range []einomodel.ToolCallingChatModel{chat, response} {
		if _, err = m.Generate(ctx, in); !errors.Is(err, usage.ErrLimit) {
			t.Fatalf("generate allowed %v", err)
		}
		if _, err = m.Stream(ctx, in); !errors.Is(err, usage.ErrLimit) {
			t.Fatalf("stream allowed %v", err)
		}
	}
	if requests.Load() != 4 || ledger.Snapshot().Calls != 4 {
		t.Fatalf("outbound calls %d, %+v", requests.Load(), ledger.Snapshot())
	}
}

func TestSessionBudgetCancelledWithoutReport(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	l := usage.NewLedger(usage.NewStore(filepath.Join(t.TempDir(), "events.jsonl")), "session", "project", false)
	ctx := usage.WithLedger(t.Context(), l, "turn", nil)
	r, err := beginInference(ctx, "custom", "m", nil, "synthetic", 0)
	if err != nil {
		t.Fatal(err)
	}
	finishInference(ctx, "m", r, AddParams{}, 10, context.Canceled)
	if s := l.Snapshot(); s.Reserved != 0 || s.Total != 0 || s.Unknown != 1 || s.Recent[0].Status != "cancelled" {
		t.Fatalf("cancelled request %+v", s)
	}
}
