package untrusted

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Limits on the text of a finding, in bytes.
const (
	MaxTitleSize = 256
	MaxBodySize  = 32 << 10
	MaxPathSize  = 512
)

// ErrTrailingData is returned for JSON with anything after its first value.
var ErrTrailingData = errors.New("data after the object")

// DecodeJSON decodes the only JSON value in raw into v, and refuses unknown fields. Its errors can repeat text from
// raw.
func DecodeJSON(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ErrTrailingData
	}
	return nil
}

// CheckFinding checks the text of a finding, which the caller sanitizes first. Its errors, such as "has an empty
// body", never repeat the text, and read as the end of a sentence that starts with the finding's name.
func CheckFinding(title, body, path string) error {
	switch {
	case title == "":
		return errors.New("has an empty title")
	case strings.Contains(title, "\n"):
		return errors.New("has a multi-line title")
	case len(title) > MaxTitleSize:
		return fmt.Errorf("title is longer than %d bytes", MaxTitleSize)
	case body == "":
		return errors.New("has an empty body")
	case len(body) > MaxBodySize:
		return fmt.Errorf("body is longer than %d bytes", MaxBodySize)
	case strings.Contains(path, "\n"):
		return errors.New("has a multi-line path")
	case len(path) > MaxPathSize:
		return fmt.Errorf("path is longer than %d bytes", MaxPathSize)
	}
	return nil
}
