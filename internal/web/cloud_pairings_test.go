package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cnjack/jcode/internal/cloud"
	"github.com/cnjack/jcode/internal/config"
)

// GET /api/cloud/pairings mirrors the supervisor inbox (plus the last-paired
// notification); a nil supervisor yields an empty list.
func TestCloudPairingsList(t *testing.T) {
	received := time.Date(2026, 7, 21, 10, 0, 0, 0, time.UTC)
	fake := &fakeCloudSupervisor{
		pairings: []cloud.Pairing{
			{ID: "p1", Label: "jcode mobile", Status: "pending", CreatedAt: received.Format(time.RFC3339), PubKey: "secret-key"},
		},
		lastPaired: &cloud.PairedInfo{PairingID: "p0", Label: "jcode android", Auto: true, PairedAt: received},
	}
	s := &Server{cfg: &config.Config{}, cloudSupervisor: fake}

	rec := httptest.NewRecorder()
	s.handleCloudPairings(rec, httptest.NewRequest(http.MethodGet, "/api/cloud/pairings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp cloudPairingsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Pairings) != 1 || resp.Pairings[0].ID != "p1" || resp.Pairings[0].Label != "jcode mobile" {
		t.Fatalf("pairings = %+v", resp.Pairings)
	}
	if resp.LastPaired == nil || resp.LastPaired.PairingID != "p0" || !resp.LastPaired.Auto {
		t.Fatalf("last_paired = %+v", resp.LastPaired)
	}
	// The requester pubkey must never leave the process.
	if strings.Contains(rec.Body.String(), "secret-key") {
		t.Fatalf("response leaks the requester pubkey: %s", rec.Body.String())
	}

	s = &Server{cfg: &config.Config{}}
	rec = httptest.NewRecorder()
	s.handleCloudPairings(rec, httptest.NewRequest(http.MethodGet, "/api/cloud/pairings", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"pairings":[]`) {
		t.Fatalf("nil supervisor: status=%d body=%s, want empty list", rec.Code, rec.Body.String())
	}
}

// Approve/deny delegate to the supervisor; unknown ids map to 404 and a
// missing relay to 503.
func TestCloudPairingApproveDeny(t *testing.T) {
	post := func(s *Server, path, id string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		if strings.HasSuffix(path, "/approve") {
			s.handleCloudPairingApprove(rec, req)
		} else {
			s.handleCloudPairingDeny(rec, req)
		}
		return rec
	}

	fake := &fakeCloudSupervisor{
		pairings: []cloud.Pairing{{ID: "p1", Label: "x", Status: "pending", CreatedAt: time.Now().UTC().Format(time.RFC3339)}},
	}
	s := &Server{cfg: &config.Config{}, cloudSupervisor: fake}

	if rec := post(s, "/api/cloud/pairings/p1/approve", "p1"); rec.Code != http.StatusOK {
		t.Fatalf("approve: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := post(s, "/api/cloud/pairings/p2/deny", "p2"); rec.Code != http.StatusOK {
		t.Fatalf("deny: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(fake.approved) != 1 || fake.approved[0] != "p1" || len(fake.denied) != 1 || fake.denied[0] != "p2" {
		t.Fatalf("supervisor calls: approved=%v denied=%v", fake.approved, fake.denied)
	}

	fake.pairingErr = cloud.ErrUnknownPairing
	if rec := post(s, "/api/cloud/pairings/gone/approve", "gone"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown pairing: status=%d, want 404", rec.Code)
	}

	s = &Server{cfg: &config.Config{}}
	if rec := post(s, "/api/cloud/pairings/p1/approve", "p1"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil supervisor approve: status=%d, want 503", rec.Code)
	}
}

func TestRevokeLastPairingReturnsRemoteControlOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name       string
		kept, fail bool
	}{
		{"last", false, false}, {"retained client", true, false}, {"rejected", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeCloudSupervisor{pairings: []cloud.Pairing{{ID: "browser", Status: "revoked"}}}
			if tc.kept {
				f.pairings = append(f.pairings, cloud.Pairing{ID: "phone", Status: "approved"})
			}
			if tc.fail {
				f.pairingErr = cloud.ErrUnknownPairing
			}
			s := &Server{cloudSupervisor: f}
			owner := strings.Repeat("ab", 32)
			observer := strings.Repeat("cd", 32)
			var epoch string
			for _, sid := range []string{"remote", "local"} {
				v, _, err := s.controls.change(sid, owner, "", controlAction{Action: "join", Relay: sid == "remote"})
				if err != nil {
					t.Fatal(err)
				}
				if sid == "remote" {
					epoch = v.Epoch
				} else {
					if _, _, err := s.controls.change(sid, observer, v.Epoch, controlAction{Action: "request", Relay: true}); err != nil {
						t.Fatal(err)
					}
				}
			}
			req := httptest.NewRequest(http.MethodPost, "/api/cloud/pairings/browser/revoke", nil)
			req.SetPathValue("id", "browser")
			rec := httptest.NewRecorder()
			s.handleCloudPairingRevoke(rec, req)
			if (rec.Code == http.StatusOK) == tc.fail || len(f.revoked) != 1 || f.revoked[0] != "browser" {
				t.Fatalf("revoke: %d", rec.Code)
			}
			lost := !tc.kept && !tc.fail
			remote, _, _ := s.controls.change("remote", owner, "", controlAction{Action: "status"})
			local, _, _ := s.controls.change("local", owner, "", controlAction{Action: "status"})
			if (remote.State == "expired") != lost || local.State != "controller" || (local.RequestID == "") != lost {
				t.Fatalf("remote=%s local=%s request=%t", remote.State, local.State, local.RequestID != "")
			}
			if lost {
				if _, _, err := s.controls.change("remote", owner, epoch, controlAction{Action: "renew"}); err == nil {
					t.Fatal("old lease renewed")
				}
				if _, _, err := s.controls.change("remote", observer, remote.Epoch, controlAction{Action: "recover"}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
