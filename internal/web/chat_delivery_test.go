package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cnjack/jcode/internal/session"
)

func TestDeliveryReceiptScopeAndBusy(t *testing.T) {
	s := stubFactoryServer(t)
	s.requireAuth = true
	s.authToken = "principal-one"
	scope, err := s.deliveryScope()
	if err != nil || scope == "" || strings.Contains(scope, s.authToken) {
		t.Fatalf("invalid scope: %v", err)
	}
	eng, err := s.buildLocalEngine("task-receipt", t.TempDir(), "build")
	if err != nil {
		t.Fatal(err)
	}
	s.setActiveEngine(eng)
	defer eng.recorder.Close()
	eng.running.Store(true)
	req := chatRequest{SessionID: eng.taskID, Message: "hello", MessageID: "send-1", Scope: scope, Mode: "build"}
	post := func(status int, match string) {
		t.Helper()
		data, _ := json.Marshal(req)
		w := httptest.NewRecorder()
		s.handleChat(w, httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader(data)))
		if w.Code != status || !strings.Contains(w.Body.String(), match) {
			t.Fatalf("chat %d %s, want %d %q", w.Code, w.Body, status, match)
		}
	}
	query := func(status string, ready bool) {
		t.Helper()
		w := httptest.NewRecorder()
		s.handleMessageReceipt(w, httptest.NewRequest(http.MethodGet, "/api/chat/receipt?session_id="+eng.taskID+"&message_id="+req.MessageID, nil))
		var row struct {
			Scope, Status string
			Ready         bool
		}
		if err := json.Unmarshal(w.Body.Bytes(), &row); err != nil || w.Code != 200 || row.Status != status || row.Ready != ready || strings.Contains(w.Body.String(), "hello") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("lookup: %s %v", w.Body, err)
		}
	}
	post(409, "busy")
	req.Files = []string{"file-does-not-exist"}
	post(409, "attachment_missing")
	req.Files = nil
	query("missing", false)
	req.Steer = true
	post(409, "next_turn")
	req.Steer = false
	r, ok := s.checkDelivery(httptest.NewRecorder(), &req)
	if !ok || r == nil {
		t.Fatal("expected initial receipt")
	}
	if err := eng.recorder.RecordUserOnce(*r, req.Message); err != nil {
		t.Fatal(err)
	}
	post(202, "received")
	query("received", false)
	req.Message = "different"
	post(409, "message_mismatch")
	req.Message = "hello"
	req.Images = []chatImage{{MimeType: "image/png", Data: "abc"}}
	post(409, "message_mismatch")
	req.Images = nil
	s = &Server{Engine: &Engine{}, requireAuth: true, authToken: "principal-one"}
	post(202, "received")
	query("received", true)
	s.authToken = "principal-two"
	post(409, "scope_changed")
	query("missing", true)
	req.MessageID = "../bad"
	post(400, "invalid")
	req.MessageID = "new"
	req.Scope, _ = s.deliveryScope()
	req.SessionID = "missing-session"
	post(409, "unavailable")
}

func TestDeliveryPreservesLegacyClients(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := &Server{}
	if r, ok := s.checkDelivery(httptest.NewRecorder(), &chatRequest{Message: "hello"}); r != nil || !ok {
		t.Fatal("legacy request rejected")
	}
	if r, ok := s.checkDelivery(httptest.NewRecorder(), &chatRequest{Message: "hello", Scope: "invalid"}); r != nil || ok {
		t.Fatal("partial identity accepted")
	}
	rec, _ := session.NewRecorder(t.TempDir(), "p", "m")
	defer rec.Close()
	rec.RecordUser("legacy")
	if !rec.HasRecording() {
		t.Fatal("legacy append lost")
	}
}

func TestDeliveryIdentityConcurrentPublish(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	results := make(chan string, 16)
	for range cap(results) {
		go func() {
			s := &Server{}
			identity, err := s.deliveryScope()
			if err != nil {
				t.Errorf("new identity: %v", err)
			}
			results <- identity
		}()
	}
	first := <-results
	for range cap(results) - 1 {
		if got := <-results; got == "" || got != first {
			t.Fatalf("inconsistent identity %q", got)
		}
	}
}

func TestDeliveryCannotReviveDeletedActiveSession(t *testing.T) {
	s := stubFactoryServer(t)
	scope, err := s.deliveryScope()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := s.buildLocalEngine("task-deleted", t.TempDir(), "build")
	if err != nil {
		t.Fatal(err)
	}
	s.setActiveEngine(eng)
	eng.recorder.RecordUser("before")
	id := eng.taskID
	req := httptest.NewRequest(http.MethodDelete, "/api/sessions/"+id, nil)
	req.SetPathValue("id", id)
	w := httptest.NewRecorder()
	s.handleDeleteSession(w, req)
	if w.Code != 200 {
		t.Fatalf("delete: %s", w.Body)
	}
	data, _ := json.Marshal(chatRequest{SessionID: id, Scope: scope, MessageID: "late", Message: "do not revive"})
	w = httptest.NewRecorder()
	s.handleChat(w, httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader(data)))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "unavailable") || eng.running.Load() {
		t.Fatalf("resurrected: %d %s", w.Code, w.Body)
	}
}
