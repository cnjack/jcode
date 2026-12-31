package tools

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"time"

	mcpp "github.com/cloudwego/eino-ext/components/tool/mcp"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cnjack/jcode/internal/config"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
)

const mcpHandshakeLimit = 4

// MCPRegistry owns process-local connections. Each entry is one generation.
// The mutex guards membership, discovery results and leases, never network I/O.
type MCPRegistry struct {
	aliases sync.Map // raw identity -> model alias, stable across reloads
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	entries map[string]*mcpEntry
	slots   chan struct{}
	changed chan struct{}
}

type mcpEntry struct {
	closed   chan struct{} // client.Close finished (including child process wait)
	registry *MCPRegistry
	cfg      *config.MCPServer
	ctx      context.Context
	cancel   context.CancelFunc
	status   MCPStatus
	tools    []tool.BaseTool
	client   *client.Client
	active   int
}

func NewMCPRegistry(ctx context.Context) *MCPRegistry {
	ctx, cancel := context.WithCancel(ctx)
	r := &MCPRegistry{ctx: ctx, cancel: cancel, entries: make(map[string]*mcpEntry), slots: make(chan struct{}, mcpHandshakeLimit), changed: make(chan struct{}, 1)}
	context.AfterFunc(ctx, r.Close)
	return r
}

// Changes coalesces notifications. Consumers always read the latest snapshot.
func (r *MCPRegistry) Changes() <-chan struct{} { return r.changed }

