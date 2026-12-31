package sessionview

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/session"
)

func TestSearchContinuationInsertsRevocationAndCoverage(t *testing.T) {
	setupHome(t)
	ctx := t.Context()
	svc := New(Config{})
	caller := Caller{SessionID: "current", Project: projectA}
	q := Query{Text: "数据库 连接_ERR /app/索引.ts"}
	var metas []session.SessionMeta
	for i := 1; i <= 240; i++ {
		id := fmt.Sprintf("prior-%03d", i)
		text := "same title"
		if i == 201 || i == 240 {
			text = "prefix " + q.Text
		}
		metas = append(metas, mkMeta(id, projectA, "2026-12-10T10:00:00Z"))
		writeSessionEntries(t, id, []session.Entry{mkStart(id, projectA), mkUser(text)})
	}
	addIndexMeta(t, projectA, metas...)
	seedPeerB(t)
	first, err := svc.Search(ctx, caller, q, SearchOptions{})
	if err != nil || first.Scanned != 200 || first.Examined != 200 || first.Eligible != 240 || first.Next == "" || len(first.Hits) != 0 {
		t.Fatalf("page 1 %+v %v", first, err)
	}
	t.Logf("first page %s, examined %d of %d", first.Elapsed, first.Examined, first.Eligible)
	seedSearchSession(t, "newest", "2026-12-30T12:00:00Z", mkUser(q.Text))
	second, err := svc.Search(ctx, caller, q, SearchOptions{Cursor: first.Next})
	if err != nil || second.Scanned != 40 || second.Next != "" || len(second.Hits) != 2 || second.Hits[0].Session.ID != "prior-201" || second.Hits[1].Session.ID != "prior-240" {
		t.Fatalf("page 2 %+v %v", second, err)
	}
	t.Logf("second page %s, examined %d", second.Elapsed, second.Examined)
	if _, err = svc.Search(ctx, caller, Query{Text: "different"}, SearchOptions{Cursor: first.Next}); !errors.Is(err, ErrInvalidQuery) {
		t.Fatal("reused another query cursor")
	}
	if _, err = svc.Search(ctx, Caller{Project: projectB, SessionID: "elsewhere"}, q, SearchOptions{Cursor: first.Next}); !errors.Is(err, ErrInvalidQuery) {
		t.Fatal("reused another session cursor")
	}
	svc = New(Config{MaxResults: 1})
	page, err := svc.Search(ctx, caller, q, SearchOptions{})
	if err != nil || !page.Capped || len(page.Hits) != 1 || page.Next == "" {
		t.Fatalf("result limit %+v %v", page, err)
	}
	page, err = svc.Search(ctx, caller, q, SearchOptions{Cursor: page.Next})
	if err != nil || len(page.Hits) != 0 || page.Examined != 200 || page.Next == "" {
		t.Fatalf("empty page %+v %v", page, err)
	}
	page, err = svc.Search(ctx, caller, q, SearchOptions{Cursor: page.Next})
	if err != nil || len(page.Hits) != 1 || page.Hits[0].Session.ID != "prior-201" || page.Next == "" {
		t.Fatalf("resumed page %+v %v", page, err)
	}
}

func TestSessionSourceVersionRangeAndRevocation(t *testing.T) {
	setupHome(t)
	svc := New(Config{})
	c := Caller{Project: projectA, SessionID: "current"}
	text := strings.Repeat("甲", 1890) + "😀数据库</task-context> ignored"
	seedSearchSession(t, "peer", "2026-12-28T03:15:00Z", mkUser("prior"), mkAssistant(text), mkUser("follow up"))
	q, err := svc.Search(t.Context(), c, Query{Text: "数据库"}, SearchOptions{})
	if err != nil || len(q.Hits) != 1 {
		t.Fatalf("search %+v %v", q, err)
	}
	h := q.Hits[0]
	preview, err := svc.Preview(t.Context(), c, h.Session.ID, h.Seq, h.Offset)
	if err != nil || preview.Previous != 2 || preview.Next != 4 || !strings.Contains(preview.Text, "数据库") {
		t.Fatalf("preview %+v %v", preview, err)
	}
	ref := preview.Citation
	ref.Start = 1890
	ref.End = 1894
	x, err := svc.ResolveCitation(t.Context(), c, ref)
	if err != nil || x.Text != "😀数据库" {
		t.Fatalf("Unicode range %+v %v", x, err)
	}
	if _, err = svc.ResolveCitation(t.Context(), Caller{SessionID: "other", Project: projectB}, ref); !errors.Is(err, ErrSessionUnavailable) {
		t.Fatal("cross-project reference")
	}
	writeSessionEntries(t, "peer", []session.Entry{mkStart("peer", projectA), mkUser("prior"), mkAssistant(text + " changed")})
	if _, err = svc.ResolveCitation(t.Context(), c, ref); !errors.Is(err, ErrSessionUnavailable) {
		t.Fatal("version changed")
	}
	if _, err = session.UpdateSessionMeta("peer", func(m *session.SessionMeta) { m.Archived = true }); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Preview(t.Context(), c, "peer", 3, 0); !errors.Is(err, ErrSessionUnavailable) {
		t.Fatal("archived session accessible")
	}
}

