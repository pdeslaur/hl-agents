// Package untrusted reads files written by microVM guests, and makes text from GitHub or agents safe to put into
// prompts, comments, issues or labels.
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

// ReadFile returns the content of the file an agent wrote at path, or nil when it doesn't exist. It refuses
// symlinks, special files (without blocking on them), files larger than maxSize bytes and invalid UTF-8.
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
	// mentionRe matches an @ that GitHub could turn into a mention of a user or a team.
	mentionRe = regexp.MustCompile(`@([A-Za-z0-9])`)
	// atEntityRe matches character references to @, which GitHub decodes before it looks for mentions.
	atEntityRe = regexp.MustCompile(`(?i)&(#0*64|#x0*40|commat);?`)
	// commentRe matches the start of an HTML comment, which hides text or could forge a hidden marker.
	commentRe = regexp.MustCompile(`<!--`)
	// untrustedTagRe matches every form of the tag, even unclosed, that could break out of a prompt delimiter.
	untrustedTagRe = regexp.MustCompile(`(?i)<[\s\p{Z}]*/*[\s\p{Z}]*untrusted-content[^<>]*>?`)
)

// stripControl drops terminal escape sequences, NUL bytes and hidden line breaks, but keeps '\n' and '\t'.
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

// Line puts text on one line, without control or invisible formatting characters, and shortens it to at most
// maxBytes.
func Line(text string, maxBytes int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, stripControl(text))
	return strings.TrimSpace(Truncate(strings.Join(strings.Fields(text), " "), maxBytes))
}

// Sanitize neutralizes @mentions, HTML comments and control characters in text for GitHub, which still shows
// the same text.
func Sanitize(text string) string {
	text = stripControl(text)
	text = atEntityRe.ReplaceAllString(text, "&amp;$1;")
	// A zero-width space after @ keeps the text and breaks the mention.
	text = mentionRe.ReplaceAllString(text, "@\u200b$1")
	text = commentRe.ReplaceAllString(text, "&lt;!--")
	return strings.TrimSpace(text)
}

// Wrap puts text in <untrusted-content> tags for a prompt. It bounds text to maxBytes, drops control characters
// and escapes tags inside it that could end the wrapper early. Empty text stays empty.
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

func escapeUntrustedTag(match string) string {
	inner := match[1:]
	if strings.HasSuffix(inner, ">") {
		return "&lt;" + inner[:len(inner)-1] + "&gt;"
	}
	return "&lt;" + inner
}

// Truncate shortens s to at most maxBytes without splitting a rune. It keeps trailing whitespace, for callers
// such as label hashes.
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

// installationTokenRe matches the GitHub tokens that runs get.
var installationTokenRe = regexp.MustCompile(`ghs_\w{16,}`)

// HasGuestToken reports whether text has a run's GitHub token, or any token like it when token is empty: it isn't
// saved, so it's unknown once hl-agentd has restarted.
func HasGuestToken(text, token string) bool {
	if token == "" {
		return installationTokenRe.MatchString(text)
	}
	return strings.Contains(text, token)
}

// URL returns raw trimmed, or "" unless it's an http:// or https:// URL of at most 1024 bytes without whitespace
// or control characters. That blocks javascript: and data: links and line injection.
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
