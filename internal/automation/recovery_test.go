package automation

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/flow"
)

// The child holds the same advisory lock as Advance. Kill it at a known
// boundary instead of introducing failpoints or sleeps into production code.
func TestGateCrashWorker(t *testing.T) {
	dir := os.Getenv("JCODE_TEST_CRASH_DIR")
	if dir == "" {
		t.Skip("child process only")
	}
	s, err := NewStoreDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := os.Getenv("JCODE_TEST_RUN")
	release, err := lockRun(s, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, c, err := snapshot(s, id)
	if err != nil {
		t.Fatal(err)
	}
	stop := func(at string) {
		if os.Getenv("JCODE_TEST_STOP") != at {
			return
		}
		if err := os.WriteFile(filepath.Join(dir, "ready"), []byte(at), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
	}
	stop("ready")
	if err := recordIntent(s, id, c); err != nil {
		t.Fatal(err)
	}
	stop("intent")
	r := Receiver{URL: os.Getenv("JCODE_TEST_ENDPOINT")}
	status := r.deliver(t.Context(), c, false)
	if status != "completed" {
		t.Fatal(status)
	}
	stop("received")
	if err := recordReceipt(s, id, c, status); err != nil {
		t.Fatal(err)
	}
	stop("stored")
}

func TestGateCrashBoundaries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	for _, at := range []string{"ready", "intent", "received", "stored"} {
		t.Run(at, func(t *testing.T) {
			var posts, queries atomic.Int32
			var submitted atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var id string
				if r.Method == http.MethodPost {
					posts.Add(1)
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						return
					}
					id = body["request_id"]
					submitted.Store(id)
				} else {
					queries.Add(1)
					id = r.URL.Path[1:]
					if id != submitted.Load() {
						t.Error("wrong request id")
					}
				}
				if err := json.NewEncoder(w).Encode(map[string]string{"request_id": id, "status": "completed"}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			s, err := NewStoreDir(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			a, err := s.Create(Automation{Name: "guard", Prompt: "test", Trigger: Trigger{Type: TriggerManual}, ProjectPath: t.TempDir(), Wait: flow.WaitSpec{Kind: "approval", Receiver: "service"}})
			if err != nil {
				t.Fatal(err)
			}
			runner := &gateRunner{identity: "id", receiver: Receiver{URL: server.URL}}
			if _, err := ExecuteRun(t.Context(), s, runner, a, KindManual); err != nil {
				t.Fatal(err)
			}
			c := s.State(a.ID).Checkpoint
			if err := Decide(t.Context(), s, runner, a.ID, Decision{RunID: c.RunID, WaitID: c.WaitID, Action: "approve"}); err != nil {
				t.Fatal(err)
			}
			proc := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestGateCrashWorker$")
			proc.Env = append(os.Environ(), "JCODE_TEST_CRASH_DIR="+s.dir, "JCODE_TEST_RUN="+a.ID, "JCODE_TEST_STOP="+at, "JCODE_TEST_ENDPOINT="+server.URL)
			if err := proc.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if proc.ProcessState == nil {
					_ = proc.Process.Kill()
					_ = proc.Wait()
				}
			}()
			for deadline := time.Now().Add(10 * time.Second); ; {
				if _, err := os.Stat(filepath.Join(s.dir, "ready")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("worker missed boundary", at)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := Advance(t.Context(), s, runner, a.ID); err != errActive {
				t.Fatal("another process stole the live claim", err)
			}
			if err := proc.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = proc.Wait()
			s = reopenGate(t, s)
			if err := Advance(t.Context(), s, runner, a.ID); err != nil {
				t.Fatal(err)
			}
			cp := s.State(a.ID).Checkpoint
			if at == "intent" || at == "received" {
				if cp.Phase != PhaseUncertain || queries.Load() != 0 || runner.count() != 0 {
					t.Fatal("replayed unknown request")
				}
				if at == "intent" {
					if posts.Load() != 0 {
						t.Fatal("submitted despite lost intent owner")
					}
					return
				}
				if err := Decide(t.Context(), s, runner, a.ID, Decision{RunID: cp.RunID, WaitID: cp.WaitID, Action: "query"}); err != nil {
					t.Fatal(err)
				}
				if err := Advance(t.Context(), s, runner, a.ID); err != nil {
					t.Fatal(err)
				}
				if queries.Load() != 1 {
					t.Fatal("receipt query missing")
				}
			}
			if posts.Load() != 1 || runner.count() != 1 || s.State(a.ID).LastStatus != StatusSuccess {
				t.Fatal("wrong continuation", posts.Load(), runner.count())
			}
		})
	}
}

func TestGateRaceCancellation(t *testing.T) {
	for range 12 {
		s, a, r, d := gate(t, flow.WaitSpec{Kind: "approval"})
		other := reopenGate(t, s)
		cancel := d
		cancel.Action = "cancel"
		var cancelled atomic.Bool
		var g sync.WaitGroup
		g.Go(func() {
			if Decide(t.Context(), s, r, a.ID, d) == nil {
				_ = Advance(t.Context(), s, r, a.ID)
			}
		})
		g.Go(func() { cancelled.Store(Decide(t.Context(), other, r, a.ID, cancel) == nil) })
		g.Wait()
		latest := reopenGate(t, s)
		if latest.State(a.ID).LastStatus == StatusWaiting {
			_ = Advance(t.Context(), latest, r, a.ID)
		}
		status := latest.State(a.ID).LastStatus
		if cancelled.Load() && (r.count() != 0 || status != StatusCancelled) || !cancelled.Load() && (r.count() != 1 || status != StatusSuccess) {
			t.Fatalf("cancelled=%v calls=%d status=%s", cancelled.Load(), r.count(), status)
		}
	}
}

func TestGateReceiverPolicy(t *testing.T) {
	for _, u := range []string{"http://example.org/jobs", "https://key@host/job", "https://host/job?token=secret", "file:///path", "http://localhost/jobs", "https://host/path#fragment"} {
		if (Receiver{URL: u}).validate() == nil {
			t.Error("accepted", u)
		}
	}
	var forwarded atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		case "/wrong":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "completed", "request_id": "wrong"})
		default:
			forwarded.Add(1)
		}
	}))
	defer h.Close()
	for _, path := range []string{"/redirect", "/wrong"} {
		rec := Receiver{URL: h.URL + path}
		if rec.deliver(t.Context(), &Checkpoint{RequestID: "one"}, false) != "" || forwarded.Load() != 0 {
			t.Fatal("untrusted result")
		}
	}
}
