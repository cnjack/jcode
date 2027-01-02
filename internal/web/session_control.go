package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/tools"
)

// A tab has a private, high-entropy client value in addition to the web
// principal. Only the holder of that value and the current epoch may write.
// The client value never goes into a response, broadcast or command log.
const (
	leaseDuration   = 90 * time.Second
	requestDuration = time.Minute
	clientHeader    = "X-Jcode-Client"
	epochHeader     = "X-Jcode-Epoch"
	sessionHeader   = "X-Jcode-Session"
)

type controlBook struct {
	mu      sync.Mutex
	entries map[string]*sessionLease
	now     func() time.Time
}

type sessionLease struct {
	owner, label, epoch string
	until               time.Time
	pending             *controlRequest
	denied              string
	writers             int
	relay               bool
}

type controlRequest struct {
	client, label, id string
	relay             bool
	until             time.Time
}

type controlAction struct {
	Action    string `json:"action"`
	RequestID string `json:"request_id,omitempty"`
	Relay     bool   `json:"relay,omitempty"`
}

type controlView struct {
	Session      string `json:"session_id"`
	State        string `json:"state"`
	Epoch        string `json:"epoch"`
	Owner        string `json:"owner"`
	Expires      int64  `json:"expires_at"`
	ServerTime   int64  `json:"server_time"`
	CanResume    bool   `json:"can_resume,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	Requester    string `json:"requester,omitempty"`
	RequestUntil int64  `json:"request_until,omitempty"`
	Host         string `json:"host,omitempty"`
	Directory    string `json:"directory,omitempty"`
}

func (b *controlBook) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

func (b *controlBook) entry(sid string) *sessionLease {
	if b.entries == nil {
		b.entries = make(map[string]*sessionLease)
	}
	if b.entries[sid] == nil {
		b.entries[sid] = &sessionLease{}
	}
	return b.entries[sid]
}

func controlLabel(relay bool) string {
	label := "web"
	if relay {
		label = "relay"
	}
	return label + "-" + rand.Text()[:5]
}

var (
	errControlChanged = errors.New("session control changed, refresh the session")
	errControlBusy    = errors.New("a session action is still in progress, try again after it finishes")
)

func (l *sessionLease) assign(client, label string, relay bool, now time.Time) {
	l.owner, l.label, l.epoch, l.relay = client, label, rand.Text(), relay
	l.until = now.Add(leaseDuration)
	l.denied, l.pending = "", nil
}

// expireRelay removes only remote ownership and incoming remote requests.
// Called after the last approved pairing is gone. Keep the epoch for explicit
// local recovery and leave in-flight writers to finish with their usual guard.
func (b *controlBook) expireRelay() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	var changed []string
	for sid, l := range b.entries {
		switch {
		case l.relay && now.Before(l.until):
			l.until = now
			l.pending = nil
		case l.pending != nil && l.pending.relay:
			l.pending = nil
		default:
			continue
		}
		changed = append(changed, sid)
	}
	return changed
}

// change serializes decisions with entry into and exit from writes. No I/O
// holds the book mutex. A live turn keeps running across a handoff.
func (b *controlBook) change(sid, client, epoch string, cmd controlAction) (controlView, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var view controlView
	if raw, err := hex.DecodeString(client); err != nil || len(raw) != 32 || sid == "" {
		return view, false, errControlChanged
	}
	now := b.clock()
	l := b.entries[sid]
	if l == nil || l.owner == "" {
		if cmd.Action != "join" || epoch != "" {
			return view, false, errControlChanged
		}
		if l != nil && l.writers > 0 {
			return view, false, errControlBusy
		}
		l = b.entry(sid)
	}
	if l.pending != nil && !now.Before(l.pending.until) {
		l.pending = nil
	}
	live := now.Before(l.until)
	mine := client == l.owner
	current := epoch == l.epoch && live
	changed := false
	switch cmd.Action {
	case "join":
		if l.owner == "" {
			l.assign(client, controlLabel(cmd.Relay), cmd.Relay, now)
			changed = true
		}
	case "status":
	case "renew":
		if !current || !mine {
			return view, false, errControlChanged
		}
		l.until = now.Add(leaseDuration)
	case "request":
		if !current || mine || l.pending != nil {
			return view, false, errControlChanged
		}
		l.pending = &controlRequest{client: client, relay: cmd.Relay, label: controlLabel(cmd.Relay), id: rand.Text(), until: now.Add(requestDuration)}
		l.denied = ""
		changed = true
	case "allow", "deny":
		p := l.pending
		if !current || !mine || p == nil || p.id != cmd.RequestID {
			return view, false, errControlChanged
		}
		if cmd.Action == "allow" {
			if l.writers > 0 {
				return view, false, errControlBusy
			}
			l.assign(p.client, p.label, p.relay, now)
		} else {
			l.denied, l.pending = p.client, nil
		}
		changed = true
	case "recover":
		if live || epoch != l.epoch {
			return view, false, errControlChanged
		}
		if l.writers > 0 {
			return view, false, errControlBusy
		}
		l.assign(client, controlLabel(cmd.Relay), cmd.Relay, now)
		changed = true
	default:
		return view, false, errControlChanged
	}
	view = controlView{Session: sid, State: "observer", Epoch: l.epoch, Owner: l.label, Expires: l.until.UnixMilli(), ServerTime: now.UnixMilli()}
	switch {
	case !now.Before(l.until):
		view.State = "expired"
		// Only the previous local window can resume without a user decision.
		// Reading this hint grants nothing. Recovery still checks the epoch
		// and excludes writers under the same lock as an explicit takeover.
		view.CanResume = client == l.owner && !l.relay && !cmd.Relay && l.writers == 0 && l.pending == nil
	case client == l.owner:
		view.State = "controller"
		if p := l.pending; p != nil {
			view.Requester = p.label
			view.RequestID = p.id
			view.RequestUntil = p.until.UnixMilli()
		}
	case l.pending != nil:
		view.RequestUntil = l.pending.until.UnixMilli()
		if client == l.pending.client {
			view.State = "waiting"
		} else {
			view.State = "occupied"
		}
	case l.denied == client:
		view.State = "denied"
	}
	return view, changed, nil
}

// begin permits unversioned writes only before any client adopts control.
// Track even that compatibility path so the first join cannot race a write.
func (b *controlBook) begin(sid, client, epoch string) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.entries[sid]
	if l == nil || l.owner == "" {
		if client != "" || epoch != "" {
			return nil
		}
		l = b.entry(sid)
	} else if l.owner != client || l.epoch != epoch || !b.clock().Before(l.until) {
		return nil
	}
	l.writers++
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		l.writers--
		if l.writers == 0 && l.owner == "" {
			delete(b.entries, sid)
		}
	}
}

func controlConflict(w http.ResponseWriter, err error) {
	code := "control_changed"
	if errors.Is(err, errControlBusy) {
		code = "control_busy"
	}
	writeJSON(w, http.StatusConflict, map[string]string{"code": code, "error": err.Error()})
}

// BeginRelayWrite keeps the entire multistep relay operation inside the
// same handoff boundary as its individual loopback HTTP calls.
func (s *Server) BeginRelayWrite(id, client, epoch string) func() {
	return s.controls.begin(id, client, epoch)
}

func (s *Server) sessionWrite(w http.ResponseWriter, r *http.Request, sid string) func() {
	client, epoch, id := r.Header.Get(clientHeader), r.Header.Get(epochHeader), r.Header.Get(sessionHeader)
	if (id == "" && client == "" && epoch == "") || (id == sid && client != "" && epoch != "") {
		if end := s.controls.begin(sid, client, epoch); end != nil {
			return end
		}
	}
	controlConflict(w, errControlChanged)
	return nil
}

func (s *Server) engineWrite(w http.ResponseWriter, r *http.Request, eng *Engine) func() {
	if eng == nil {
		return func() {}
	} // retain handler-specific not-found responses
	return s.sessionWrite(w, r, eng.taskID)
}

func (s *Server) guardedTask(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		end := s.sessionWrite(w, r, r.PathValue("id"))
		if end == nil {
			return
		}
		defer end()
		next(w, r)
	}
}

func (s *Server) handleSessionControl(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sid := r.PathValue("id")
	eng := s.resolveEngine(sid)
	if eng == nil || eng.taskID != sid {
		if session.ValidateSessionID(sid) != nil {
			writeJSON(w, 404, map[string]string{"error": "session unavailable"})
			return
		}
		if meta, err := session.FindSessionMeta(sid); err != nil || meta == nil {
			writeJSON(w, 404, map[string]string{"error": "session unavailable"})
			return
		}
	}
	var cmd controlAction
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if dec.Decode(&cmd) != nil || dec.Decode(new(any)) != io.EOF || sid == "" || r.Header.Get(sessionHeader) != sid {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session control request"})
		return
	}
	view, changed, err := s.controls.change(sid, r.Header.Get(clientHeader), r.Header.Get(epochHeader), cmd)
	if err != nil {
		controlConflict(w, err)
		return
	}
	if changed && s.wsBroker != nil {
		s.wsBroker.Broadcast(WSEvent{Type: "control_changed", TaskID: sid})
	}
	view.Host, _ = os.Hostname()
	if eng != nil {
		view.Directory = eng.pwd
		if eng.env != nil && eng.env.IsRemote() {
			if remote, ok := eng.env.Exec.(tools.RemoteExecutor); ok {
				view.Host = remote.ProjectLabel("")
			}
		}
	}
	writeJSON(w, http.StatusOK, view)
}

// Switching projects must not kill a terminal still in use by a separate
// controller. A managed session closes its terminals on explicit kill or teardown.
func (s *Server) closeLegacyTerminals(id string) {
	if end := s.controls.begin(id, "", ""); end != nil {
		defer end()
		s.ptyMgr.closeForTask(id)
	}
}
