package question

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// ToolName is the tool that asks a question, served by ServeTool.
const ToolName = "ask_question"

// ServerName is the name the agent CLI knows the tool's MCP server by.
const ServerName = "hl-agents"

// ToolBinary is where hl-agentd's own binary is mounted in the microVM, read-only,
// for the agent CLI to start `hl-agentd mcp` and so ServeTool.
const ToolBinary = "/run/hl-agents/bin/hl-agentd"

// ToolCommand is the subcommand of ToolBinary that serves the tool.
const ToolCommand = "mcp"

// ToolDescription tells the agent how the tool works. Instructions only say
// when to use it.
const ToolDescription = `Ask the maintainers of the GitHub issue you're working on one question, when you can't go on without a decision that's theirs to make.

Give the question in Markdown, with what you found and why you need a decision; 2 to 5 options of one line each, without numbers; and the number of the option you recommend, counted from 1.

hl-agents posts the question as a comment on the issue, with the options numbered and your recommendation marked, where anyone who can read the issue can see it. Mentions don't notify anyone. You can ask once per run. When a maintainer answers, a fresh run starts on the issue, with the answer in the issue's description under "## Decisions".`

// toolSchema is the JSON schema of the tool's arguments.
var toolSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"question": map[string]any{
			"type":        "string",
			"description": "The question in Markdown: what you found and the decision you need.",
		},
		"options": map[string]any{
			"type":        "array",
			"description": "The choices the maintainers can pick from, one line each, without numbers.",
			"items":       map[string]any{"type": "string", "maxLength": MaxOptionSize},
			"minItems":    MinOptions,
			"maxItems":    MaxOptions,
		},
		"recommendation": map[string]any{
			"type":        "integer",
			"description": "The number of the option you recommend, counted from 1.",
			"minimum":     1,
			"maximum":     MaxOptions,
		},
	},
	"required":             []string{"question", "options", "recommendation"},
	"additionalProperties": false,
}

// protocolVersions are the MCP versions ServeTool speaks, latest first.
var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// maxMessage is the largest JSON-RPC message ServeTool reads, in bytes.
const maxMessage = 1 << 20

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// ServeTool serves the ask_question tool over MCP's stdio transport, one
// JSON-RPC message per line, until in ends. A valid call writes the question
// to JSONFileName in dir, through a temporary file it then renames, so the
// host never reads it half-written. An invalid call, or one after a question
// is written, returns an error to the agent and writes nothing. It never opens
// a connection: the host reads the file, as untrusted, on its side.
func ServeTool(in io.Reader, out io.Writer, dir string) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), maxMessage)
	enc := json.NewEncoder(out)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		resp := handle(line, dir)
		if resp == nil {
			continue
		}
		resp.JSONRPC = "2.0"
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

// handle returns the response to one message, nil for a notification.
func handle(line []byte, dir string) *rpcResponse {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil || req.Method == "" {
		return &rpcResponse{ID: json.RawMessage("null"), Error: &rpcError{-32700, "invalid JSON-RPC message"}}
	}
	if len(req.ID) == 0 || string(req.ID) == "null" {
		// Notifications, such as notifications/initialized, get no answer.
		return nil
	}
	resp := &rpcResponse{ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := protocolVersions[0]
		if slices.Contains(protocolVersions, p.ProtocolVersion) {
			version = p.ProtocolVersion
		}
		resp.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]string{"name": ServerName, "version": "1"},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": []map[string]any{{
			"name":        ToolName,
			"description": ToolDescription,
			"inputSchema": toolSchema,
		}}}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &rpcError{-32602, "invalid params"}
			break
		}
		if p.Name != ToolName {
			resp.Error = &rpcError{-32602, fmt.Sprintf("unknown tool %q", p.Name)}
			break
		}
		text, isError := "Your question is asked. hl-agents posts it on the issue.", false
		if err := ask(dir, p.Arguments); err != nil {
			text, isError = "The question wasn't asked: "+err.Error(), true
		}
		resp.Result = map[string]any{
			"content": []map[string]string{{"type": "text", "text": text}},
			"isError": isError,
		}
	default:
		resp.Error = &rpcError{-32601, fmt.Sprintf("method %q not found", req.Method)}
	}
	return resp
}

// ask checks the tool's arguments and writes them to JSONFileName in dir.
func ask(dir string, args json.RawMessage) error {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	var d Draft
	if err := dec.Decode(&d); err != nil {
		return fmt.Errorf("parse the arguments: %w", err)
	}
	if err := d.Check(); err != nil {
		return err
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if len(raw) > MaxSize {
		return ErrTooLarge
	}
	target := filepath.Join(dir, JSONFileName)
	if _, err := os.Lstat(target); err == nil {
		return errors.New("you already asked a question in this run")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(dir, "."+JSONFileName+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}
