package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/session"
)

type chatRequest struct {
	ReviewRevision string            `json:"review_revision,omitempty"`
	Citation       *session.Citation `json:"citation,omitempty"`
	Steer          bool              `json:"steer,omitempty"`
	Message        string            `json:"message"`
	Files          []string          `json:"files,omitempty"`
	Images         []chatImage       `json:"images,omitempty"`
	Mode           string            `json:"mode,omitempty"`
	SessionID      string            `json:"session_id,omitempty"`
	Source         string            `json:"source,omitempty"`
	MessageID      string            `json:"message_id,omitempty"`
	Scope          string            `json:"scope,omitempty"`
}

func deliveryDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// An origin/port can be reused by a different JCode installation. Bind
// recovery to a private installation nonce and the authenticated web account.
// Never send the nonce or the bearer token to the browser as a storage key.
func (s *Server) deliveryScope() (string, error) {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	path := filepath.Join(config.ConfigDir(), "delivery-id")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return "", err
		}
		// Link a complete, synced private file without replacing a concurrent
		// winner. A crash before publication cannot poison the stable path.
		tmp, createErr := os.CreateTemp(filepath.Dir(path), ".delivery-*")
		if createErr != nil {
			return "", createErr
		}
		defer func() { _ = os.Remove(tmp.Name()) }()
		_, err = tmp.WriteString(uuid.NewString())
		if err == nil {
			err = tmp.Sync()
		}
		if closeErr := tmp.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return "", err
		}
		if err = os.Link(tmp.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return "", err
	}
	if _, err := uuid.ParseBytes(data); err != nil {
		return "", err
	}
	principal := "local"
	if s.requireAuth {
		principal = "bearer:" + s.authToken
	}
	return deliveryDigest(append(data, principal...)), nil
}

func (s *Server) handleDeliveryScope(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scope, err := s.deliveryScope()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "delivery identity unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"scope": scope})
}

func messageKey(scope, sessionID, id string) string {
	return deliveryDigest([]byte(scope + "\x00" + sessionID + "\x00" + id))
}

func validMessageID(id string) bool {
	return id != "" && len(id) <= 128 && strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") == ""
}

func (s *Server) handleMessageReceipt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	sid, id := q.Get("session_id"), q.Get("message_id")
	if session.ValidateSessionID(sid) != nil || !validMessageID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session and message id required"})
		return
	}
	scope, err := s.deliveryScope()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "delivery identity unavailable"})
		return
	}
	key := messageKey(scope, sid, id)
	entry, err := session.LookupMessageReceipt(sid, key)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "receipt unavailable"})
		return
	}
	eng := s.resolveEngine(sid)
	status := "missing"
	if entry != nil {
		status = "received"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"scope": scope, "status": status, "receipt_key": key, "ready": eng == nil || !eng.running.Load(),
		"steered": entry != nil && entry.Steered,
	})
}

// Resolve retries before trying to claim an engine. The session recorder
// repeats the check under the cross-process write lock on the winning path.
func (s *Server) checkDelivery(w http.ResponseWriter, req *chatRequest) (*session.MessageReceipt, bool) {
	if req.MessageID == "" && req.Scope == "" {
		return nil, true
	}
	if session.ValidateSessionID(req.SessionID) != nil || !validMessageID(req.MessageID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session or message id"})
		return nil, false
	}
	scope, err := s.deliveryScope()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "delivery identity unavailable"})
		return nil, false
	}
	if scope != req.Scope {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "delivery identity changed", "code": "scope_changed"})
		return nil, false
	}
	canonical := *req
	canonical.Steer = false // A queued fallback is the same input.
	data, err := json.Marshal(canonical)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid message"})
		return nil, false
	}
	receipt := &session.MessageReceipt{Key: messageKey(scope, req.SessionID, req.MessageID), Digest: deliveryDigest(data)}
	old, err := session.LookupMessageReceipt(req.SessionID, receipt.Key)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "receipt unavailable"})
		return nil, false
	}
	if old != nil {
		if old.Digest != receipt.Digest {
			writeDeliveryConflict(w)
		} else {
			writeDeliveryAccepted(w, req.SessionID, old.Steered)
		}
		return nil, false
	}
	return receipt, true
}

func writeDeliveryConflict(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]string{"error": session.ErrMessageMismatch.Error(), "code": "message_mismatch"})
}

func writeDeliveryAccepted(w http.ResponseWriter, id string, steered bool) {
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "received", "session_id": id, "steered": steered})
}
