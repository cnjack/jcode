package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/config"
)

func TestSessionHistoryValidator(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	const id = "switch-history"
	dir, err := config.SessionsDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".json")
	stamp := time.Now().Add(-time.Hour)
	write := func(content string) {
		t.Helper()
		data := []byte(`{"type":"user","content":"` + content + `"}` + "\n")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		// An edit can preserve both the size and the modification time.
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{}
	get := func(tag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+id, nil)
		req.SetPathValue("id", id)
		req.Header.Set("Origin", "tauri://localhost")
		if tag != "" {
			req.Header.Set("If-None-Match", tag)
		}
		rec := httptest.NewRecorder()
		corsMiddleware(http.HandlerFunc(s.handleGetSession)).ServeHTTP(rec, req)
		return rec
	}
	write("alpha")
	first := get("")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || tag == "" || !strings.Contains(first.Body.String(), "alpha") {
		t.Fatalf("first fetch: %d %q %s", first.Code, tag, first.Body)
	}
	if !strings.Contains(first.Header().Get("Cache-Control"), "no-store") || !strings.Contains(first.Header().Get("Access-Control-Expose-Headers"), "ETag") || !strings.Contains(first.Header().Get("Access-Control-Allow-Headers"), "If-None-Match") {
		t.Fatalf("desktop cache headers: %v", first.Header())
	}
	if same := get(tag); same.Code != http.StatusNotModified || same.Body.Len() != 0 || same.Header().Get("ETag") != tag {
		t.Fatalf("unchanged fetch: %d %s", same.Code, same.Body)
	}
	write("bravo")
	updated := get(tag)
	if updated.Code != http.StatusOK || updated.Header().Get("ETag") == tag || !strings.Contains(updated.Body.String(), "bravo") {
		t.Fatalf("rewritten fetch: %d %s", updated.Code, updated.Body)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if deleted := get(updated.Header().Get("ETag")); deleted.Code != http.StatusNotFound {
		t.Fatalf("deleted fetch: %d", deleted.Code)
	}
}

func TestWarmActivationRequiresHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	const id = "switch-live"
	recordActivationSession(t, id, "ssh://alice@warm.example.test:22/work")
	s, _, dials := activationTestServer(t, nil)
	for range 2 {
		if _, err := s.ensureConversation(t.Context(), id, "desktop"); err != nil {
			t.Fatal(err)
		}
	}
	if dials.Load() != 1 {
		t.Fatalf("healthy runtime was rebuilt %d times", dials.Load())
	}
	dir, err := config.SessionsDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, id+".json")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ensureConversation(t.Context(), id, "desktop"); !errors.Is(err, errConversationNotFound) {
		t.Fatalf("live task with missing history: %v", err)
	}
}
