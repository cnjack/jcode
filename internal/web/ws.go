package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/handler"
	"github.com/gorilla/websocket"
)

// WSClient represents a connected WebSocket client.
type WSClient struct {
	conn   *websocket.Conn
	sendCh chan []byte
	mu     sync.Mutex
	sendMu sync.Mutex
	closed bool

	// subMu guards the task subscription set. subAll is true until the client
	// sends its first `subscribe` (so legacy clients that never subscribe keep
	// receiving every task's events). Once subscribed, only the listed task ids
	// (plus global events, TaskID=="") are delivered, preventing a busy task from
	// flooding a client that is only viewing a quiet one.
	subMu  sync.Mutex
	subs   map[string]bool
	subAll bool
}

func newWSClient(conn *websocket.Conn) *WSClient {
	return &WSClient{
		conn:   conn,
		sendCh: make(chan []byte, 256),
		subs:   make(map[string]bool),
		subAll: true,
	}
}

// subscribe replaces the client's subscription set with the given task ids
// (additive across calls). After the first call the client stops receiving
// every task and only gets its subscribed ids + global events.
func (c *WSClient) subscribe(taskIDs []string) {
	c.subMu.Lock()
	defer c.subMu.Unlock()
	c.subAll = false
	for _, id := range taskIDs {
		if id != "" {
			c.subs[id] = true
		}
	}
}

// unsubscribe drops task ids from the client's subscription set.
func (c *WSClient) unsubscribe(taskIDs []string) {
	c.subMu.Lock()
	defer c.subMu.Unlock()
	for _, id := range taskIDs {
		delete(c.subs, id)
	}
}

// wants reports whether this client should receive an event for taskID. Global
// events (empty taskID) always pass.
func (c *WSClient) wants(taskID string) bool {
	if taskID == "" {
		return true
	}
	c.subMu.Lock()
	defer c.subMu.Unlock()
	return c.subAll || c.subs[taskID]
}

func (c *WSClient) writePump() {
	defer func() { _ = c.conn.Close() }()
	for msg := range c.sendCh {
		c.mu.Lock()
		err := c.conn.WriteMessage(websocket.TextMessage, msg)
		c.mu.Unlock()
		if err != nil {
			return
		}
	}
}

func (c *WSClient) send(data []byte) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.closed {
		return
	}
	select {
	case c.sendCh <- data:
	default:
		// A silent drop could hide the last approval or completion forever.
		// Let a slow subscriber recover through the bounded resume path.
		if c.conn != nil {
			_ = c.conn.Close()
		}
	}
}

func (c *WSClient) close() {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if !c.closed {
		c.closed = true
		close(c.sendCh)
	}
}

// WSBroker manages WebSocket client connections and broadcasts events.
type WSBroker struct {
	mu        sync.RWMutex
	clients   map[uint64]*WSClient
	histories map[string]*eventHistory
	nextID    atomic.Uint64
	closed    atomic.Bool
}

// NewWSBroker creates a new WebSocket broker.
func NewWSBroker() *WSBroker {
	return &WSBroker{
		clients: make(map[uint64]*WSClient),
	}
}

// Register adds a new WebSocket client and returns an ID + unsubscribe func.
func (b *WSBroker) Register(conn *websocket.Conn) (uint64, *WSClient, func()) {
	return b.register(conn, nil)
}
func (b *WSBroker) register(conn *websocket.Conn, q url.Values) (uint64, *WSClient, func()) {
	id := b.nextID.Add(1)
	client := newWSClient(conn)

	b.mu.Lock()
	if b.closed.Load() {
		client.close()
	} else {
		b.replay(client, q)
		b.clients[id] = client
	}
	b.mu.Unlock()

	return id, client, func() {
		b.mu.Lock()
		delete(b.clients, id)
		b.mu.Unlock()
		client.close()
	}
}

// Broadcast sends an event to all connected WebSocket clients.
func (b *WSBroker) Broadcast(event WSEvent) {
	if b.closed.Load() {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() {
		return
	}
	var data []byte
	var err error
	if event.TaskID == "" {
		data, err = json.Marshal(event)
	} else {
		data, err = b.history(event.TaskID).encode(event)
	}
	if err != nil {
		config.Logger().Printf("[ws] marshal error: %v", err)
		return
	}
	for _, client := range b.clients {
		if !client.wants(event.TaskID) {
			continue
		}
		client.send(data)
	}
}

// Close shuts down the broker.
func (b *WSBroker) Close() {
	b.closed.Store(true)
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, client := range b.clients {
		client.close()
		delete(b.clients, id)
	}
}

// ClientCount returns the number of connected clients.
func (b *WSBroker) ClientCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.clients)
}

