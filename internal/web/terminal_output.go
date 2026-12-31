package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const maxTerminalReplay = 256 << 10

// One reader per backend, independent byte positions per WebSocket. The
// notification carries no data, so a slow peer never stalls the process.
type terminalOutput struct {
	once  sync.Once
	mu    sync.Mutex
	next  chan struct{}
	data  []byte
	start int64
	eof   bool
}

func (o *terminalOutput) append(p []byte, done bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.data = append(o.data, p...)
	if n := len(o.data) - maxTerminalReplay; n > 0 {
		o.start += int64(n)
		o.data = o.data[n:]
	}
	if o.next != nil {
		close(o.next)
	}
	o.next = make(chan struct{})
	o.eof = done
}

func (o *terminalOutput) readAt(ctx context.Context, offset int64) ([]byte, int64, bool) {
	for {
		o.mu.Lock()
		end := o.start + int64(len(o.data))
		if offset < o.start || offset > end {
			offset = o.start
		}
		if offset != end || o.eof {
			data := bytes.Clone(o.data[offset-o.start:])
			eof := o.eof
			o.mu.Unlock()
			return data, offset, eof
		}
		if o.next == nil {
			o.next = make(chan struct{})
		}
		wait := o.next
		o.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, offset, true
		}
	}
}

func (p *ptySession) pump() {
	buf := make([]byte, 16<<10)
	for {
		n, err := p.backend.Read(buf)
		p.output.append(buf[:n], err != nil)
		if err != nil {
			return
		}
	}
}

func (p *ptySession) stream(ctx context.Context, conn *websocket.Conn, offset int64, positioned bool) {
	defer func() { _ = conn.Close() }()
	p.output.once.Do(func() { go p.pump() })
	first := true
	for {
		data, start, eof := p.output.readAt(ctx, offset)
		if ctx.Err() != nil {
			return
		}
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if positioned && (first || start != offset) {
			if conn.WriteJSON(map[string]any{"type": "cursor", "offset": start, "gap": start != offset}) != nil {
				return
			}
		}
		first = false
		if len(data) > 0 && conn.WriteMessage(websocket.BinaryMessage, data) != nil {
			return
		}
		if eof {
			_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
			return
		}
		offset = start + int64(len(data))
	}
}

func (s *Server) serveTerminal(w http.ResponseWriter, r *http.Request, p *ptySession) {
	q := r.URL.Query()
	positioned := q.Has("offset")
	var offset int64
	if positioned {
		n, err := strconv.ParseInt(q.Get("offset"), 10, 64)
		if err != nil || n < 0 {
			http.Error(w, "invalid terminal offset", 400)
			return
		}
		offset = n
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	conn.SetReadLimit(1 << 20)
	go p.stream(ctx, conn, offset, positioned)
	var binding struct {
		Type    string `json:"type"`
		Client  string `json:"client"`
		Epoch   string `json:"epoch"`
		Session string `json:"session_id"`
	}
	for {
		kind, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if kind == websocket.TextMessage && positioned {
			var meta struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(msg, &meta) != nil {
				return
			}
			if meta.Type == "control" {
				if json.Unmarshal(msg, &binding) != nil || binding.Session != p.ownerID || binding.Client == "" || binding.Epoch == "" {
					return
				}
				continue
			}
			if meta.Type != "resize" {
				return
			}
		}
		if positioned && binding.Session == "" {
			return
		}
		// Serialize before admission so a second paste cannot extend a blocked
		// writer's deadline. A waiting viewer must prove ownership again.
		p.input.Lock()
		end := s.controls.begin(p.ownerID, binding.Client, binding.Epoch)
		if end == nil {
			p.input.Unlock()
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4003, "session control changed"), time.Now().Add(time.Second))
			return
		}
		if kind == websocket.TextMessage && len(msg) > 0 && msg[0] == '{' {
			s.ptyMgr.handleControlMessage(p, msg)
		} else {
			_, err = p.backend.Write(msg)
		}
		end()
		p.input.Unlock()
		if err != nil {
			return
		}
	}
}
