package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cnjack/jcode/internal/config"
)

func TestReceiptConcurrentRestartAndRewind(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	first, _ := NewRecorder(t.TempDir(), "p", "m")
	second, _ := NewRecorder(first.Project(), "p", "m")
	id := first.UUID()
	second.SetUUID(id)
	first.RecordUser("earlier " + strings.Repeat("b", 120000))
	receipt := MessageReceipt{Key: "opaque-key", Digest: "message-digest", Steered: true}
	results := make(chan error, 12)
	for i := range cap(results) {
		rec := []*Recorder{first, second}[i%2]
		go func() {
			results <- rec.RecordUserOnce(receipt, "private-message", EntryImage{MimeType: "image/png", Data: strings.Repeat("a", 150000)})
		}()
	}
	successes := 0
	for range cap(results) {
		if err := <-results; err == nil {
			successes++
		} else if !errors.Is(err, ErrMessageAccepted) {
			t.Fatal(err)
		}
	}
	if successes != 1 {
		t.Fatalf("got %d successful sends", successes)
	}
	first.Close()
	second.Close()
	rec, _ := NewRecorder(first.Project(), "p", "m")
	rec.SetUUID(id)
	defer rec.Close()
	if err := rec.RecordUserOnce(MessageReceipt{Key: receipt.Key, Digest: "changed"}, "changed"); !errors.Is(err, ErrMessageMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	check := func() {
		t.Helper()
		got, err := LookupMessageReceipt(id, receipt.Key)
		if err != nil || got == nil || *got != receipt {
			t.Fatalf("lost receipt: %+v %v", got, err)
		}
		if err := rec.RecordUserOnce(receipt, "private-message"); !errors.Is(err, ErrMessageAccepted) {
			t.Fatalf("retry: %v", err)
		}
	}
	check()
	if err := rec.TruncateAtUserMessage(1); err != nil {
		t.Fatal(err)
	}
	check()
	dir, _ := config.SessionsDir()
	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil || strings.Contains(string(raw), "private-message") || strings.Contains(string(raw), "image/png") {
		t.Fatalf("rewound content retained or unreadable: %v", err)
	}
}

func TestReceiptUncertainJournalFailsClosed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	rec, _ := NewRecorder(t.TempDir(), "p", "m")
	defer rec.Close()
	rec.RecordUser("start")
	if _, err := rec.file.WriteString(`{"type":"tool_call","content":"unfinished`); err != nil {
		t.Fatal(err)
	}
	if err := rec.RecordUserOnce(MessageReceipt{Key: "key", Digest: "d"}, "hello"); err == nil {
		t.Fatal("must not concatenate a new row to a torn write")
	}
	if _, err := LookupMessageReceipt("../other", "key"); err == nil {
		t.Fatal("accepted invalid session")
	}
}

func TestReceiptSyncFailureCanRetry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	rec, _ := NewRecorder(t.TempDir(), "p", "m")
	defer rec.Close()
	if err := rec.ensureFile(); err != nil {
		t.Fatal(err)
	}
	rec.pendingSystemPrompt = "instruction"
	disk := errors.New("sync failure")
	row := []byte(`{"receipt":{"key":"msg","digest":"hash"},"type":"user","content":"first"}`)
	if err := rec.writeReceiptLocked(row, "", func() error { return disk }); !errors.Is(err, disk) {
		t.Fatalf("bad sync result %v", err)
	}
	if r, err := LookupMessageReceipt(rec.UUID(), "msg"); r != nil || err != nil {
		t.Fatalf("false receipt %+v %v", r, err)
	}
	if err := rec.RecordUserOnce(MessageReceipt{Key: "msg", Digest: "hash"}, "first"); err != nil {
		t.Fatal(err)
	}
	entries, err := LoadSession(rec.UUID())
	if err != nil || len(entries) != 3 || entries[1].Content != "instruction" || entries[2].Content != "first" {
		t.Fatalf("failed rollback: %#v %v", entries, err)
	}
}
