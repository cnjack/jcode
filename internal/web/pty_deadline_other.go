//go:build !unix

package web

import "os"

// Local terminals are unavailable on platforms without a PTY backend.
func deadlinePTY(file *os.File) (*os.File, error) { return file, nil }
