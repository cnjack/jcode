package cloud

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/cnjack/jcode/internal/session"
)

// Control is carried entirely inside the existing encrypted command. It is
// checked before the first compose step (including attachment staging).
type relayBinding struct {
	DeviceID  string `json:"device_id"`
	SessionID string `json:"session_id"`
	Kind      string `json:"kind"`
	Client    string `json:"client"`
	Epoch     string `json:"epoch"`
}
type relayControlKey struct{}

var errRelayControl = errors.New("session control unavailable or changed, refresh the device session")

func (c *Connector) bindCommand(ctx context.Context, cmd *DeviceCommand) (context.Context, func(), error) {
	var p struct {
		Control *relayBinding `json:"control"`
	}
	if len(cmd.Payload) > 0 && json.Unmarshal(cmd.Payload, &p) != nil {
		return ctx, nil, errRelayControl
	}
	client, epoch := "", ""
	if a := p.Control; a != nil {
		raw, err := hex.DecodeString(a.Client)
		if !c.e2eeActive() || c.cfg.BeginSessionWrite == nil || c.cfg.Credentials == nil ||
			a.DeviceID == "" || a.DeviceID != c.cfg.Credentials.DeviceID || a.Kind != cmd.Kind ||
			a.SessionID != cmd.SessionID || session.ValidateSessionID(a.SessionID) != nil ||
			err != nil || len(raw) != 32 || !c.syncEnabled(a.SessionID) {
			return ctx, nil, errRelayControl
		}
		if cmd.Kind != "session.control" && a.Epoch == "" {
			return ctx, nil, errRelayControl
		}
		client, epoch = a.Client, a.Epoch
		ctx = context.WithValue(ctx, relayControlKey{}, *a)
		// Do not forward controller credentials in JSON to local endpoints.
		var body map[string]json.RawMessage
		if json.Unmarshal(cmd.Payload, &body) != nil {
			return ctx, nil, errRelayControl
		}
		for key := range body {
			if strings.EqualFold(key, "control") {
				delete(body, key)
			}
		}
		cmd.Payload, err = json.Marshal(body)
		if err != nil {
			return ctx, nil, errRelayControl
		}
	} else if cmd.Kind == "session.control" {
		return ctx, nil, errRelayControl
	}
	if cmd.Kind != "session.control" && cmd.SessionID != "" && c.cfg.BeginSessionWrite != nil {
		end := c.cfg.BeginSessionWrite(cmd.SessionID, client, epoch)
		if end == nil {
			return ctx, nil, errRelayControl
		}
		return ctx, end, nil
	}
	return ctx, func() {}, nil
}

func (c *Connector) execSessionControl(ctx context.Context, cmd DeviceCommand) (string, any) {
	var action struct {
		Action    string `json:"action"`
		RequestID string `json:"request_id,omitempty"`
		Relay     bool   `json:"relay"`
	}
	if json.Unmarshal(cmd.Payload, &action) != nil || action.Action == "" {
		return "error", map[string]string{"error": "missing control action"}
	}
	action.Relay = true
	status, body, err := c.local.postJSON(ctx, "/api/tasks/"+url.PathEscape(cmd.SessionID)+"/control", action)
	if err != nil || status != http.StatusOK || !json.Valid(body) {
		return "error", map[string]string{"error": errRelayControl.Error()}
	}
	return "ok", json.RawMessage(body)
}
