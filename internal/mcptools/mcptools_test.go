package mcptools

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportreview"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
)

type client struct {
	t *testing.T
	*mcp.ClientSession
}

// connect returns a client of a server with the ask_question tool, which writes to dir.
func connect(t *testing.T, dir string) client {
	t.Helper()
	return connectTo(t, dir, askquestion.Tool)
}

// connectTo returns a client of a server with only tl, which writes to dir.
func connectTo(t *testing.T, dir string, tl tool.Tool) client {
	t.Helper()
	tl.Dir = dir
	serverSide, clientSide := mcp.NewInMemoryTransports()
	server, err := newServer([]tool.Tool{tl}).Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		session.Close()
		server.Wait()
	})
	return client{t, session}
}

func (c client) ask(args any) *mcp.CallToolResult {
	c.t.Helper()
	return c.call("ask_question", args)
}

func (c client) call(name string, args any) *mcp.CallToolResult {
	c.t.Helper()
	res, err := c.CallTool(c.t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		c.t.Fatalf("CallTool() = %v, want a result", err)
	}
	if len(res.Content) != 1 {
		c.t.Fatalf("result has %d contents, want 1", len(res.Content))
	}
	return res
}

func text(res *mcp.CallToolResult) string {
	if c, ok := res.Content[0].(*mcp.TextContent); ok {
		return c.Text
	}
	return ""
}

func TestServerListsTool(t *testing.T) {
	c := connect(t, t.TempDir())
	if got := c.InitializeResult().ServerInfo.Name; got != "hl-agents" {
		t.Errorf("server name = %q, want hl-agents", got)
	}
	list, err := c.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 1 {
		t.Fatalf("got %d tools, want 1", len(list.Tools))
	}
	got := list.Tools[0]
	schema, _ := got.InputSchema.(map[string]any)
	required, _ := schema["required"].([]any)
	if got.Name != "ask_question" || schema["type"] != "object" || len(required) != 3 || !strings.Contains(got.Description, "## Decisions") {
		t.Errorf("tool = %+v, want ask_question with three required fields", got)
	}
}

func TestServeRejectsNames(t *testing.T) {
	for name, tc := range map[string]struct {
		names []string
		want  string
	}{
		"none":    {nil, "no tool named"},
		"unknown": {[]string{"ask_question", "other"}, `unknown tool "other"`},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Serve(t.Context(), tc.names); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Serve(%q) = %v, want %q", tc.names, err, tc.want)
			}
		})
	}
}

func TestToolAsks(t *testing.T) {
	dir := t.TempDir()
	c := connect(t, dir)
	res := c.ask(map[string]any{
		"question":       "How should the config be shared with the guest?",
		"options":        []string{"Mount the config folder read-only", " Bake it into the images ", "Fetch it at startup"},
		"recommendation": 2,
	})
	if res.IsError {
		t.Fatalf("valid call failed: %s", text(res))
	}
	// The host reads what the tool wrote, and posts the numbered options.
	d, err := askquestion.ReadJSON(dir)
	if err != nil || d == nil {
		t.Fatalf("ReadJSON() = %v, %v", d, err)
	}
	got := githubissues.CommentBody(githubissues.Question{Agent: "issues", Nonce: "n", Text: d.Question, Options: d.Options, Recommendation: d.Recommendation})
	if !strings.Contains(got, "1. Mount the config folder read-only\n2. Bake it into the images (recommended)\n3. Fetch it at startup\n") {
		t.Errorf("comment = %s", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("folder holds %v, want only %s", entries, askquestion.JSONFileName)
	}

	// One question per run.
	before, _ := os.ReadFile(filepath.Join(dir, askquestion.JSONFileName))
	res = c.ask(map[string]any{"question": "Another?", "options": []string{"a", "b"}, "recommendation": 1})
	after, _ := os.ReadFile(filepath.Join(dir, askquestion.JSONFileName))
	if !res.IsError || string(before) != string(after) {
		t.Errorf("second call = %q (IsError %v), file changed: %v", text(res), res.IsError, string(before) != string(after))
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
		"long option":         {map[string]any{"question": "Q?", "options": []string{"a", strings.Repeat("b", askquestion.MaxOptionSize+1)}, "recommendation": 1}, "longer than"},
		"too large":           {map[string]any{"question": strings.Repeat("q", askquestion.MaxSize), "options": five, "recommendation": 1}, "larger than"},
		"unknown field":       {map[string]any{"question": "Q?", "options": five, "recommendation": 1, "cc": "@admin"}, "unknown field"},
		"no arguments":        {nil, "question is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			res := connect(t, dir).ask(tc.args)
			if !res.IsError || !strings.Contains(text(res), tc.want) {
				t.Errorf("result = %q (IsError %v), want an error with %q", text(res), res.IsError, tc.want)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("wrote %v", entries)
			}
		})
	}
}

func TestToolAsksAgainAfterError(t *testing.T) {
	dir := t.TempDir()
	c := connect(t, dir)
	if res := c.ask(map[string]any{"question": "Q?", "options": []string{"a"}, "recommendation": 1}); !res.IsError {
		t.Fatalf("invalid call = %q, want an error", text(res))
	}
	if res := c.ask(map[string]any{"question": "Q?", "options": []string{"a", "b"}, "recommendation": 1}); res.IsError {
		t.Errorf("valid call after an invalid one = %q, want no error", text(res))
	}
}

