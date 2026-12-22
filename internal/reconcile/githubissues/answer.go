package githubissues

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// answerCommand starts a comment that answers an open question.
const answerCommand = "/answer"

// trustedAssociations are the author associations whose answers count.
var trustedAssociations = map[string]bool{
	"OWNER":        true,
	"MEMBER":       true,
	"COLLABORATOR": true,
}

// ParseAnswer returns the answer in a comment body that starts with /answer,
// and false when it doesn't start with it or the answer is empty.
func ParseAnswer(body string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimLeft(body, " \t\r\n"), answerCommand)
	if !ok {
		return "", false
	}
	if rest != "" && !strings.ContainsRune(" \t\r\n", rune(rest[0])) {
		// Such as /answers or /answer: without a space.
		return "", false
	}
	answer := strings.TrimSpace(rest)
	return answer, answer != ""
}

// Chosen returns the answer to record for answer, a reply to a question
// with options. An answer that starts with the number of one of the options,
// such as "2 keep it small", becomes "Option 2: <its text>", followed by the
// rest of the answer in a paragraph of its own. Any other answer is returned
// as it is.
func Chosen(answer string, options []string) string {
	num, rest := answer, ""
	if i := strings.IndexAny(answer, " \t\r\n"); i >= 0 {
		num, rest = answer[:i], strings.TrimSpace(answer[i:])
	}
	if strings.Trim(num, "0123456789") != "" {
		// Such as "+2" or "2.", which strconv.Atoi would take or refuse.
		return answer
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 1 || n > len(options) {
		return answer
	}
	chosen := fmt.Sprintf("Option %d: %s", n, options[n-1])
	if rest != "" {
		chosen += "\n\n" + rest
	}
	return chosen
}

// FindAnswer returns the first comment that answers the question asked in
// the comment with id askedID at askedAt, or nil. An answer must start with
// /answer, come from the repository's owner, a member of its organization or
// a collaborator, and be posted after the question.
func FindAnswer(comments []github.Comment, askedID int64, askedAt time.Time) *github.Comment {
	var best *github.Comment
	for i := range comments {
		c := &comments[i]
		if c.ID <= askedID || c.CreatedAt.Before(askedAt) {
			continue
		}
		if !trustedAssociations[strings.ToUpper(c.AuthorAssociation)] {
			continue
		}
		if _, ok := ParseAnswer(c.Body); !ok {
			continue
		}
		if best == nil || c.ID < best.ID {
			best = c
		}
	}
	return best
}

// decisionsHeading is the section of the issue body that records answers.
const decisionsHeading = "## Decisions"

// Decision is one answered question, as recorded in the issue body.
type Decision struct {
	Question    string
	QuestionURL string
	Answer      string
	AnswerURL   string
	Author      string
}

func quote(text, nl string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l
		}
	}
	return strings.Join(lines, nl)
}

func (d Decision) markdown(nl string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Question** ([comment](%s)):%s%s", d.QuestionURL, nl, nl)
	b.WriteString(quote(untrusted.Sanitize(d.Question), nl))
	fmt.Fprintf(&b, "%s%s**Answer** from `%s` ([comment](%s)):%s%s", nl, nl, d.Author, d.AnswerURL, nl, nl)
	b.WriteString(quote(untrusted.Sanitize(d.Answer), nl))
	return b.String()
}

// HasDecision reports whether body already records the answer at answerURL.
func HasDecision(body, answerURL string) bool {
	return answerURL != "" && strings.Contains(body, "([comment]("+answerURL+"))")
}

// AddDecision returns body with d added under its "## Decisions" heading,
// which it creates if there's none. The heading goes in the visible part of
// the body, above the first collapsed <details> section, and the rest of the
// body is kept as it is.
func AddDecision(body string, d Decision) string {
	nl := "\n"
	if strings.Contains(body, "\r\n") {
		nl = "\r\n"
	}
	entry := d.markdown(nl)

	lines := strings.SplitAfter(body, "\n")
	// offsets[i] is where line i starts in body.
	offsets := make([]int, len(lines)+1)
	for i, l := range lines {
		offsets[i+1] = offsets[i] + len(l)
	}

	visibleEnd := len(body)
	heading, sectionEnd := -1, -1
	var fence string
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if fence != "" {
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fence = t[:3]
			continue
		}
		if strings.HasPrefix(strings.ToLower(t), "<details") {
			visibleEnd = offsets[i]
			break
		}
		if heading < 0 {
			if strings.EqualFold(strings.TrimRight(t, " #"), decisionsHeading) {
				heading = i
			}
			continue
		}
		if sectionEnd < 0 && (strings.HasPrefix(t, "# ") || strings.HasPrefix(t, "## ")) {
			sectionEnd = offsets[i]
		}
	}

	if heading >= 0 {
		end := visibleEnd
		if sectionEnd >= 0 {
			end = sectionEnd
		}
		before := strings.TrimRight(body[:end], " \t\r\n")
		return before + nl + nl + entry + nl + nl + body[end:]
	}
	before := strings.TrimRight(body[:visibleEnd], " \t\r\n")
	section := decisionsHeading + nl + nl + entry + nl
	if before != "" {
		section = before + nl + nl + section
	}
	if visibleEnd < len(body) {
		section += nl
	}
	return section + body[visibleEnd:]
}
