package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/cnjack/jcode/internal/config"
)

// A receipt is stored on the same fsynced line as its user message. Neither
// field contains the access token, client identifier, prompt or attachments.
type MessageReceipt struct {
	Key     string `json:"key"`
	Digest  string `json:"digest"`
	Steered bool   `json:"steered,omitempty"`
}

var (
	ErrMessageAccepted = errors.New("message already received")
	ErrMessageMismatch = errors.New("message id already used with different content")
)

// RecordUserOnce serializes the check and append with other processes and
// transcript rewrites. Only the caller that successfully appends may run.
func (r *Recorder) RecordUserOnce(receipt MessageReceipt, content string, images ...EntryImage) error {
	if receipt.Key == "" || receipt.Digest == "" {
		return errors.New("incomplete message receipt")
	}
	return r.recordUser(content, &receipt, images...)
}

func LookupMessageReceipt(sessionID, key string) (*MessageReceipt, error) {
	lock, err := acquireSessionSecurityLock(sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.release() }()
	return lookupMessageReceipt(sessionID, key)
}

// Scan only for the requested opaque key. Skip large tool payloads and images
// without decoding the entire transcript or storing a second copy of it.
func lookupMessageReceipt(sessionID, key string) (*MessageReceipt, error) {
	dir, err := config.SessionsDir()
	if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(dir, sessionID+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	// Appending to a torn final line could make a winning receipt invisible
	// after restart. Refuse to acknowledge until the journal is repaired.
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > 0 {
		var end [1]byte
		if _, err = f.ReadAt(end[:], info.Size()-1); err != nil {
			return nil, err
		}
		if end[0] != '\n' {
			return nil, errors.New("incomplete session journal")
		}
	}
	reader := bufio.NewReaderSize(f, 64<<10)
	needle := []byte(key)
	for {
		line, readErr := reader.ReadSlice('\n')
		// Receipt is the first field. Decode only a matching row, including
		// any attachments that extend past the reader's buffer.
		if bytes.Contains(line, needle) && bytes.Contains(line, []byte(`"receipt":`)) {
			if errors.Is(readErr, bufio.ErrBufferFull) {
				line = bytes.Clone(line)
				var rest []byte
				rest, readErr = reader.ReadBytes('\n')
				line = append(line, rest...)
			}
			var row struct {
				Receipt *MessageReceipt `json:"receipt"`
			}
			if err := json.Unmarshal(line, &row); err != nil {
				return nil, fmt.Errorf("parse message receipt: %w", err)
			}
			if row.Receipt != nil && row.Receipt.Key == key {
				return row.Receipt, nil
			}
		}
		for errors.Is(readErr, bufio.ErrBufferFull) {
			_, readErr = reader.ReadSlice('\n')
		}
		if errors.Is(readErr, io.EOF) {
			return nil, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}
