package sessionview

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/session"
)

// sessionDir and sessionPath are the ONLY functions allowed to build paths
// under the sessions directory (design B2). Every id — model supplied, index
// supplied, or the caller's own self id — passes through ValidateSessionID
// first, so a poisoned index entry ("../../x", "a/b", "", "..") can never
// escape the sessions directory.
func sessionDir(id string) (string, error) {
	if err := session.ValidateSessionID(id); err != nil {
		return "", unavailable("invalid_id")
	}
	dir, err := config.SessionsDir()
	if err != nil {
		return "", &viewError{sentinel: ErrIO}
	}
	return filepath.Join(dir, id), nil
}

func sessionPath(id string) (string, error) {
	dir, err := sessionDir(id)
	if err != nil {
		return "", err
	}
	return dir + ".json", nil
}

// Open the authorized regular file once. Refuse linked or swapped index
// targets before reading even the first line.
func openHistory(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, os.ErrNotExist
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	got, err := f.Stat()
	if err != nil || !os.SameFile(info, got) {
		_ = f.Close()
		return nil, os.ErrNotExist
	}
	return f, nil
}

// LocalCaller is the only entry point for transports. Local history cannot
// follow an SSH or container session into another execution environment.
func LocalCaller(id, project string, remote bool) (Caller, error) {
	if id == "" || remote || session.ValidateSessionID(id) != nil {
		return Caller{}, ErrNoCaller
	}
	if project != "" {
		if !filepath.IsAbs(project) {
			return Caller{}, ErrNoWorkspace
		}
		dir, err := os.Open(project)
		if err != nil {
			return Caller{}, ErrNoWorkspace
		}
		defer func() { _ = dir.Close() }()
		if info, err := dir.Stat(); err != nil || !info.IsDir() {
			return Caller{}, ErrNoWorkspace
		}
		if _, err = dir.Readdirnames(1); err != nil && !errors.Is(err, io.EOF) {
			return Caller{}, ErrNoWorkspace
		}
	}
	return Caller{SessionID: id, Project: project}, nil
}

func visible(meta session.SessionMeta, project string) bool {
	return !meta.Archived && meta.AutomationID == "" && meta.Project == project
}
