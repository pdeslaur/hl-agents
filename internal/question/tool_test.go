package question

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// toolClient talks to ServeTool over a pipe, as the agent CLI does.
type toolClient struct {
	t    *testing.T
	in   *io.PipeWriter
	out  *bufio.Scanner
	done chan error
	id   int
}

func newToolClient(t *testing.T, dir string) *toolClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &toolClient{t: t, in: inW, out: bufio.NewScanner(outR), done: make(chan error, 1)}
	go func() {
		err := ServeTool(inR, outW, dir)
		outW.Close()
		c.done <- err
	}()
	t.Cleanup(func() {
		inW.Close()
		if err := <-c.done; err != nil {
			t.Errorf("ServeTool() = %v", err)
		}
	})
	return c
}

func (c *toolClient) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, line+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

type toolResponse struct {
	JSONRPC string
	ID      json.RawMessage
	Result  json.RawMessage
	Error   *struct {
		Code    int
		Message string
	}
}

func (c *toolClient) read() toolResponse {
	c.t.Helper()
	if !c.out.Scan() {
		c.t.Fatalf("no response: %v", c.out.Err())
	}
	var r toolResponse
	if err := json.Unmarshal(c.out.Bytes(), &r); err != nil {
		c.t.Fatalf("response %q: %v", c.out.Bytes(), err)
	}
	if r.JSONRPC != "2.0" {
		c.t.Errorf("jsonrpc = %q", r.JSONRPC)
	}
	return r
}

func (c *toolClient) call(method string, params any) toolResponse {
	c.t.Helper()
	c.id++
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	c.send(string(raw))
	r := c.read()
	if string(r.ID) != strings.TrimSpace(string(mustJSON(c.id))) {
		c.t.Errorf("response id = %s, want %d", r.ID, c.id)
	}
	return r
}

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

type callResult struct {
	Content []struct{ Type, Text string }
	IsError bool
}

func (c *toolClient) ask(args any) callResult {
	c.t.Helper()
	r := c.call("tools/call", map[string]any{"name": ToolName, "arguments": args})
	if r.Error != nil {
		c.t.Fatalf("tools/call error = %+v", r.Error)
	}
	var res callResult
	if err := json.Unmarshal(r.Result, &res); err != nil || len(res.Content) != 1 || res.Content[0].Type != "text" {
		c.t.Fatalf("tools/call result = %s, %v", r.Result, err)
	}
	return res
}

func TestToolHandshake(t *testing.T) {
	c := newToolClient(t, t.TempDir())

	r := c.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}})
	var init struct {
		ProtocolVersion string
		Capabilities    struct{ Tools *struct{} }
		ServerInfo      struct{ Name string }
	}
	if err := json.Unmarshal(r.Result, &init); err != nil {
		t.Fatal(err)
	}
	if init.ProtocolVersion != "2025-06-18" || init.Capabilities.Tools == nil || init.ServerInfo.Name != ServerName {
		t.Errorf("initialize = %s", r.Result)
	}
	// A notification gets no answer: the next line answers the ping.
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if r := c.call("ping", nil); r.Error != nil || string(r.Result) != "{}" {
		t.Errorf("ping = %+v", r)
	}

	r = c.call("tools/list", nil)
	var list struct {
		Tools []struct {
			Name        string
			Description string
			InputSchema struct {
				Type     string
				Required []string
			}
		}
	}
	if err := json.Unmarshal(r.Result, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 1 || list.Tools[0].Name != ToolName || list.Tools[0].InputSchema.Type != "object" ||
		len(list.Tools[0].InputSchema.Required) != 3 || !strings.Contains(list.Tools[0].Description, "## Decisions") {
		t.Errorf("tools/list = %s", r.Result)
	}

	if r := c.call("resources/list", nil); r.Error == nil || r.Error.Code != -32601 {
		t.Errorf("unknown method = %+v", r)
	}
	if r := c.call("tools/call", map[string]any{"name": "other"}); r.Error == nil {
		t.Errorf("unknown tool = %+v", r)
	}
	c.send("not json")
	if r := c.read(); r.Error == nil || r.Error.Code != -32700 {
		t.Errorf("parse error = %+v", r)
	}

	// An unknown version gets the latest one.
	r = c.call("initialize", map[string]any{"protocolVersion": "1999-01-01"})
	if err := json.Unmarshal(r.Result, &init); err != nil || init.ProtocolVersion != protocolVersions[0] {
		t.Errorf("initialize = %s", r.Result)
	}
}

