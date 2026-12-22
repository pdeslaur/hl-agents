package harness

import (
	"encoding/json"
	"strings"
)

// mcpConfig returns a configuration that both Claude Code and agy accept.
func mcpConfig(servers []MCPServer) ([]byte, error) {
	config := map[string]any{}
	for _, s := range servers {
		config[s.Name] = map[string]any{"command": s.Command[0], "args": s.Command[1:]}
	}
	return json.Marshal(map[string]any{"mcpServers": config})
}

// toolNames returns the allowed tools of servers, each as name spells it.
func toolNames(servers []MCPServer, name func(server, tool string) string) []string {
	var names []string
	for _, s := range servers {
		for _, tool := range s.Tools {
			names = append(names, name(s.Name, tool))
		}
	}
	return names
}

func instructions(servers []MCPServer) string {
	var parts []string
	for _, s := range servers {
		if s.Instructions != "" {
			parts = append(parts, s.Instructions)
		}
	}
	return strings.Join(parts, "\n\n")
}
