// Package askquestion is the MCP tool an agent asks one question with, on the GitHub issue it works on.
//
// The tool writes the question to a file in a folder mounted from the host. The agent can write anything there
// without the tool, so the host reads it back with ReadJSON, which checks it again.
package askquestion

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
)

// Name is the name of the tool.
const Name = "ask_question"

// GuestDir is where a run's question folder is mounted in the microVM.
const GuestDir = "/run/hl-agents/question"

// Tool asks a question.
var Tool = tool.Tool{
	Name:          Name,
	Description:   description,
	Instructions:  Instructions,
	InputSchema:   inputSchema,
	Parse:         parse,
	Dir:           GuestDir,
	FileName:      JSONFileName,
	EndsSession:   true,
	Succeeded:     "Your question is asked. hl-agents posts it on the issue.",
	Failed:        "The question wasn't asked",
	AlreadyCalled: "you already asked a question in this run",
}

// Instructions tell the agent when to ask a question. hl-agentd adds them to the agent's system prompt, so
// prompts don't have to explain it. The tool's description says how it works.
const Instructions = `You are working on a GitHub issue, and you can ask its maintainers one question about it with the ` + Name + ` tool.

Ask only when you can't go on without a decision that's theirs to make, such as a choice between designs or a scope you'd otherwise guess at. Don't ask about something you can find out from the code, the issue or the tools you have. Ask one question only: say what you found, list the options and give your recommendation. Then stop working on the issue and end the session, without pushing or opening a pull request.

The question is posted as a comment on the issue, where anyone who can read the issue can see it. Never include secrets, tokens, credentials, private data or long logs.

When a maintainer answers, a fresh run starts on the issue, and the answer is in the issue's description under "## Decisions". Follow the decisions recorded there.`

const description = `Ask the maintainers of the GitHub issue you're working on one question, when you can't go on without a decision that's theirs to make.

Give the question in Markdown, with what you found and why you need a decision; 2 to 5 options of one line each, without numbers; and the number of the option you recommend, counted from 1.

hl-agents posts the question as a comment on the issue, with the options numbered and your recommendation marked, where anyone who can read the issue can see it. Mentions don't notify anyone. You can ask once per run. When a maintainer answers, a fresh run starts on the issue, with the answer in the issue's description under "## Decisions".`

var inputSchema = map[string]any{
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

func parse(args json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	var d Draft
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("parse the arguments: %w", err)
	}
	if err := d.Check(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxSize {
		return nil, ErrTooLarge
	}
	return raw, nil
}
