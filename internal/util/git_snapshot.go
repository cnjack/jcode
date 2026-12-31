package utils

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// GitSnapshot captures tracked work without letting "stash create" refresh
// the real index. --no-optional-locks alone does not prevent that write.
// Resolve the index through Git for linked worktrees and nested projects.
func GitSnapshot(ctx context.Context, dir string) string {
	locate := exec.CommandContext(ctx, "git", "rev-parse", "--path-format=absolute", "--git-path", "index")
	locate.Dir, locate.Env = dir, ScrubbedGitEnv()
	out, err := locate.Output()
	if err != nil {
		return ""
	}
	path := strings.TrimSuffix(string(out), "\n")
	if !filepath.IsAbs(path) {
		return ""
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	index, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = index.Close() }()
	actual, err := index.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(st, actual) {
		return ""
	}
	temp, err := os.MkdirTemp("", "jcode-git-")
	if err != nil {
		return ""
	}
	defer func() { _ = os.RemoveAll(temp) }()
	name := filepath.Join(temp, "index")
	copyFile, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return ""
	}
	_, copyErr := io.Copy(copyFile, index)
	if closeErr := copyFile.Close(); copyErr != nil || closeErr != nil {
		return ""
	}
	cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-c", "core.fsmonitor=false", "stash", "create", "jcode session baseline")
	cmd.Dir = dir
	cmd.Env = append(ScrubbedGitEnv(), "GIT_INDEX_FILE="+name)
	result, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(result))
}
