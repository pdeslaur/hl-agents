package tool

import (
	"slices"
	"testing"
)

func TestServer(t *testing.T) {
	got := Server(
		Tool{Name: "a", Instructions: "Use a."},
		Tool{Name: "b", Instructions: "Use b.", EndsSession: true},
	)
	if want := []string{"/run/hl-agents/bin/hl-agentd", "mcp", "a", "b"}; got.Name != "hl-agents" || !slices.Equal(got.Command, want) {
		t.Errorf("server = %q %q, want hl-agents %q", got.Name, got.Command, want)
	}
	if !slices.Equal(got.Tools, []string{"a", "b"}) || !slices.Equal(got.EndsSession, []string{"b"}) {
		t.Errorf("tools = %q, ending the session = %q, want a and b, and only b", got.Tools, got.EndsSession)
	}
	if want := "Use a.\n\nUse b."; got.Instructions != want {
		t.Errorf("Instructions = %q, want %q", got.Instructions, want)
	}
}