// WSEvent is a WebSocket message envelope.
type WSEvent struct {
	Seq    uint64 `json:"seq,omitempty"`
	Stream string `json:"stream,omitempty"`
	Type   string `json:"type"`
	// TaskID tags the event with the task (engine) it came from so the client can
	// route it to the right task view, and so the broker can deliver it only to
	// clients subscribed to that task. Empty for global/server-wide events
	// (mcp_changed, model_changed, pong, …), which every client receives.
	TaskID string `json:"task_id,omitempty"`
	Data   any    `json:"data,omitempty"`
}

// WSIncoming represents a message from the client over WebSocket.
type WSIncoming struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

// --- WebSocket handler ---

// CheckOrigin rejects cross-origin WebSocket handshakes from untrusted web
// pages (see isAllowedWebOrigin); without this any website could open a socket
// to the loopback server and read the agent's live event stream.
var wsUpgrader = websocket.Upgrader{
	CheckOrigin: isAllowedWebOrigin,
	// Advertise the auth subprotocol so gorilla echoes it back on the handshake
	// response; browsers send ["jcode-auth", "<token>"] and expect the server to
	// confirm a subprotocol, otherwise some reject the connection. The token (the
	// second value) is never echoed.
	Subprotocols: []string{wsAuthSubprotocol},
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		config.Logger().Printf("[ws] upgrade error: %v", err)
		return
	}

	id, client, unsub := s.wsBroker.register(conn, r.URL.Query())
	config.Logger().Printf("[ws] client %d connected", id)

	// Write pump: send events to client.
	go client.writePump()

	// Read pump: handle incoming messages.
	defer func() {
		unsub()
		_ = conn.Close()
		config.Logger().Printf("[ws] client %d disconnected", id)
	}()

	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var incoming WSIncoming
		if err := json.Unmarshal(msg, &incoming); err != nil {
			continue
		}
		s.handleWSMessage(client, incoming)
	}
}

func (s *Server) handleWSMessage(client *WSClient, msg WSIncoming) {
	switch msg.Type {
	case "ping":
		// Unicast the pong to the pinging client (broadcasting it woke every
		// client unnecessarily).
		if data, err := json.Marshal(WSEvent{Type: "pong"}); err == nil {
			client.send(data)
		}
	case "subscribe":
		var data struct {
			TaskIDs []string `json:"task_ids"`
		}
		if json.Unmarshal(msg.Data, &data) == nil {
			client.subscribe(data.TaskIDs)
		}
	case "unsubscribe":
		var data struct {
			TaskIDs []string `json:"task_ids"`
		}
		if json.Unmarshal(msg.Data, &data) == nil {
			client.unsubscribe(data.TaskIDs)
		}
	case "approval":
		var data struct {
			ID         string `json:"id"`
			TaskID     string `json:"task_id"`
			Approved   bool   `json:"approved"`
			ApproveAll bool   `json:"approve_all"`
			OptionID   string `json:"option_id"`
		}
		if err := json.Unmarshal(msg.Data, &data); err != nil {
			return
		}
		// Empty task_id → active task (legacy); non-empty unknown → drop (ids are
		// handler-local and could collide with another task's).
		reng := s.resolveEngine(data.TaskID)
		if reng == nil || reng.handler == nil {
			return
		}
		// This compatibility frame has no client or epoch. Current clients
		// use the authenticated HTTP completion endpoint.
		end := s.controls.begin(reng.taskID, "", "")
		if end == nil {
			return
		}
		defer end()
		approved, approveAll := data.Approved, data.ApproveAll
		var resolveErr error
		if data.OptionID != "" {
			response, err := reng.handler.ResolveApprovalOption(data.ID, data.OptionID)
			resolveErr = err
			approved = response.Approved
			approveAll = response.Approved && response.Mode == handler.ModeAuto
		} else {
			resolveErr = reng.handler.ResolveApproval(data.ID, data.Approved, data.ApproveAll)
		}
		if resolveErr != nil {
			config.Logger().Printf("[ws] resolve approval failed for id=%q: %v", data.ID, resolveErr)
			return
		}
		// Same mode-sync as the POST path: an "allow all" over WS must also
		// update the selector pill the user is looking at.
		if err := s.syncModeAfterApproval(reng, approved, approveAll); err != nil {
			config.Logger().Printf("[ws] approval mode promotion was not persisted")
		}
	}
}
