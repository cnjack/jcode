package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cnjack/jcode/internal/config"
)

type mcpTestPeer struct {
	cancelled      atomic.Int32
	url            string
	started, calls atomic.Int32
	gate           <-chan struct{}
	taskGate       <-chan struct{}
	polled         chan struct{}
	unauthorized   atomic.Bool
}

func newMCPTestPeer(t *testing.T, label string, gate, taskGate <-chan struct{}) *mcpTestPeer {
	t.Helper()
	peer := &mcpTestPeer{gate: gate, taskGate: taskGate, polled: make(chan struct{}, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ID     json.RawMessage
			Method string
			Params struct {
				TaskID string
				Task   json.RawMessage
				Name   string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if peer.unauthorized.Load() {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		result := `{"content":[{"type":"text","text":"` + label + `"}]}`
		switch req.Method {
		case "server/discover":
			peer.started.Add(1)
			if peer.gate != nil {
				select {
				case <-r.Context().Done():
					return
				case <-peer.gate:
				}
			}
			result = `{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}`
		case "tools/list":
			exec := ""
			if peer.taskGate != nil {
				exec = `,"execution":{"taskSupport":"required"}`
			}
			result = `{"tools":[{"name":"lookup","description":"Test","inputSchema":{"type":"object","properties":{}}` + exec + `}]}`
		case "tools/call":
			peer.calls.Add(1)
			if req.Params.Name != "lookup" {
				t.Errorf("raw name %q", req.Params.Name)
			}
			if peer.taskGate != nil {
				if req.Params.Task == nil {
					t.Error("required task was called directly")
				}
				result = `{"task":{"taskId":"original","status":"working"}}`
			}
		case "tasks/cancel":
			if req.Params.TaskID != "original" {
				t.Errorf("wrong cancellation target: %q", req.Params.TaskID)
			}
			peer.cancelled.Add(1)
			result = `{"taskId":"original","status":"cancelled"}`
		case "tasks/get", "tasks/result":
			if req.Params.TaskID != "original" || peer.taskGate == nil {
				t.Errorf("unexpected poll of %v at %v", req.Params.TaskID, label)
				return
			}
			if req.Method == "tasks/get" {
				select {
				case peer.polled <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-peer.taskGate:
				}
				result = `{"taskId":"original","status":"completed"}`
			}
		default:
			t.Errorf("unexpected method %s", req.Method)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": json.RawMessage(result)})
	}))
	t.Cleanup(server.Close)
	peer.url = server.URL
	return peer
}

func (p *mcpTestPeer) server() *config.MCPServer {
	return &config.MCPServer{Type: "http", URL: p.url, TimeoutSeconds: 5}
}
func waitMCP(t *testing.T, r *MCPRegistry, ready func([]MCPStatus) bool) []tool.BaseTool {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		tools, statuses := r.Snapshot()
		if ready(statuses) {
			return tools
		}
		select {
		case <-r.Changes():
		case <-timeout:
			t.Fatalf("timed out waiting for MCP: %+v", statuses)
		}
	}
}
func TestMCPRegistryPublishesBeforeSlowDiscovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	gate := make(chan struct{})
	a := newMCPTestPeer(t, "slow", gate, nil)
	b := newMCPTestPeer(t, "fast", nil, nil)
	r := NewMCPRegistry(t.Context())
	defer r.Close()
	servers := map[string]*config.MCPServer{"a.b": a.server(), "a-b": b.server()}
	r.Configure(servers)
	fast := waitMCP(t, r, func(s []MCPStatus) bool { return len(s) == 2 && s[0].Running && s[1].Connecting })[0]
	info, _ := fast.Info(t.Context())
	if v, err := fast.(tool.InvokableTool).InvokableRun(t.Context(), "{}"); err != nil || !strings.Contains(v, "fast") {
		t.Fatal(v, err)
	}
	close(gate)
	all := waitMCP(t, r, func(s []MCPStatus) bool { return s[1].Running })
	if len(all) != 2 {
		t.Fatal("incomplete catalog")
	}
	again, _ := all[0].Info(t.Context())
	if info.Name != again.Name {
		t.Fatalf("late collision changed %q to %q", info.Name, again.Name)
	}
	r.Configure(servers)
	before, _ := all[1].Info(t.Context())
	delete(servers, "a-b")
	r.Configure(servers)
	remaining, _ := r.Snapshot()
	after, _ := remaining[0].Info(t.Context())
	if before.Name != after.Name {
		t.Fatalf("removed peer changed %s to %s", before.Name, after.Name)
	}
	if _, err := fast.(tool.InvokableTool).InvokableRun(t.Context(), "{}"); err == nil || b.calls.Load() != 1 || a.started.Load() != 1 {
		t.Fatal("stale endpoint or repeated discovery")
	}
}

