package checks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"
)

// Only configured checks pay for a snapshot. Git workspaces cover the index,
// HEAD and all tracked or non-ignored paths under cwd. A plain folder covers
// regular files and symlink destinations. Missing or oversized observations
// can never promote a successful exit to a verified result.
func revision(ctx context.Context, cwd string) string {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	const maxPaths = 50000
	const maxBytes = 256 << 20
	h := sha256.New()
	dir, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return ""
	}
	_, _ = io.WriteString(h, dir+"\x00")
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		const maxGit = 12 << 20
		b, readErr := io.ReadAll(io.LimitReader(out, maxGit+1))
		_ = out.Close()
		err = cmd.Wait()
		if err != nil || readErr != nil || len(b) > maxGit {
			return nil, fmt.Errorf("incomplete git evidence")
		}
		return b, nil
	}
	var paths []string
	if root, err := git("rev-parse", "--show-toplevel"); err == nil {
		head, headErr := git("rev-parse", "--verify", "HEAD")
		if headErr != nil {
			head, headErr = git("symbolic-ref", "HEAD")
		}
		index, idxErr := git("ls-files", "--stage", "-z", "--", ".")
		names, nameErr := git("ls-files", "--cached", "--others", "--exclude-standard", "--deduplicate", "-z", "--", ".")
		if headErr != nil || idxErr != nil || nameErr != nil {
			return ""
		}
		for _, v := range [][]byte{root, head, index} {
			_, _ = h.Write(v)
			_, _ = h.Write([]byte{0})
		}
		for raw := range bytes.SplitSeq(names, []byte{0}) {
			if len(raw) > 0 {
				paths = append(paths, string(raw))
			}
			if len(paths) > maxPaths {
				return ""
			}
		}
	} else {
		if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.Name() == ".git" || len(paths) >= maxPaths {
				return fs.ErrInvalid
			}
			if !d.IsDir() {
				name, err := filepath.Rel(dir, path)
				if err != nil {
					return err
				}
				paths = append(paths, name)
			}
			return nil
		}); err != nil {
			return ""
		}
	}
	slices.Sort(paths)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	remaining := int64(maxBytes)
	for _, f := range paths {
		if ctx.Err() != nil || !filepath.IsLocal(f) {
			return ""
		}
		info, err := root.Lstat(f)
		if os.IsNotExist(err) {
			_, _ = fmt.Fprintf(h, "%q deleted\n", f)
			continue
		}
		if err != nil {
			return ""
		}
		_, _ = fmt.Fprintf(h, "%q %d %d\n", f, info.Size(), info.Mode())
		if info.Mode()&os.ModeSymlink != 0 {
			dest, err := root.Readlink(f)
			if err != nil {
				return ""
			}
			_, _ = fmt.Fprintf(h, "%q\n", dest)
			continue
		}
		if !info.Mode().IsRegular() || info.Size() > remaining {
			return ""
		}
		file, err := root.Open(f)
		if err != nil {
			return ""
		}
		n, err := io.Copy(h, io.LimitReader(file, info.Size()+1))
		_ = file.Close()
		if err != nil || n != info.Size() {
			return ""
		}
		remaining -= n
	}
	if ctx.Err() != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}
