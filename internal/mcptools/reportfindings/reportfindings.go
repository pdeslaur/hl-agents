// Package reportfindings is the MCP tool an audit agent reports its findings with, which are filed as GitHub issues.
//
// The tool writes the findings to a file in a folder mounted from the host. The agent can write anything there
// without the tool, so the host reads it back with ReadJSON, which checks it again.
package reportfindings

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// Name is the name of the tool.
const Name = "report_findings"

// GuestDir is where a run's findings folder is mounted in the microVM.
const GuestDir = "/run/hl-agents/findings"

// Tool reports all findings of an audit. A later report replaces an earlier one.
var Tool = tool.Tool{
	Name:         Name,
	Description:  description,
	Instructions: Instructions,
	InputSchema:  inputSchema,
	Parse:        parse,
	Dir:          GuestDir,
	FileName:     JSONFileName,
	Succeeded:    "Your findings are reported. hl-agents files them once the session ends. To correct them, report the complete list again.",
	Failed:       "The findings weren't reported",
}

// Instructions tell the agent when to report. hl-agentd adds them to the agent's system prompt, so prompts don't have
// to explain it. The tool's description says how it works.
const Instructions = `You are auditing a folder of a GitHub repository. Report what you find with the ` + Name + ` tool once the audit is done, also when you found nothing: without a report, the audit doesn't count.

Report every problem that is still there in one call, including open findings from earlier audits, with the id they already have. Open findings that you leave out are closed. If the tool returns an error, fix what it says and report again.

The findings are filed as GitHub issues, where anyone who can read the repository's issues can see them. Never include secrets, tokens, credentials, private data or long logs.`

var description = fmt.Sprintf(`Report all findings of your audit, as one complete list. Use an empty list when there are none.

hl-agents files each finding as a GitHub issue once the session ends, and matches it with the open findings of earlier audits by id: it updates those you report again and closes those you leave out. Mentions don't notify anyone.

You can report again to correct a report. The last valid one replaces those before it, and one that returns an error changes nothing. A report has at most %d findings and %d KiB in all.`, MaxFindings, MaxSize>>10)

var inputSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"findings": map[string]any{
			"type":        "array",
			"description": "Every finding of the audit, or an empty list when there are none.",
			"maxItems":    MaxFindings,
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "A short slug that stays the same in later audits, such as missing-lock. Reuse the id of an earlier finding that is still there.",
						"pattern":     idPattern,
					},
					"title": map[string]any{
						"type":        "string",
						"description": "The title of the issue, on one line.",
						"maxLength":   untrusted.MaxTitleSize,
					},
					"body": map[string]any{
						"type":        "string",
						"description": "The problem and how to fix it, in Markdown.",
						"maxLength":   untrusted.MaxBodySize,
					},
					"path": map[string]any{
						"type":        "string",
						"description": "The file or folder with the problem, from the repository's root.",
						"maxLength":   untrusted.MaxPathSize,
					},
				},
				"required":             []string{"id", "title", "body"},
				"additionalProperties": false,
			},
		},
	},
	"required":             []string{"findings"},
	"additionalProperties": false,
}

func parse(args json.RawMessage) ([]byte, error) {
	var r report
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