func TestToolAsksOnceConcurrently(t *testing.T) {
	dir := t.TempDir()
	c := connect(t, dir)
	type answer struct {
		question string
		res      *mcp.CallToolResult
		err      error
	}
	answers := make(chan answer)
	questions := []string{"First?", "Second?"}
	for _, q := range questions {
		go func() {
			res, err := c.CallTool(t.Context(), &mcp.CallToolParams{
				Name:      "ask_question",
				Arguments: map[string]any{"question": q, "options": []string{"a", "b"}, "recommendation": 1},
			})
			answers <- answer{q, res, err}
		}()
	}
	var asked []string
	for range questions {
		a := <-answers
		if a.err != nil {
			t.Errorf("CallTool(%q) = %v", a.question, a.err)
		} else if !a.res.IsError {
			asked = append(asked, a.question)
		}
	}
	d, err := askquestion.ReadJSON(dir)
	if err != nil || d == nil {
		t.Fatalf("ReadJSON() = %v, %v, want a question", d, err)
	}
	if len(asked) != 1 || asked[0] != d.Question {
		t.Errorf("succeeded = %q, file holds %q, want only that one to succeed", asked, d.Question)
	}
}

func finding(id, body string) map[string]any {
	return map[string]any{"id": id, "title": "Lock the map", "body": body}
}

// TestToolReportsAgain makes calls in one run, and checks what the host reads after each.
func TestToolReportsAgain(t *testing.T) {
	dir := t.TempDir()
	c := connectTo(t, dir, reportfindings.Tool)
	for _, step := range []struct {
		name     string
		findings []any
		wantErr  string
		wantIDs  []string
	}{
		{"invalid", []any{finding("missing-lock", " ")}, `The findings weren't reported: finding "missing-lock" has an empty body`, nil},
		{"valid after invalid", []any{finding("missing-lock", "Two requests write to it.")}, "", []string{"missing-lock"}},
		{"valid after valid", []any{finding("a", "A."), finding("b", "B.")}, "", []string{"a", "b"}},
		{"invalid after valid", []any{finding("c", "C."), finding("c", "C.")}, `The findings weren't reported: duplicate finding id "c"`, []string{"a", "b"}},
		{"no findings", []any{}, "", []string{}},
	} {
		res := c.call("report_findings", map[string]any{"findings": step.findings})
		if res.IsError != (step.wantErr != "") || step.wantErr != "" && text(res) != step.wantErr {
			t.Errorf("%s: result = %q (IsError %v), want error %q", step.name, text(res), res.IsError, step.wantErr)
		}
		got, err := reportfindings.ReadJSON(dir)
		if err != nil {
			t.Fatalf("%s: ReadJSON() = %v, want no error", step.name, err)
		}
		var ids []string
		if got != nil {
			ids = []string{}
		}
		for _, f := range got {
			ids = append(ids, f.ID)
		}
		if !slices.Equal(ids, step.wantIDs) || (ids == nil) != (step.wantIDs == nil) {
			t.Errorf("%s: host reads %#v, want %#v", step.name, ids, step.wantIDs)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("folder holds %v, want only %s", entries, reportfindings.JSONFileName)
	}
}

// TestToolReportsReviewAgain makes calls in one run, and checks what the host reads after each.
func TestToolReportsReviewAgain(t *testing.T) {
	dir := t.TempDir()
	c := connectTo(t, dir, reportreview.Tool)
	race := map[string]any{"title": "Race", "body": "Lock it.", "path": "a.go", "line": 2, "blocking": true}
	noPath := map[string]any{"title": "Race", "body": "Lock it.", "line": 2}
	if got, err := reportreview.ReadFile(dir, ""); got != nil || err != nil {
		t.Fatalf("before a call: ReadFile() = %+v, %v, want nil, nil", got, err)
	}
	for _, step := range []struct {
		name    string
		args    map[string]any
		wantErr string
		want    *reportreview.Review
	}{
		{"invalid", map[string]any{"findings": []any{race, race, noPath}}, "The review wasn't reported: finding 3 sets a line number without a path", nil},
		{"valid after invalid", map[string]any{"findings": []any{race}}, "",
			&reportreview.Review{Findings: []reportreview.Finding{{Title: "Race", Body: "Lock it.", Path: "a.go", Line: 2, Blocking: true}}}},
		{"valid after valid", map[string]any{"summary": "Looks good.", "findings": []any{}}, "",
			&reportreview.Review{Summary: "Looks good.", Findings: []reportreview.Finding{}}},
		{"invalid after valid", map[string]any{"summary": "Broken."}, "The review wasn't reported: the findings array is missing",
			&reportreview.Review{Summary: "Looks good.", Findings: []reportreview.Finding{}}},
	} {
		res := c.call(reportreview.Name, step.args)
		if res.IsError != (step.wantErr != "") || step.wantErr != "" && text(res) != step.wantErr {
			t.Errorf("%s: result = %q (IsError %v), want error %q", step.name, text(res), res.IsError, step.wantErr)
		}
		got, err := reportreview.ReadFile(dir, "")
		if err != nil || !reflect.DeepEqual(got, step.want) {
			t.Errorf("%s: host reads %+v, %v, want %+v", step.name, got, err, step.want)
		}
	}
}
