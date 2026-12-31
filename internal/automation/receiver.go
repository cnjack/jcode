package automation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Receiver is resolved exclusively from local settings. Never embed it in
// Checkpoint or include it in logs, errors, model input or API responses.
type Receiver struct {
	URL   string
	Token string
}

func (r Receiver) validate() error {
	u, err := url.Parse(r.URL)
	if err == nil && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" &&
		(u.Scheme == "https" || u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback()) && !strings.ContainsAny(r.Token, "\r\n") {
		return nil
	}
	return errors.New("receiver needs an HTTPS or local loopback URL without credentials, query or fragment")
}

// deliver returns an empty status for every ambiguous outcome, even a 2xx
// with a mismatched id. No redirects, replayable body or idempotency header
// that could allow the HTTP transport to retry the original POST.
func (r Receiver) deliver(ctx context.Context, c *Checkpoint, query bool) string {
	if r.validate() != nil || c.RequestID == "" {
		return ""
	}
	method, dest := http.MethodPost, r.URL
	var body io.Reader
	if query {
		method, dest = http.MethodGet, strings.TrimSuffix(dest, "/")+"/"+url.PathEscape(c.RequestID)
	} else {
		b, _ := json.Marshal(map[string]string{"request_id": c.RequestID, "run_id": c.RunID, "step_id": c.StepID, "attempt_id": c.AttemptID})
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, dest, body)
	if err != nil {
		return ""
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	if r.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.Token)
	}
	client := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 8193))
	var result struct {
		ID     string `json:"request_id"`
		Status string `json:"status"`
	}
	if err != nil || len(b) > 8192 || json.Unmarshal(b, &result) != nil || result.ID != c.RequestID {
		return ""
	}
	return result.Status
}