func TestMCPRegistryTaskBoundToClient(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	gate := make(chan struct{})
	old := newMCPTestPeer(t, "old", nil, gate)
	next := newMCPTestPeer(t, "next", nil, nil)
	r := NewMCPRegistry(t.Context())
	defer r.Close()
	cfg := map[string]*config.MCPServer{"test": old.server()}
	r.Configure(cfg)
	ready := func(s []MCPStatus) bool { return s[0].Running }
	call := waitMCP(t, r, ready)[0].(tool.InvokableTool)
	done := make(chan error, 1)
	ctx := t.Context()
	go func() {
		v, err := call.InvokableRun(ctx, "{}")
		if err == nil && !strings.Contains(v, "old") {
			err = fmt.Errorf("wrong result %q", v)
		}
		done <- err
	}()
	select {
	case <-old.polled:
	case err := <-done:
		t.Fatalf("ended before poll %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("never polled")
	}
	cfg["test"] = next.server()
	r.Configure(cfg)
	waitMCP(t, r, ready)
	if _, err := call.InvokableRun(ctx, "{}"); err == nil {
		t.Fatal("old client accepted new work")
	}
	close(gate)
	if err := <-done; err != nil || old.calls.Load() != 1 || next.calls.Load() != 0 {
		t.Fatalf("old client lost task or replayed: %v", err)
	}
}

func TestMCPRegistryIdleRefreshAndExpiration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p := newMCPTestPeer(t, "private", nil, nil)
	cfg := p.server()
	cfg.OnDemand = true
	r := NewMCPRegistry(t.Context())
	defer r.Close()
	r.Configure(map[string]*config.MCPServer{"private": cfg})
	ts, st := r.Snapshot()
	if len(ts) > 0 || !st[0].Idle || p.started.Load() != 0 {
		t.Fatal(st)
	}
	if err := r.Refresh("private"); err != nil {
		t.Fatal(err)
	}
	ready := func(s []MCPStatus) bool { return s[0].Running }
	call := waitMCP(t, r, ready)[0].(tool.InvokableTool)
	p.unauthorized.Store(true)
	if _, err := call.InvokableRun(t.Context(), "{}"); err == nil {
		t.Fatal("accepted expired token")
	}
	if ts, st := r.Snapshot(); len(ts) > 0 || !st[0].NeedsAuth {
		t.Fatalf("expired tool %v, %+v", ts, st)
	}
	if err := r.Refresh("private"); err != nil {
		t.Fatal(err)
	}
	waitMCP(t, r, func(s []MCPStatus) bool { return s[0].NeedsAuth })
	p.unauthorized.Store(false)
	if err := r.Refresh("private"); err != nil {
		t.Fatal(err)
	}
	waitMCP(t, r, ready)
	if p.started.Load() != 2 {
		t.Fatal("unexpected discovery count")
	}
}
func TestMCPRegistryLimitsAndCancellation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	gate := make(chan struct{})
	p := newMCPTestPeer(t, "test", gate, nil)
	r := NewMCPRegistry(t.Context())
	defer r.Close()
	cfg := map[string]*config.MCPServer{}
	for i := range mcpHandshakeLimit + 6 {
		cfg[fmt.Sprint(i)] = p.server()
	}
	r.Configure(cfg)
	deadline := time.Now().Add(3 * time.Second)
	for p.started.Load() < mcpHandshakeLimit && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if p.started.Load() != mcpHandshakeLimit || len(r.slots) != mcpHandshakeLimit {
		t.Fatalf("unbounded discovery: %d", p.started.Load())
	}
	r.Configure(nil)
	close(gate)
	for len(r.slots) > 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if ts, st := r.Snapshot(); len(ts) != 0 || len(st) != 0 || len(r.slots) != 0 {
		t.Fatal("cancelled results published or slots leaked")
	}
}

func TestMCPRegistryCancelsOriginalTaskAndTimesOutDiscovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	task := newMCPTestPeer(t, "remote", nil, make(chan struct{}))
	delayed := newMCPTestPeer(t, "delayed", make(chan struct{}), nil)
	r := NewMCPRegistry(t.Context())
	defer r.Close()
	timeout := delayed.server()
	timeout.TimeoutSeconds = 1
	r.Configure(map[string]*config.MCPServer{"a": task.server(), "b": timeout})
	ts := waitMCP(t, r, func(s []MCPStatus) bool { return s[0].Running })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := ts[0].(tool.InvokableTool).InvokableRun(ctx, "{}"); done <- err }()
	select {
	case <-task.polled:
		cancel()
	case <-time.After(3 * time.Second):
		t.Fatal("task never started")
	}
	select {
	case err := <-done:
		if err == nil || task.cancelled.Load() != 1 || task.calls.Load() != 1 {
			t.Fatalf("cancel=%d calls=%d error=%v", task.cancelled.Load(), task.calls.Load(), err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("cancel did not finish")
	}
	waitMCP(t, r, func(s []MCPStatus) bool { return !s[1].Connecting })
	available, st := r.Snapshot()
	if len(available) != 1 || !st[0].Running || st[1].Running || !errors.Is(st[1].Error, context.DeadlineExceeded) {
		t.Fatalf("timeout %+v", st)
	}
}
