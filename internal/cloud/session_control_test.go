package cloud

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/session"
)

func TestSealedSessionControl(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	client := strings.Repeat("a", 64)
	var calls atomic.Int32
	var inWrite atomic.Bool
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Jcode-Client") != client || r.Header.Get("X-Jcode-Session") != "s1" || strings.Contains(string(data), client) {
			t.Error("bad private header handling")
		}
		switch r.URL.Path {
		case "/api/tasks/s1/control":
			if !strings.Contains(string(data), `"relay":true`) {
				t.Error("expected labelled source")
			}
			_, _ = io.WriteString(w, `{"state":"controller","session_id":"s1","epoch":"sensitive-epoch"}`)
		case "/api/stop":
			if !inWrite.Load() || r.Header.Get("X-Jcode-Epoch") != "sensitive-epoch" {
				t.Error("stop sent without stale-write guard")
			}
			_, _ = io.WriteString(w, `{"status":"stopped"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		calls.Add(1)
	}))
	defer local.Close()
	mock := newMockCloud()
	server := httptest.NewServer(mock.handler())
	defer server.Close()
	cipher := wiringCipher(t)
	conn := withCipher(newTestConnector(t, server.URL, local.URL), cipher)
	conn.cfg.BeginSessionWrite = func(id, who, epoch string) func() {
		if id != "s1" || who != client || epoch != "sensitive-epoch" {
			return nil
		}
		inWrite.Store(true)
		return func() { inWrite.Store(false) }
	}
	run := func(cid, sid, kind string, payload json.RawMessage, ok bool) {
		t.Helper()
		conn.executeAndAck(context.Background(), DeviceCommand{ID: cid, SessionID: sid, Kind: kind, Payload: payload})
		mock.mu.Lock()
		ack, found := mock.acks[cid]
		mock.mu.Unlock()
		raw, err := json.Marshal(ack.Result)
		if !found || err != nil || !IsEnvelope(raw) || (ack.Status == "ok") != ok || strings.Contains(string(raw), "sensitive-epoch") {
			t.Fatalf("bad ack %s %s", cid, ack.Status)
		}
	}
	seal := func(sid, kind, epoch string) json.RawMessage {
		t.Helper()
		payload := mustPayload(t, map[string]any{"action": "join", "control": relayBinding{DeviceID: "dev-1", SessionID: sid, Kind: kind, Client: client, Epoch: epoch}})
		sealed, err := cipher.Seal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	job := seal("s1", "session.control", "")
	run("join", "s1", "session.control", job, true)
	run("plain", "s1", "session.control", json.RawMessage(`{"action":"join"}`), false)
	run("wrong-session", "s2", "session.control", job, false)
	run("wrong-kind", "s1", "chat.stop", job, false)
	run("not-synced", "s3", "session.control", seal("s3", "session.control", ""), false)
	run("stale", "s1", "chat.stop", seal("s1", "chat.stop", "old"), false)
	stop := seal("s1", "chat.stop", "sensitive-epoch")
	run("stop", "s1", "chat.stop", stop, true)
	if inWrite.Load() {
		t.Fatal("write boundary never released")
	}
	replacement, err := NewEnvelopeCipher([]byte(strings.Repeat("x", 32)), cipher.KeyGen()+1)
	if err != nil {
		t.Fatal(err)
	}
	conn.setCipher(replacement)
	run("revoked", "s1", "chat.stop", stop, false)
	if calls.Load() != 2 {
		t.Fatalf("executed %d requests", calls.Load())
	}
}

func TestSessionControlRefreshesIdleIndexAfterRotation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	mock := newMockCloud()
	server := httptest.NewServer(mock.handler())
	defer server.Close()
	conn := withCipher(newTestConnector(t, server.URL, "http://127.0.0.1:1"), wiringCipher(t))
	conn.cfg.IndexPollInterval = 10 * time.Millisecond
	conn.cfg.ListSessionsFn = func() (map[string][]session.SessionMeta, error) {
		return map[string][]session.SessionMeta{"/project": {{UUID: "s1", Project: "/project", Status: "idle", Title: "local-only"}}}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); conn.sessionSyncLoop(ctx, 0) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool {
		mock.mu.Lock()
		defer mock.mu.Unlock()
		return len(mock.sessionReqs) > 0
	}, "idle rekey metadata")
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if len(mock.sessionReqs[0]) != 1 {
		t.Fatal("missing session metadata")
	}
	meta := string(mock.sessionReqs[0][0].Meta)
	if strings.Contains(meta, "local-only") || !strings.Contains(meta, `"key_gen":1`) {
		t.Fatal("expected sealed metadata for the new generation")
	}
}
