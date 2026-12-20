// Package question lets an agent ask one question on the GitHub issue it
// works on, and reads the answer back from the issue's comments.
//
// The agent writes its question to a file in a folder mounted from the host.
// Everything it writes is untrusted: this package reads the file only if it's
// a regular file, caps its size and neutralizes what could notify people or
// hide text before the question is posted.
package question

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// GuestDir is where a run's question folder is mounted in the microVM.
const GuestDir = "/run/hl-agents/question"

// FileName is the file the agent writes its question to, in GuestDir.
const FileName = "question.md"

// GuestFile is the full path of the question file in the microVM. Runs get it
// as $HL_AGENTS_QUESTION_FILE.
const GuestFile = GuestDir + "/" + FileName

// EnvVar is the variable that tells the agent where to write its question.
const EnvVar = "HL_AGENTS_QUESTION_FILE"

// Instructions tell the agent how to ask a question. hl-agentd adds them to
// the agent's system prompt, so prompts don't have to explain it.
const Instructions = `You are working on a GitHub issue, and you can ask its maintainers one question about it.

Ask only when you can't go on without a decision that's theirs to make, such as a choice between designs or a scope you'd otherwise guess at. Don't ask about something you can find out from the code, the issue or the tools you have.

To ask, write the question in Markdown to the file named by the ` + EnvVar + ` environment variable (` + GuestFile + `). Write it to another file in the same folder first, then rename it, so it's never read half-written. Keep it under 8 KiB and ask one question only: say what you found, list the options and give your recommendation. Then stop working on the issue and end the session, without pushing or opening a pull request.

hl-agents posts the question as a comment on the issue, where anyone who can read the issue can see it. Never include secrets, tokens, credentials, private data or long logs. Mentions don't notify anyone.

When a maintainer answers, a fresh run starts on the issue, and the answer is in the issue's description under "## Decisions". Follow the decisions recorded there.`

// MaxSize is the largest question file that's posted, in bytes.
const MaxSize = 8 << 10

// ErrTooLarge is returned for a question file over MaxSize.
var ErrTooLarge = fmt.Errorf("question is larger than %d bytes", MaxSize)

// ReadFile returns the question in dir, or "" when there's none. It refuses a
// symlink or anything else that isn't a regular file, and a file over MaxSize.
func ReadFile(dir string) (string, error) {
	raw, err := readUntrusted(filepath.Join(dir, FileName))
	if raw == nil || err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// readUntrusted returns the content of the file an agent wrote at path, or
// nil when there's none. It refuses a symlink or anything else that isn't a
// regular file, a file over MaxSize and one that isn't UTF-8.
func readUntrusted(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxSize+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxSize {
		return nil, ErrTooLarge
	}
	if !utf8.Valid(raw) {
		return nil, errors.New("question is not valid UTF-8")
	}
	return raw, nil
}

var (
	// mentionRe matches an @ that GitHub could turn into a mention of a user
	// or a team.
	mentionRe = regexp.MustCompile(`@([A-Za-z0-9])`)
	// atEntityRe matches HTML character references to @, which GitHub decodes
	// before it looks for mentions.
	atEntityRe = regexp.MustCompile(`(?i)&(#0*64|#x0*40|commat);?`)
	// commentRe matches the start of an HTML comment, which hides text.
	commentRe = regexp.MustCompile(`<!--`)
)

// Sanitize neutralizes @mentions and HTML comments in text written by an
// agent or copied from a comment, and drops control characters. The result
// shows the same text on GitHub.
func Sanitize(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, text)
	text = atEntityRe.ReplaceAllString(text, "&amp;$1;")
	// A zero-width space after @ keeps the text and breaks the mention.
	text = mentionRe.ReplaceAllString(text, "@\u200b$1")
	text = commentRe.ReplaceAllString(text, "&lt;!--")
	return strings.TrimSpace(text)
}

// NewNonce returns a random token that marks one question's comment.
func NewNonce() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// marker is the hidden line that identifies a question's comment. Questions
// can't contain it, because Sanitize escapes every HTML comment.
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
	return Sanitize(body)
}
