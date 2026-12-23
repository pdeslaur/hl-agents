// Package reportreview is the MCP tool a review agent reports its review with, which is published as a GitHub check.
//
// The tool writes the review to a file in a folder mounted from the host. The agent can write anything there without
// the tool, so the host reads it back with ReadFile, which checks it again.
package reportreview

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// Name is the name of the tool.
const Name = "report_review"

// GuestDir is where a run's review folder is mounted in the microVM.
const GuestDir = "/run/hl-agents/review"

// Tool reports the review of a pull request. A later report replaces an earlier one.
var Tool = tool.Tool{
	Name:         Name,
	Description:  description,
	Instructions: Instructions,
	InputSchema:  inputSchema,
	Parse:        parse,
	Dir:          GuestDir,
	FileName:     FileName,
	Succeeded:    "Your review is reported. hl-agents publishes it once the session ends. To correct it, report the complete review again.",
	Failed:       "The review wasn't reported",
}

// Instructions tell the agent when to report. hl-agentd adds them to the agent's system prompt, so prompts don't have
// to explain it. The tool's description says how it works.
const Instructions = `You are reviewing a commit of a GitHub pull request. Report your review with the ` + Name + ` tool once it's done, also when you found nothing: without a report, the review doesn't count.

Report every finding in one call. Set blocking only for problems that must be fixed before the merge, because one of them makes the review fail. A review without blocking findings passes, so don't report one if you couldn't review the changes. If the tool returns an error, fix what it says and report again.

The review is published as a check on the commit, where anyone who can read the repository can see it. Never include secrets, tokens, credentials, private data or long logs.`

var description = fmt.Sprintf(`Report your complete review of the pull request. Use an empty list of findings when there are none.

hl-agents publishes the review as a check on the commit once the session ends. The check fails if a finding is blocking, and passes otherwise. Findings on lines that the pull request changes also show next to those lines. Mentions don't notify anyone.

You can report again to correct a report. The last valid one replaces those before it, and one that returns an error changes nothing. A report has at most %d findings and %d KiB in all.`, MaxFindings, MaxSize>>10)

var inputSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"summary": map[string]any{
			"type":        "string",
			"description": "The outcome of the review in a few sentences, in Markdown. Without it, the check counts the findings.",
			"maxLength":   MaxSummarySize,
		},
		"findings": map[string]any{
			"type":        "array",
			"description": "Every finding of the review, or an empty list when there are none.",
			"maxItems":    MaxFindings,
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title": map[string]any{
						"type":        "string",
						"description": "The problem in a few words, on one line.",
						"maxLength":   untrusted.MaxTitleSize,
					},
					"body": map[string]any{
						"type":        "string",
						"description": "The problem and how to fix it, in Markdown.",
						"maxLength":   untrusted.MaxBodySize,
					},
					"path": map[string]any{
						"type":        "string",
						"description": "The file with the problem, from the repository's root.",
						"maxLength":   untrusted.MaxPathSize,
					},
					"line": map[string]any{
						"type":        "integer",
						"description": "The line with the problem in the reviewed commit. It needs a path.",
						"minimum":     0,
					},
					"blocking": map[string]any{
						"type":        "boolean",
						"description": "Whether the problem must be fixed before the merge. False when it's left out.",
					},
				},
				"required":             []string{"title", "body"},
				"additionalProperties": false,
			},
		},
	},
	"required":             []string{"findings"},
	"additionalProperties": false,
}

func parse(args json.RawMessage) ([]byte, error) {
	var r Review
	if err := untrusted.DecodeJSON(args, &r); err != nil {
		return nil, fmt.Errorf("parse the arguments: %w", err)
	}
	if _, err := r.sanitize(); err != nil {
		return nil, err
	}
	// Not json.Marshal, which makes code longer by escaping <, > and &.
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	if raw.Len() > MaxSize {
		return nil, ErrTooLarge
	}
	return raw.Bytes(), nil
}
