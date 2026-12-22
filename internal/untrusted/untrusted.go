// Package untrusted reads files written by untrusted microVM guests and
// cleans, wraps, validates and shortens text that comes from GitHub or from
// agents before it is placed into prompts, comments, issues or labels.
//
// Each helper protects against a specific class of untrusted-input risk:
//   - ReadFile reads a bounded, valid UTF-8 regular file without following
//     symlinks or blocking on special files.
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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

var (
	// ErrNotRegular is returned when the target path is not a regular file.
	ErrNotRegular = errors.New("not a regular file")
	// ErrTooLarge is returned when the file exceeds the caller's size limit.
	ErrTooLarge = errors.New("file is too large")
	// ErrInvalidUTF8 is returned when the file is not valid UTF-8.
	ErrInvalidUTF8 = errors.New("file is not valid UTF-8")
)

// ReadFile returns the content of the file an agent wrote at path, or nil when
// it does not exist. It refuses a symlink or anything else that isn't a
// regular file, a file larger than maxSize bytes, and one that isn't valid
// UTF-8.
func ReadFile(path string, maxSize int) ([]byte, error) {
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
		return nil, fmt.Errorf("%s: %w", path, ErrNotRegular)
	}

	raw, err := io.ReadAll(io.LimitReader(f, int64(maxSize)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxSize {
		return nil, ErrTooLarge
	}
	if !utf8.Valid(raw) {
		return nil, ErrInvalidUTF8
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
	// commentRe matches the start of an HTML comment, which hides text or
	// could forge a hidden marker comment.
	commentRe = regexp.MustCompile(`<!--`)
	// untrustedTagRe matches opening or closing <untrusted-content> tags
	// (including whitespace, line breaks, attributes and unclosed forms) that
	// could break out of a prompt delimiter.
	untrustedTagRe = regexp.MustCompile(`(?i)<[\s\p{Z}]*/*[\s\p{Z}]*untrusted-content[^<>]*>?`)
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
	text = untrustedTagRe.ReplaceAllStringFunc(text, escapeUntrustedTag)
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

// escapeUntrustedTag neutralizes a matched <untrusted-content> tag by escaping
// its opening '<' and, when present, its closing '>'.
func escapeUntrustedTag(match string) string {
	inner := match[1:]
	if strings.HasSuffix(inner, ">") {
		return "&lt;" + inner[:len(inner)-1] + "&gt;"
	}
	return "&lt;" + inner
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
