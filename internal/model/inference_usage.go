package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/schema"
	"github.com/cnjack/jcode/internal/usage"
)

// A custom gateway or subscription may have different pricing. Never infer
// a quote from the model name alone or through prefix matching.
func registryQuote(provider, model, endpoint string) *usage.Price {
	p := generatedProviders[provider]
	if p == nil || endpoint == "" || strings.TrimRight(p.API, "/") != strings.TrimRight(endpoint, "/") {
		return nil
	}
	m := p.Models[model]
	if m == nil || m.Cost == nil {
		return nil
	}
	c := m.Cost
	return &usage.Price{Input: c.Input, Output: c.Output, CacheRead: c.CacheRead, CacheWrite: c.CacheWrite}
}

// Estimate the actual request including tools. The reserve is an admission
// estimate, never a claim that a remote provider enforces a billing cap.
func beginInference(ctx context.Context, provider, model string, price *usage.Price, request any, output int) (*usage.Reservation, error) {
	if !usage.HasLedger(ctx) {
		return nil, nil
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("estimate model request: %w", err)
	}
	return reserveRequest(ctx, provider, model, price, len(raw), output)
}

func reserveRequest(ctx context.Context, provider, model string, price *usage.Price, size, output int) (*usage.Reservation, error) {
	if output <= 0 {
		output = 1024
	}
	return usage.Reserve(ctx, provider, model, price, usage.EstimateBytes(size), output)
}

func messageBytes(m *schema.Message) int {
	if m == nil {
		return 0
	}
	n := len(m.Content) + len(m.ReasoningContent)
	for _, c := range m.ToolCalls {
		n += len(c.Function.Name) + len(c.Function.Arguments)
	}
	return n
}

// Both transports settle exactly once per network attempt, including streaming
// errors. An abandoned call with no report has unknown usage, never a free bill.
func finishInference(ctx context.Context, model string, r *usage.Reservation, p AddParams, outputBytes int, err error) {
	status := "ok"
	if err != nil {
		status = "failed"
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			status = "cancelled"
		}
	}
	r.Finish(usage.Event{Prompt: p.Prompt, Completion: p.Completion, Total: p.Total, Cached: p.Cached, CacheWrite: p.CacheWrite, Reasoning: p.Reasoning, CacheSeen: p.CacheDetailsPresent}, outputBytes, status)
	if p.Total <= 0 {
		return
	}
	TokenTracker.Add(p)
	TokenTracker.AddByModel(model, p.Prompt, p.Completion, p.Total)
	if local := TokenTrackerFromContext(ctx); local != nil {
		local.Add(p)
		local.AddByModel(model, p.Prompt, p.Completion, p.Total)
	}
	if notify := UsageNotifierFromContext(ctx); notify != nil {
		notify()
	}
}
