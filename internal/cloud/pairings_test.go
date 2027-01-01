package cloud

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPairingEndpoints(t *testing.T) {
	pending := Pairing{ID: "p1", Label: "chrome on mac", PubKey: "cHVia2V5", Status: "pending", CreatedAt: "2026-07-20T10:00:00Z"}
	var gotRespond struct {
		called  bool
		Approve bool     `json:"approve"`
		KeyGen  int      `json:"key_gen"`
		Wrap    *CEKWrap `json:"wrap"`
	}
	setRespond := func(approve bool, keyGen int, wrap *CEKWrap) {
		gotRespond.called = true
		gotRespond.Approve = approve
		gotRespond.KeyGen = keyGen
		gotRespond.Wrap = wrap
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/v1/device/pairings", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("pairings: Authorization = %q", r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("status") != "pending" {
			t.Errorf("pairings: status query = %q, want pending", r.URL.Query().Get("status"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"pairings": []Pairing{pending}})
	})
	mux.HandleFunc("GET /internal/v1/device/pairings/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "p1" {
			t.Errorf("get pairing id = %q, want p1", r.PathValue("id"))
		}
		_ = json.NewEncoder(w).Encode(pending)
	})
	mux.HandleFunc("POST /internal/v1/device/pairings/{id}/respond", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Approve bool     `json:"approve"`
			KeyGen  int      `json:"key_gen"`
			Wrap    *CEKWrap `json:"wrap"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("respond: decode body: %v", err)
		}
		setRespond(body.Approve, body.KeyGen, body.Wrap)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := NewClient(srv.URL)
	ctx := context.Background()

	list, err := client.ListPairings(ctx, "tok", "pending")
	if err != nil {
		t.Fatalf("ListPairings: %v", err)
	}
	if len(list) != 1 || list[0].ID != "p1" || list[0].PubKey != "cHVia2V5" {
		t.Fatalf("ListPairings = %+v", list)
	}

	got, err := client.GetPairing(ctx, "tok", "p1")
	if err != nil {
		t.Fatalf("GetPairing: %v", err)
	}
	if got.Label != "chrome on mac" || got.CreatedAt == "" {
		t.Fatalf("GetPairing = %+v", got)
	}

	wrap := &CEKWrap{EphemeralPubKey: "ZXBo", Nonce: "bm9uY2U=", CT: "Y3Q="}
	if err := client.RespondPairing(ctx, "tok", "p1", true, 3, wrap); err != nil {
		t.Fatalf("RespondPairing approve: %v", err)
	}
	if !gotRespond.called || !gotRespond.Approve || gotRespond.KeyGen != 3 || gotRespond.Wrap == nil || gotRespond.Wrap.EphemeralPubKey != "ZXBo" {
		t.Fatalf("approve respond body = %+v", gotRespond)
	}

	if err := client.RespondPairing(ctx, "tok", "p1", false, 0, nil); err != nil {
		t.Fatalf("RespondPairing deny: %v", err)
	}
	if gotRespond.Approve || gotRespond.Wrap != nil {
		t.Fatalf("deny respond body = %+v, want approve=false and no wrap", gotRespond)
	}
}

func TestDesktopPairingRecords(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, legacy := range []bool{false, true} {
		name := "history"
		if legacy {
			name = "pending-only server"
		}
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/internal/v1/device/pairings" || r.Header.Get("Authorization") != "Bearer fixture" {
					http.NotFound(w, r)
					return
				}
				q := r.URL.Query()
				switch {
				case q.Get("history") == "1" && !legacy:
					_ = json.NewEncoder(w).Encode(map[string]any{"history": true, "pairings": []Pairing{{ID: "browser", Status: "approved"}, {ID: "past", Status: "revoked"}}})
				case q.Get("status") == "approved":
					_ = json.NewEncoder(w).Encode(map[string]any{"pairings": []Pairing{{ID: "browser", Status: "approved"}}})
				default:
					// The pending request resolved during a legacy two-read snapshot.
					_ = json.NewEncoder(w).Encode(map[string]any{"pairings": []Pairing{{ID: "browser", Status: "pending"}, {ID: "waiting", Status: "pending"}}})
				}
			}))
			defer srv.Close()
			c := &Connector{client: NewClient(srv.URL), token: "fixture"}
			got, err := c.PairingRecords(t.Context())
			if err != nil || len(got) != 2 {
				t.Fatalf("records: %+v %v", got, err)
			}
			seen := map[string]string{}
			for _, v := range got {
				seen[v.ID] = v.Status
			}
			if seen["browser"] != "approved" || (!legacy && seen["past"] != "revoked") || (legacy && seen["waiting"] != "pending") {
				t.Fatalf("records: %v", seen)
			}
		})
	}
}