func TestToolAsks(t *testing.T) {
	dir := t.TempDir()
	c := newToolClient(t, dir)
	res := c.ask(map[string]any{
		"question":       "How should the config be shared with the guest?",
		"options":        []string{"Mount the config folder read-only", " Bake it into the images ", "Fetch it at startup"},
		"recommendation": 2,
	})
	if res.IsError {
		t.Fatalf("valid call failed: %s", res.Content[0].Text)
	}
	// The host reads what the tool wrote, and posts the numbered options.
	d, err := ReadJSON(dir)
	if err != nil || d == nil {
		t.Fatalf("ReadJSON() = %v, %v", d, err)
	}
	got := CommentBody(Question{Agent: "issues", Nonce: "n", Text: d.Question, Options: d.Options, Recommendation: d.Recommendation})
	if !strings.Contains(got, "1. Mount the config folder read-only\n2. Bake it into the images (recommended)\n3. Fetch it at startup\n") {
		t.Errorf("comment = %s", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("folder holds %v, want only %s", entries, JSONFileName)
	}

	// One question per run.
	before, _ := os.ReadFile(filepath.Join(dir, JSONFileName))
	res = c.ask(map[string]any{"question": "Another?", "options": []string{"a", "b"}, "recommendation": 1})
	after, _ := os.ReadFile(filepath.Join(dir, JSONFileName))
	if !res.IsError || string(before) != string(after) {
		t.Errorf("second call = %+v, file changed: %v", res, string(before) != string(after))
	}
}

func TestToolRejects(t *testing.T) {
	five := []string{"a", "b", "c", "d", "e"}
	for name, tc := range map[string]struct {
		args any
		want string
	}{
		"no options":          {map[string]any{"question": "Q?", "recommendation": 1}, "0 options"},
		"one option":          {map[string]any{"question": "Q?", "options": []string{"a"}, "recommendation": 1}, "1 options"},
		"too many options":    {map[string]any{"question": "Q?", "options": append(five, "f"), "recommendation": 1}, "6 options"},
		"recommendation zero": {map[string]any{"question": "Q?", "options": five, "recommendation": 0}, "recommendation is 0"},
		"recommendation high": {map[string]any{"question": "Q?", "options": five, "recommendation": 6}, "recommendation is 6"},
		"recommendation text": {map[string]any{"question": "Q?", "options": five, "recommendation": "2"}, "parse the arguments"},
		"no question":         {map[string]any{"question": "  ", "options": five, "recommendation": 1}, "question is empty"},
		"empty option":        {map[string]any{"question": "Q?", "options": []string{"a", " "}, "recommendation": 1}, "option 2 is empty"},
		"two-line option":     {map[string]any{"question": "Q?", "options": []string{"a", "b\nc"}, "recommendation": 1}, "more than one line"},
		"long option":         {map[string]any{"question": "Q?", "options": []string{"a", strings.Repeat("b", MaxOptionSize+1)}, "recommendation": 1}, "longer than"},
		"too large":           {map[string]any{"question": strings.Repeat("q", MaxSize), "options": five, "recommendation": 1}, "larger than"},
		"unknown field":       {map[string]any{"question": "Q?", "options": five, "recommendation": 1, "cc": "@admin"}, "unknown field"},
		"no arguments":        {nil, "question is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			res := newToolClient(t, dir).ask(tc.args)
			if !res.IsError || !strings.Contains(res.Content[0].Text, tc.want) {
				t.Errorf("result = %+v, want an error with %q", res, tc.want)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("wrote %v", entries)
			}
		})
	}
}
