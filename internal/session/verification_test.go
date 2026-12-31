package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cnjack/jcode/internal/config"
)

func TestVerificationTailRejectsIncompleteResults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir, err := config.SessionsDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var data strings.Builder
	data.WriteString(strings.Repeat("x", 2<<20) + "\n")
	for n := range 10 {
		fmt.Fprintf(&data, `{"type":"verification","verification":{"command":"make test","exit_code":%d}}`+"\n", n)
	}
	data.WriteString(`{"type":"verification","verification":{"command":"misleading"}}` + "\n")
	data.WriteString(`{"type":"verification","verification":{"command":"null","exit_code":null}}` + "\n")
	data.WriteString(`{"type":"assistant","verification":{"command":"untrusted","exit_code":0}}` + "\n")
	data.WriteString(`{"type":"verification","verification":{"command":"interrupted","exit_code":0}}`)
	if err := os.WriteFile(filepath.Join(dir, "recent.json"), []byte(data.String()), 0600); err != nil {
		t.Fatal(err)
	}
	result := RecentVerifications("recent")
	if len(result) != 8 || result[0].ExitCode != 2 || result[7].ExitCode != 9 {
		t.Fatalf("evidence: %+v", result)
	}
	if len(RecentVerifications("../recent")) != 0 {
		t.Fatal("accepted a relative path")
	}
}
