package tui

import (
	"testing"

	"github.com/cnjack/jcode/internal/tools"
)

func TestMCPRefreshTargetsOneServer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	m := NewModel(false, t.TempDir(), tools.NewTodoStore())
	m.handleMCPInput("/mcp refresh docs index", nil)
	select {
	case name := <-GetMCPRefreshChannel():
		if name != "docs index" {
			t.Fatalf("wrong service: %q", name)
		}
	default:
		t.Fatal("refresh not requested")
	}
	m.handleMCPInput("/mcp refresh", nil)
	select {
	case <-GetMCPRefreshChannel():
		t.Fatal("refresh without a target")
	default:
	}
}
