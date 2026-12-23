// Package mcptools serves hl-agents' MCP tools to an agent CLI over stdio.
//
// Its server runs in the microVM, next to the agent. It has no secrets and opens no connection: a tool only
// writes a file, which the host checks again before it acts on it.
package mcptools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportreview"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
)

// all are the tools a run can name.
var all = []tool.Tool{
	askquestion.Tool,
	reportfindings.Tool,
	reportreview.Tool,
}

// Serve serves the tools called names on stdin and stdout, until stdin ends or ctx is done.
// It fails when there are no names, or one is unknown.
func Serve(ctx context.Context, names []string) error {
	tools, err := lookup(names)
	if err != nil {
		return err
	}
	return newServer(tools).Run(ctx, &mcp.StdioTransport{})
}

func lookup(names []string) ([]tool.Tool, error) {
	if len(names) == 0 {
		return nil, errors.New("no tool named")
	}
	var tools []tool.Tool
	for _, name := range names {
		i := slices.IndexFunc(all, func(t tool.Tool) bool { return t.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("unknown tool %q", name)
		}
		tools = append(tools, all[i])
	}
	return tools, nil
}

func newServer(tools []tool.Tool) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: tool.ServerName, Version: "1"}, nil)
	for _, t := range tools {
		// Not mcp.AddTool, which checks the arguments first and answers with its own messages.
		s.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}, handler(t))
	}
	return s
}

func handler(t tool.Tool) mcp.ToolHandler {
	// The SDK runs calls concurrently.
	var mu sync.Mutex
	return func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		mu.Lock()
		defer mu.Unlock()
		text, isError := t.Succeeded, false
		if err := call(t, req.Params.Arguments); err != nil {
			// The agent only sees an error it can act on in a result, not in a Go error.
			text, isError = t.Failed+": "+err.Error(), true
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: isError}, nil
	}
}

// call writes t's file through a temporary one it then renames, so the host never reads it half-written.
func call(t tool.Tool, args json.RawMessage) error {
	content, err := t.Parse(args)
	if err != nil {
		return err
	}
	target := filepath.Join(t.Dir, t.FileName)
	if t.AlreadyCalled != "" {
		if _, err := os.Lstat(target); err == nil {
			return errors.New(t.AlreadyCalled)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	f, err := os.CreateTemp(t.Dir, "."+t.FileName+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(content); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}
