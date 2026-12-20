package question

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// JSONFileName is the file the agent writes a question with options to, in
// GuestDir. It's read before FileName.
const JSONFileName = "question.json"

// Limits on the options of a question in JSONFileName.
const (
	MinOptions = 2
	MaxOptions = 5
	// MaxOptionSize is the longest option, in bytes.
	MaxOptionSize = 300
)

// Draft is a question as an agent wrote it, before it's sanitized. A question
// from FileName has no options.
type Draft struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
	// Recommendation is the number of the recommended option, from 1.
	Recommendation int `json:"recommendation"`
}

// ReadJSON returns the question with options in dir, or nil when there's
// none. It reads the file as ReadFile does, and refuses one that isn't a
// single JSON object with a question, MinOptions to MaxOptions options of one
// line each, and the number of one of them as its recommendation.
func ReadJSON(dir string) (*Draft, error) {
	raw, err := readUntrusted(filepath.Join(dir, JSONFileName))
	if raw == nil || err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var d Draft
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("parse %s: %w", JSONFileName, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: data after the object", JSONFileName)
	}
	d.Question = strings.TrimSpace(d.Question)
	if d.Question == "" {
		return nil, errors.New("the question is empty")
	}
	if n := len(d.Options); n < MinOptions || n > MaxOptions {
		return nil, fmt.Errorf("the question has %d options, want %d to %d", n, MinOptions, MaxOptions)
	}
	for i, o := range d.Options {
		o = strings.TrimSpace(o)
		switch {
		case o == "":
			return nil, fmt.Errorf("option %d is empty", i+1)
		case len(o) > MaxOptionSize:
			return nil, fmt.Errorf("option %d is longer than %d bytes", i+1, MaxOptionSize)
		case strings.ContainsAny(o, "\r\n"):
			return nil, fmt.Errorf("option %d has more than one line", i+1)
		}
		d.Options[i] = o
	}
	if d.Recommendation < 1 || d.Recommendation > len(d.Options) {
		return nil, fmt.Errorf("the recommendation is %d, want an option number from 1 to %d", d.Recommendation, len(d.Options))
	}
	return &d, nil
}

// Contains reports whether s appears in any of d's fields.
func (d Draft) Contains(s string) bool {
	if strings.Contains(d.Question, s) {
		return true
	}
	for _, o := range d.Options {
		if strings.Contains(o, s) {
			return true
		}
	}
	return false
}

// Sanitize returns d with every field sanitized, and an error when the
// question or one of its options is left empty.
func (d Draft) Sanitize() (Draft, error) {
	out := Draft{Question: Sanitize(d.Question), Recommendation: d.Recommendation}
	if out.Question == "" {
		return Draft{}, errors.New("the question is empty")
	}
	for i, o := range d.Options {
		o = Sanitize(o)
		if o == "" {
			return Draft{}, fmt.Errorf("option %d is empty", i+1)
		}
		out.Options = append(out.Options, o)
	}
	return out, nil
}
