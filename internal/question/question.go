// Package question posts the question an agent asked on the GitHub issue it
// works on, and reads the answer back from the issue's comments.
//
// The agent asks with the tool in the askquestion package. What it wrote is
// untrusted: it's sanitized to neutralize what could notify people or hide
// text before the question is posted.
package question

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// NewNonce returns a random token that marks one question's comment.
func NewNonce() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// marker is the hidden line that identifies a question's comment. Questions
// can't contain it, because untrusted.Sanitize escapes every HTML comment.
func marker(nonce string) string {
	return "<!-- hl-agents question " + nonce + " -->"
}

func header(agent string) string {
	return fmt.Sprintf("**The `%s` agent has a question about this issue.** "+
		"A collaborator can answer it with a comment that starts with `/answer`, followed by the answer. "+
		"The agent won't work on this issue until then.", agent)
}

// questionLabel starts the question in a comment that lists options.
const questionLabel = "**Question:** "

// answerHint ends the options in a comment that lists them.
const answerHint = "Reply with `/answer <number>` and any extra notes."

// CommentBody returns the comment that asks q, a sanitized question that
// isn't posted yet. It numbers q's options, if it has any, and marks the
// recommended one.
func CommentBody(q Question) string {
	text := q.Text
	if len(q.Options) > 0 {
		var b strings.Builder
		b.WriteString(questionLabel + q.Text + "\n\n")
		for i, o := range q.Options {
			fmt.Fprintf(&b, "%d. %s", i+1, o)
			if i+1 == q.Recommendation {
				b.WriteString(" (recommended)")
			}
			b.WriteString("\n")
		}
		b.WriteString("\n" + answerHint)
		text = b.String()
	}
	return header(q.Agent) + "\n\n" + text + "\n\n" + marker(q.Nonce) + "\n"
}

// HasMarker reports whether body is the comment that asked the question
// marked with nonce.
func HasMarker(body, nonce string) bool {
	return strings.Contains(body, marker(nonce))
}

// TextOf returns the question shown in a question comment, as it reads now:
// someone with access to the repository may have edited it, for instance to
// remove a private detail.
func TextOf(agent, nonce, body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, marker(nonce), "")
	body = strings.TrimPrefix(strings.TrimSpace(body), header(agent))
	body = strings.TrimSuffix(strings.TrimSpace(body), answerHint)
	body = strings.TrimPrefix(strings.TrimSpace(body), questionLabel)
	return untrusted.Sanitize(body)
}
