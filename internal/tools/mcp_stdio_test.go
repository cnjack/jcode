package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cnjack/jcode/internal/config"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// TestMCPStdioHelper runs inside a child copy of the test executable.
func TestMCPStdioHelper(t *testing.T) {
	root := os.Getenv("JCODE_TEST_MCP_STDIO")
	if root == "" {
		return
	}
	label := filepath.Base(root)
	f, err := os.OpenFile(root+".starts", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("start\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for label == "delayed" && time.Now().Before(deadline) {
		if _, err := os.Stat(root + ".ready"); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	srv := server.NewMCPServer("mcp-test", "1.0", server.WithToolCapabilities(false))
	srv.AddTool(mcp.NewTool("lookup", mcp.WithDescription("Test lookup")), func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText(label), nil
	})
	if err := server.ServeStdio(srv); err != nil {
		t.Error(err)
	}
}

func TestMCPRegistryStdioLifecycle(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	peer := func(label string) *config.MCPServer {
		return &config.MCPServer{Type: "stdio", Command: exe, Env: []string{"JCODE_TEST_MCP_STDIO=" + filepath.Join(dir, label)}, Args: []string{"-test.run=^TestMCPStdioHelper$"}, TimeoutSeconds: 8}
	}
	cfg := map[string]*config.MCPServer{"a": peer("delayed"), "b": peer("fast")}
	r := NewMCPRegistry(t.Context())
	defer r.Close()
	r.Configure(cfg)
	fast := waitMCP(t, r, func(st []MCPStatus) bool { return st[0].Connecting && st[1].Running })[0].(tool.InvokableTool)
	if out, err := fast.InvokableRun(t.Context(), "{}"); err != nil || !strings.Contains(out, "fast") {
		t.Fatal(out, err)
	}
	r.Configure(cfg)
	if err := os.WriteFile(filepath.Join(dir, "delayed.ready"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitMCP(t, r, func(st []MCPStatus) bool { return st[0].Running && st[1].Running })
	for _, label := range []string{"delayed", "fast"} {
		data, err := os.ReadFile(filepath.Join(dir, label+".starts"))
		if err != nil || string(data) != "start\n" {
			t.Fatalf("spawn count %q: %q %v", label, data, err)
		}
	}
	r.mu.Lock()
	fastEntry := r.entries["b"]
	r.mu.Unlock()
	r.Configure(nil)
	select {
	case <-fastEntry.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("stdio client failed to close")
	}
	if _, err := fast.InvokableRun(t.Context(), "{}"); err == nil {
		t.Fatal("removed stdio tool accepted a call")
	}
}
