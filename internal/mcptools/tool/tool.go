// Package tool describes an MCP tool that an agent gets in its microVM, and how the agent CLI starts the server.
//
// It's apart from mcptools so that hl, which only checks and renders settings, doesn't link the MCP SDK.
package tool

import (
	"encoding/json"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/harness"
)

// ServerName is the name the agent CLI knows the MCP server by.
const ServerName = "hl-agents"

// Binary is where hl-agentd's own binary is mounted in the microVM, read-only, for the agent CLI to start.
const Binary = "/run/hl-agents/bin/hl-agentd"

// Subcommand is the subcommand of Binary that serves the tools named after it.
const Subcommand = "mcp"

// Tool is one MCP tool. A successful call writes one file, which the host reads as untrusted.
type Tool struct {
	Name string
	// Description tells the agent how the tool works.
	Description string
	// Instructions tell the agent when to use the tool. They're added to its prompt.
	Instructions string
	// InputSchema is the JSON schema of the arguments. It only informs the agent: Parse does the checks.
	InputSchema map[string]any
	// Parse checks the arguments and returns the content of the file. The agent sees its error.
	Parse func(args json.RawMessage) ([]byte, error)
	// Dir is the guest folder the file goes in, mounted from the host.
	Dir string
	// FileName is the name of the file in Dir.
	FileName string
	// EndsSession is whether the run has nothing left to do once a call succeeds.
	EndsSession bool

	// Succeeded is the answer to a successful call.
	Succeeded string
	// Failed starts the answer to a failed call, before the reason.
	Failed string
	// AlreadyCalled is the reason a call fails after a successful one. When it's empty, a later successful call
	// replaces the file.
	AlreadyCalled string
}

// Server returns the MCP server that gives a run tools, and no others.
func Server(tools ...Tool) harness.MCPServer {
	s := harness.MCPServer{Name: ServerName, Command: []string{Binary, Subcommand}}
	var instructions []string
	for _, t := range tools {
		s.Command = append(s.Command, t.Name)
		s.Tools = append(s.Tools, t.Name)
		instructions = append(instructions, t.Instructions)
		if t.EndsSession {
			s.EndsSession = append(s.EndsSession, t.Name)
		}
	}
	s.Instructions = strings.Join(instructions, "\n\n")
	return s
}
