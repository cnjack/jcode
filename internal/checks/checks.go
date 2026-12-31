// Package checks runs locally configured, end-of-turn checks. A report
// describes one observation. It never grants authority to run a new command.
package checks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/cnjack/jcode/internal/filelock"
	"github.com/cnjack/jcode/internal/hooks"
	"github.com/cnjack/jcode/internal/procutil"
	"github.com/cnjack/jcode/internal/session"
)

const (
	maxChecks = 16
	maxLog    = 8 << 10
	maxReport = 1 << 20
)

var (
	ErrConflict = errors.New("checks changed or already running; refresh the report")
	ErrBlocked  = errors.New("required checks did not pass")
)

type Result struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Required bool   `json:"required"`
	Status   string `json:"status"`
	Exit     *int   `json:"exit,omitempty"`
	Duration int64  `json:"duration_ms"`
	Log      string `json:"log,omitempty"`
}

type Report struct {
	ID        string   `json:"id"`
	Directory string   `json:"directory"`
	Policy    string   `json:"policy"`
	Revision  string   `json:"revision,omitempty"`
	Finished  string   `json:"finished,omitempty"`
	Results   []Result `json:"results"`
	Blocked   bool     `json:"blocked"`
	Stale     bool     `json:"stale,omitempty"`
	CanRetry  bool     `json:"can_retry,omitempty"`
}

func (r Report) Summary() string {
	var rows []string
	for _, item := range r.Results {
		level := "advisory"
		if item.Required {
			level = "required"
		}
		rows = append(rows, fmt.Sprintf("%s (%s) %s", item.Name, level, item.Status))
	}
	return "Checks · " + strings.Join(rows, " · ")
}

