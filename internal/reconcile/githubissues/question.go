package githubissues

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

// marker can't be in a question, because untrusted.Sanitize escapes every HTML comment.
func marker(nonce string) string {
	return "<!-- hl-agents question " + nonce + " -->"
}

func header(agent string) string {
	return fmt.Sprintf("**The `%s` agent has a question about this issue.** "+
		"A collaborator can answer it with a comment that starts with `/answer`, followed by the answer. "+
		"The agent won't work on this issue until then.", agent)
}

const questionLabel = "**Question:** "

const answerHint = "Reply with `/answer <number>` and any extra notes."

// CommentBody returns the comment that asks q, a sanitized question that isn't posted yet.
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

// HasMarker reports whether body is the comment that asked the question marked with nonce.
func HasMarker(body, nonce string) bool {
	return strings.Contains(body, marker(nonce))
}

// QuestionText returns the question as its comment reads now: someone may have edited it to remove a private detail.
func QuestionText(agent, nonce, body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, marker(nonce), "")
	body = strings.TrimPrefix(strings.TrimSpace(body), header(agent))
	body = strings.TrimSuffix(strings.TrimSpace(body), answerHint)
	body = strings.TrimPrefix(strings.TrimSpace(body), questionLabel)
	return untrusted.Sanitize(body)
}
