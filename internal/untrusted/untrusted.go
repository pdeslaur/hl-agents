// Package untrusted cleans, wraps and shortens text that comes from GitHub
// or from agents before it is placed into prompts, comments, issues or labels.
//
// Each helper protects against a specific class of untrusted-input risk:
//   - Sanitize neutralizes @mentions, HTML comments and control characters in
//     text posted to GitHub or embedded in markdown.
//   - Wrap strips control characters, escapes embedded <untrusted-content>
//     tags, bounds length and wraps text in <untrusted-content> delimiters
//     before it reaches an agent prompt.
//   - URL accepts only bounded HTTP(S) URLs without whitespace or control
//     characters, blocking javascript:/data: links and line/control injection.
//   - Truncate shortens a string to a byte budget without splitting a UTF-8
//     rune, preserving trailing whitespace for callers such as label hashes.
package untrusted

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// mentionRe matches an @ that GitHub could turn into a mention of a user
	// or a team.
	mentionRe = regexp.MustCompile(`@([A-Za-z0-9])`)
	// atEntityRe matches HTML character references to @, which GitHub decodes
	// before it looks for mentions.
	atEntityRe = regexp.MustCompile(`(?i)&(#0*64|#x0*40|commat);?`)
	// commentRe matches the start of an HTML comment, which hides text or
	// could forge a hidden marker comment.
	commentRe = regexp.MustCompile(`<!--`)
	// untrustedTagRe matches opening or closing <untrusted-content> tags that
	// could break out of a prompt delimiter.
	untrustedTagRe = regexp.MustCompile(`(?i)<(/?)untrusted-content>`)
)

// stripControl normalizes CRLF to LF and drops control characters and Unicode
// line/paragraph separators (keeping '\n' and '\t'). This protects against
// terminal escape sequences, NUL bytes and hidden line breaks.
func stripControl(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, text)
}

// Sanitize neutralizes @mentions (including HTML character references to @)
// and HTML comments in text written by an agent or copied from GitHub, and
// drops control characters. The result shows the same text on GitHub while
// preventing unintended notifications, hidden markdown and forged HTML comment
// markers.
func Sanitize(text string) string {
	text = stripControl(text)
	text = atEntityRe.ReplaceAllString(text, "&amp;$1;")
	// A zero-width space after @ keeps the text and breaks the mention.
	text = mentionRe.ReplaceAllString(text, "@\u200b$1")
	text = commentRe.ReplaceAllString(text, "&lt;!--")
	return strings.TrimSpace(text)
}

// Wrap strips control characters, escapes embedded <untrusted-content> tags,
// bounds text to maxBytes on a UTF-8 rune boundary (trimming trailing space
// before appending "… [truncated]"), and wraps non-empty text in
// <untrusted-content>...</untrusted-content>. It protects prompts against
// delimiter breakout, control-character injection and unbounded untrusted text.
func Wrap(text string, maxBytes int) string {
	text = strings.TrimSpace(stripControl(text))
	if text == "" {
		return ""
	}
	text = untrustedTagRe.ReplaceAllString(text, "&lt;${1}untrusted-content&gt;")
	if maxBytes > 0 && len(text) > maxBytes {
		const suffix = "… [truncated]"
		limit := maxBytes - len(suffix)
		if limit < 0 {
			limit = 0
		}
		text = strings.TrimRightFunc(Truncate(text, limit), unicode.IsSpace) + suffix
	}
	return "<untrusted-content>" + text + "</untrusted-content>"
}

// Truncate shortens s to at most maxBytes without splitting a multi-byte UTF-8
// rune. It does not trim trailing whitespace. It protects byte-bounded fields
// (such as GitHub labels and prompt excerpts) against producing invalid UTF-8.
func Truncate(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// URL validates and trims an untrusted URL, returning "" unless it is an
// http:// or https:// URL of at most 1024 bytes with no embedded whitespace or
// control characters. It protects against non-HTTP(S) schemes (such as
// javascript: or data:) and control/newline injection.
func URL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 1024 {
		return ""
	}
	if !strings.HasPrefix(raw, "https://") && !strings.HasPrefix(raw, "http://") {
		return ""
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return ""
		}
	}
	return raw
}
