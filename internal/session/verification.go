package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/cnjack/jcode/internal/config"
)

// Verification is an observation, never authority to run or approve a command.
// It is separate from conversational entries and contains no command output.
type Verification struct {
	Command   string `json:"command"`
	Before    string `json:"before"`
	After     string `json:"after"`
	ExitCode  int    `json:"exit_code"`
	Completed string `json:"completed"`
}

func (r *Recorder) RecordVerification(id string, result Verification) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.uuid != id || id == "" {
		return errors.New("session changed while recording verification")
	}
	return r.writeEntryLocked(Entry{Type: EntryVerification, Verification: &result})
}

// RecentVerifications reads a bounded tail, irrespective of session age or the
// size of prior tool results. A partial first or last entry is never evidence.
func RecentVerifications(id string) []Verification {
	if ValidateSessionID(id) != nil {
		return nil
	}
	dir, err := config.SessionsDir()
	if err != nil {
		return nil
	}
	f, err := os.OpenInRoot(dir, id+".json")
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil
	}
	const limit = 1 << 20
	start := max(int64(0), st.Size()-limit)
	data, err := io.ReadAll(io.NewSectionReader(f, start, st.Size()-start))
	if err != nil {
		return nil
	}
	if start > 0 {
		_, data, _ = bytes.Cut(data, []byte("\n"))
	}
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		return nil
	}
	data = data[:end]
	var checks []Verification
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if !bytes.Contains(line, []byte(`"verification"`)) || len(line) > 4096 {
			continue
		}
		// A missing or null exit code must never become a successful zero.
		var e struct {
			Type   EntryType `json:"type"`
			Result *struct {
				Verification
				Exit *int `json:"exit_code"`
			} `json:"verification"`
		}
		if json.Unmarshal(line, &e) == nil && e.Type == EntryVerification && e.Result != nil && e.Result.Exit != nil {
			check := e.Result.Verification
			check.ExitCode = *e.Result.Exit
			checks = append(checks, check)
		}
	}
	return checks[max(0, len(checks)-8):]
}
