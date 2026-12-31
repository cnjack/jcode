package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/sessionview"
	"github.com/cnjack/jcode/internal/tools"
)

func TestSessionSourcesScopePreviewAndRevocation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	s, a, b := newTaskScopedControlServer(t)
	record := func(project, text string) *session.Recorder {
		r, err := session.NewRecorder(project, "test", "model")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.Close)
		r.RecordUser(text)
		return r
	}
	for _, engine := range []*Engine{a, b} {
		engine.env = tools.NewEnv(engine.pwd, "darwin")
		engine.recorder = record(engine.pwd, "here")
		engine.recorder.SetUUID(engine.taskID)
	}
	peer := record(a.pwd, "prefix😀数据库 END")
	other := record(b.pwd, "private😀数据库 END")
	post := func(id, raw string, status int) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/tasks/"+id+"/sources", strings.NewReader(raw))
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		s.handleSessionSources(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s -> %d %s", id, raw, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	page := post(a.taskID, `{"query":"数据库"}`, 200)
	if !strings.Contains(page, peer.UUID()) || strings.Contains(page, other.UUID()) || strings.Contains(page, "private") {
		t.Fatalf("mixed scopes: %s", page)
	}
	post(a.taskID, `{"project":"elsewhere"}`, 400)
	post(a.taskID, `{}{}`, 400)
	post(a.taskID, `{"query":"bad","cursor":"not-valid"}`, 400)
	req := `{"session":"` + peer.UUID() + `"}`
	deny := post(b.taskID, req, 404)
	if post("missing", req, 404) != deny || post(a.taskID, `{"session":"../x"}`, 404) != deny {
		t.Fatal("revealed source existence")
	}
	var excerpt sessionview.Excerpt
	if err := json.Unmarshal([]byte(post(a.taskID, req, 200)), &excerpt); err != nil {
		t.Fatal(err)
	}
	ref := excerpt.Citation
	ref.Start, ref.End = 6, 10
	payload, err := json.Marshal(map[string]any{"citation": ref})
	if err != nil {
		t.Fatal(err)
	}
	post(b.taskID, string(payload), 404)
	var narrowed sessionview.Excerpt
	if err := json.Unmarshal([]byte(post(a.taskID, string(payload), 200)), &narrowed); err != nil || narrowed.Text != "😀数据库" {
		t.Fatalf("narrowed text = %q, err = %v", narrowed.Text, err)
	}
	pair, err := a.readCitation(t.Context(), a.taskID, ref)
	if err != nil || len(pair) != 2 || pair[0].Role != "assistant" || pair[1].Role != "tool" || pair[0].ToolCalls[0].ID != pair[1].ToolCallID || !strings.Contains(pair[1].Content, "😀数据库") || strings.Contains(pair[1].Content, "prefix") {
		t.Fatalf("invalid citation pair %+v %v", pair, err)
	}
	if _, err = session.UpdateSessionMeta(peer.UUID(), func(m *session.SessionMeta) { m.Archived = true }); err != nil {
		t.Fatal(err)
	}
	post(a.taskID, string(payload), 404)
	if _, err = a.readCitation(t.Context(), a.taskID, ref); err == nil {
		t.Fatal("delivered an archived source")
	}
	if body := post(a.taskID, "{}", 200); strings.Contains(body, peer.UUID()) {
		t.Fatal("archived source listed")
	}
	cfg := a.env.SessionViewSettings()
	cfg.Enabled = false
	a.env.SetSessionViewSettings(cfg)
	post(a.taskID, "{}", 404)
	if s.Engine != a || len(s.tasks) != 2 {
		t.Fatal("history access activated another engine")
	}
}

func TestStopCancelsCitationAdmission(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	s, eng, _ := newTaskScopedControlServer(t)
	pending := s.admitChat(eng)
	if pending == nil {
		t.Fatal("no admission")
	}
	req := httptest.NewRequest(http.MethodPost, "/api/stop?task_id="+eng.taskID, nil)
	w := httptest.NewRecorder()
	s.handleStop(w, req)
	if pending.ctx.Err() == nil || !strings.Contains(w.Body.String(), "stopped") {
		t.Fatal(w.Body.String())
	}
	if _, err := s.submitMessageWithOptions(eng, "cancelled", "", "", eng.taskID, nil, submitMessageOptions{Admission: pending}); err == nil || eng.running.Load() {
		t.Fatal("cancelled turn reached submit")
	}
	next := s.admitChat(eng)
	if next == nil {
		t.Fatal("admission not released")
	}
	pending.releaseIfPending(eng)
	if next.ctx.Err() != nil || eng.runCancel == nil {
		t.Fatal("older cleanup cancelled new turn")
	}
	next.releaseIfPending(eng)
}