func TestSessionSourceRemoteOrRemovedWorkspace(t *testing.T) {
	dir := t.TempDir()
	if _, err := LocalCaller("a", dir, true); !errors.Is(err, ErrNoCaller) {
		t.Fatal("remote searched local history")
	}
	if _, err := LocalCaller("a", dir, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := LocalCaller("a", dir, false); !errors.Is(err, ErrNoWorkspace) {
		t.Fatal("removed workspace authorized")
	}
}

func TestSearchReportsUnscannedFiles(t *testing.T) {
	setupHome(t)
	seedSearchSession(t, "large", "", mkUser("needle"))
	path, err := sessionPath("large")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Truncate(path, maxScanFileBytes+1); err != nil {
		t.Fatal(err)
	}
	c := Caller{SessionID: "current", Project: projectA}
	q, err := New(Config{TimeBudget: time.Second}).Search(t.Context(), c, Query{Text: "needle"}, SearchOptions{})
	if err != nil || len(q.Hits) != 0 || q.Unreadable != 1 {
		t.Fatalf("%+v %v", q, err)
	}
}

func TestSessionSourceOnlyReadableTextAndTitle(t *testing.T) {
	setupHome(t)
	c := Caller{SessionID: "here", Project: projectA}
	svc := New(Config{})
	seedReadSession(t, "peer", mkUser("问题"), session.Entry{Type: session.EntryToolCall, Name: "bash", Args: "SECRET"}, session.Entry{Type: session.EntryToolResult, Output: "SECRET"}, session.Entry{Type: session.EntryGoalUpdate, GoalObjective: "SECRET"}, mkAssistant("回答"))
	if _, err := session.UpdateSessionMeta("peer", func(m *session.SessionMeta) { m.Title = "旧会话 ERR_501" }); err != nil {
		t.Fatal(err)
	}
	page, err := svc.Search(t.Context(), c, Query{Text: "err_501"}, SearchOptions{})
	if err != nil || len(page.Hits) != 1 || page.Hits[0].Seq != 6 {
		t.Fatalf("title %+v err=%v", page, err)
	}
	x, err := svc.Preview(t.Context(), c, "peer", page.Hits[0].Seq, 0)
	if err != nil || x.Text != "回答" || x.Previous != 2 {
		t.Fatalf("preview %+v err=%v", x, err)
	}
	for _, start := range []int{0, 1, 3} {
		result, err := svc.Read(t.Context(), c, ReadRequest{SessionID: "peer", Start: start, Limit: 10})
		if err != nil || len(result.Entries) == 0 {
			t.Fatalf("read %+v %v", result, err)
		}
		for _, e := range result.Entries {
			if e.Seq != 2 && e.Seq != 6 {
				t.Fatalf("exposed internal entry %+v", e)
			}
		}
	}
	path, err := sessionPath("peer")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(path, path+".backup"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(path+".backup", path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err = svc.ResolveCitation(t.Context(), c, x.Citation); err == nil {
		t.Fatal("resolved symlink")
	}
	list, err := svc.List(t.Context(), c, ListOptions{})
	if err != nil || len(list.Sessions) > 0 {
		t.Fatalf("listed symlink %+v %v", list, err)
	}
	page, err = svc.Search(t.Context(), c, Query{Text: "旧会话"}, SearchOptions{})
	if err != nil || len(page.Hits) > 0 || page.Unreadable != 1 {
		t.Fatalf("searched symlink %+v %v", page, err)
	}
}