func fingerprint(cwd string, specs []hooks.CheckSpec) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode(cwd)
	for _, spec := range specs {
		_ = enc.Encode(spec.Source)
		_ = enc.Encode(spec)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func read(path string) (*Report, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	bytes, err := io.ReadAll(io.LimitReader(f, maxReport+1))
	if err != nil || len(bytes) > maxReport {
		return nil, errors.New("check report unavailable")
	}
	var r Report
	if json.Unmarshal(bytes, &r) != nil || r.ID == "" || r.Policy == "" || len(r.Results) == 0 || len(r.Results) > maxChecks {
		return nil, errors.New("invalid check report")
	}
	// Never trust a saved success flag or retry bit. A crash may have left
	// a running record without a terminal result.
	r.Blocked = false
	r.CanRetry = false
	for i := range r.Results {
		row := &r.Results[i]
		if r.Finished == "" || (row.Status == "passed" && (row.Exit == nil || *row.Exit != 0 || r.Revision == "")) {
			row.Status = "unknown"
		}
		if row.Required && row.Status != "passed" {
			r.Blocked = true
		}
	}
	return &r, nil
}

func save(path string, r *Report) error {
	data, err := json.Marshal(r)
	if err != nil || len(data) > maxReport {
		return errors.New("check report too large")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".result-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Latest can still show the previous result after its policy was removed.
// Only a matching trusted configuration may be run again.
func Latest(ctx context.Context, sid, cwd string, specs []hooks.CheckSpec) (*Report, error) {
	path, err := session.CheckReportPath(sid)
	if err != nil {
		return nil, err
	}
	r, err := read(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if r.Directory != cwd {
		return nil, nil
	}
	r.CanRetry = len(specs) > 0 && r.Policy == fingerprint(cwd, specs)
	r.Stale = !r.CanRetry || r.Revision == "" || revision(ctx, cwd) != r.Revision
	for i, item := range r.Results {
		if r.Stale && item.Status == "passed" {
			r.Results[i].Status = "changed"
			if item.Required {
				r.Blocked = true
			}
		}
	}
	return r, nil
}

func validName(name string) bool {
	return strings.TrimSpace(name) != "" && len(name) <= 100 && strings.IndexFunc(name, unicode.IsControl) < 0
}

// Run holds a nonblocking per-session OS lock through the final rename.
// A retry consumes the last report id exactly once. A new turn supplies no id.
func Run(ctx context.Context, sid, cwd string, specs []hooks.CheckSpec, expected string) (*Report, error) {
	if len(specs) == 0 || len(specs) > maxChecks || !filepath.IsAbs(cwd) {
		return nil, fmt.Errorf("%w: invalid check scope or count", ErrBlocked)
	}
	path, err := session.CheckReportPath(sid)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	lock, ok, err := filelock.Try(path + ".lock")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrConflict
	}
	defer func() { _ = lock.Release() }()
	r := &Report{ID: uuid.NewString(), Directory: cwd, Policy: fingerprint(cwd, specs)}
	if expected != "" {
		last, err := read(path)
		if err != nil || last.ID != expected || last.Policy != r.Policy || last.Directory != cwd {
			return nil, ErrConflict
		}
	}
	for i, spec := range specs {
		name := spec.Name
		if !validName(name) {
			name = fmt.Sprintf("check %d", i+1)
		}
		r.Results = append(r.Results, Result{Name: name, Source: spec.Source, Required: spec.Required, Status: "unknown"})
	}
	if err := save(path, r); err != nil {
		return nil, err
	}
	r.Revision = revision(ctx, cwd)
	for i, spec := range specs {
		row := &r.Results[i]
		switch {
		case ctx.Err() != nil:
			row.Status = "cancelled"
		case !validName(spec.Name) || strings.TrimSpace(spec.Command) == "" || spec.Timeout < 0 || spec.Timeout > 3600 || (spec.Directory != "" && filepath.Clean(spec.Directory) != filepath.Clean(cwd)):
			row.Status = "invalid"
		default:
			execute(ctx, cwd, spec, row)
		}
	}
	after := revision(ctx, cwd)
	for i := range r.Results {
		row := &r.Results[i]
		if row.Status == "passed" {
			if r.Revision == "" || after == "" {
				row.Status = "unknown"
			} else if r.Revision != after {
				row.Status = "changed"
			}
		}
		if row.Required && row.Status != "passed" {
			r.Blocked = true
		}
	}
	r.Finished = time.Now().UTC().Format(time.RFC3339Nano)
	if err := save(path, r); err != nil {
		return nil, fmt.Errorf("save checks: %w", err)
	}
	r.CanRetry = true
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	return r, nil
}

// A shared pointer for stdout and stderr makes os/exec serialize writes.
type output struct{ buf bytes.Buffer }

func (o *output) Write(b []byte) (int, error) {
	if room := maxLog - o.buf.Len(); room > 0 {
		_, _ = o.buf.Write(b[:min(len(b), room)])
	}
	return len(b), nil
}

func execute(ctx context.Context, cwd string, spec hooks.CheckSpec, r *Result) {
	timeout := spec.Timeout
	if timeout == 0 {
		timeout = 60
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "sh", "-c", spec.Command)
	cmd.Dir = cwd
	procutil.SetupProcessGroup(cmd)
	cmd.WaitDelay = 500 * time.Millisecond
	var out output
	cmd.Stdout, cmd.Stderr = &out, &out
	start := time.Now()
	err := cmd.Run()
	r.Duration = time.Since(start).Milliseconds()
	r.Log = strings.ToValidUTF8(strings.TrimSpace(out.buf.String()), "�")
	if out.buf.Len() == maxLog {
		r.Log += "\n…"
	}
	if cmd.ProcessState != nil {
		code := cmd.ProcessState.ExitCode()
		r.Exit = &code
	}
	switch {
	case ctx.Err() != nil:
		r.Status = "cancelled"
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		r.Status = "timeout"
	case r.Exit == nil:
		r.Status = "unavailable"
	case *r.Exit == 77:
		r.Status = "skipped"
	case err != nil || *r.Exit != 0:
		r.Status = "failed"
	default:
		r.Status = "passed"
	}
}