func (r *MCPRegistry) notify() {
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

func (r *MCPRegistry) Close() {
	r.cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, e := range r.entries {
		delete(r.entries, name)
		e.stop()
	}
	r.notify()
}

// Configure preserves unchanged transports. A retired entry rejects new calls
// immediately, but its existing calls retain the original connection.
func (r *MCPRegistry) Configure(servers map[string]*config.MCPServer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil {
		return
	}
	for name, e := range r.entries {
		if cfg := servers[name]; cfg == nil || cfg.Disabled || !reflect.DeepEqual(e.cfg, cfg) {
			delete(r.entries, name)
			if e.active == 0 {
				e.stop()
			}
		}
	}
	for _, name := range sortedEnabledMCPServerNames(servers) {
		if r.entries[name] == nil {
			r.start(name, servers[name].Clone(), servers[name].OnDemand)
		}
	}
}

// Refresh also serves as the explicit start action for on-demand transports.
func (r *MCPRegistry) Refresh(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.entries[name]
	if e == nil || r.ctx.Err() != nil {
		return errors.New("MCP server is disabled or unavailable")
	}
	if e.active == 0 {
		e.stop()
	}
	r.start(name, e.cfg, false)
	r.notify()
	return nil
}

func (r *MCPRegistry) start(name string, cfg *config.MCPServer, idle bool) {
	ctx, cancel := context.WithCancel(r.ctx)
	e := &mcpEntry{closed: make(chan struct{}), registry: r, cfg: cfg, ctx: ctx, cancel: cancel, status: MCPStatus{Name: name, Idle: idle, Connecting: !idle}}
	r.entries[name] = e
	if !idle {
		go e.discover(name)
	}
}

func (e *mcpEntry) stop() {
	e.cancel()
	if c := e.client; c != nil {
		e.client = nil
		go func() { _ = c.Close(); close(e.closed) }()
	}
}

func (e *mcpEntry) discover(name string) {
	r := e.registry
	select {
	case <-e.ctx.Done():
		return
	case r.slots <- struct{}{}:
	}
	defer func() { <-r.slots }()
	if e.ctx.Err() != nil {
		return
	}

	// Start owns the stdio process for the entire connection lifetime. Stop
	// the watchdog after discovery instead of cancelling a successful Start.
	timeout := mcpTimeout(e.cfg)
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	timer := time.AfterFunc(timeout, e.cancel)
	cli, ts, err := e.connect(name)
	if !timer.Stop() {
		err = context.DeadlineExceeded
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	e.client = cli
	if r.entries[name] != e || r.ctx.Err() != nil {
		e.stop()
		return
	}
	e.status.Connecting = false
	if err != nil {
		e.fail(err)
	} else {
		e.status.Running = true
		e.tools = ts
	}
	r.notify()
}

func (e *mcpEntry) connect(name string) (*client.Client, []tool.BaseTool, error) {
	base, err := buildMCPClient(name, e.cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("client create failed: %w", err)
	}
	cli := newMCPTaskClient(base.GetTransport(), e)
	if err := cli.Start(e.ctx); err != nil {
		return cli.Client, nil, fmt.Errorf("start failed: %w", err)
	}
	req := mcp.InitializeRequest{}
	req.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	req.Params.ClientInfo = mcp.Implementation{Name: "little-jack", Version: "1.0.0"}
	if _, err := cli.Initialize(e.ctx, req); err != nil {
		return cli.Client, nil, fmt.Errorf("init failed: %w", err)
	}
	ts, err := mcpp.GetTools(e.ctx, &mcpp.Config{Cli: cli})
	if err != nil {
		return cli.Client, nil, fmt.Errorf("fetch tools failed: %w", err)
	}
	return cli.Client, ts, nil
}

func (e *mcpEntry) fail(err error) {
	e.status.Running = false
	e.status.NeedsAuth = isMCPAuthError(err)
	if e.status.NeedsAuth {
		err = errors.New("authorization required — run login")
	}
	e.status.Error = err
	e.tools = nil
	if e.active == 0 {
		e.stop()
	}
}

func (e *mcpEntry) acquire() bool {
	r := e.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries[e.status.Name] != e || !e.status.Running || e.ctx.Err() != nil {
		return false
	}
	e.active++
	return true
}

func (e *mcpEntry) release() {
	r := e.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	e.active--
	if e.active == 0 && (r.entries[e.status.Name] != e || !e.status.Running) {
		e.stop()
	}
}

func (e *mcpEntry) transportFailure(err error) {
	r := e.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries[e.status.Name] == e && e.status.Running {
		e.fail(err)
		r.notify()
	}
}

// Snapshot copies the membership and results together. Tool metadata is
// prepared outside the lock. Even pending peers reserve their namespaces.
func (r *MCPRegistry) Snapshot() ([]tool.BaseTool, []MCPStatus) {
	r.mu.Lock()
	statuses := make([]MCPStatus, 0, len(r.entries))
	sets := make([]mcpServerToolSet, 0, len(r.entries))
	for name, e := range r.entries {
		statuses = append(statuses, e.status)
		sets = append(sets, mcpServerToolSet{serverName: name, tools: e.tools})
	}
	r.mu.Unlock()
	sort.Slice(statuses, func(i, j int) bool { return statuses[i].Name < statuses[j].Name })
	ts, counts, errs := canonicalizeMCPWithAliases(r.ctx, sets, &r.aliases)
	for i := range statuses {
		st := &statuses[i]
		st.ToolCount = counts[st.Name]
		if err := errs[st.Name]; err != nil {
			st.Running = false
			st.Error = fmt.Errorf("prepare tools failed: %w", err)
		}
	}
	return ts, statuses
}

// LoadMCPTools preserves the synchronous CLI contract. Callers own the parent
// context and should cancel it when their catalog goes out of scope.
func LoadMCPTools(ctx context.Context, servers map[string]*config.MCPServer) ([]tool.BaseTool, []MCPStatus) {
	r := NewMCPRegistry(ctx)
	r.Configure(servers)
	return r.Wait()
}

// Wait is for non-interactive callers that require a final startup catalog.
func (r *MCPRegistry) Wait() ([]tool.BaseTool, []MCPStatus) {
	for {
		ts, statuses := r.Snapshot()
		pending := false
		for _, st := range statuses {
			pending = pending || st.Connecting
		}
		if !pending {
			return ts, statuses
		}
		select {
		case <-r.ctx.Done():
			r.Close()
			return nil, nil
		case <-r.Changes():
		}
	}
}
