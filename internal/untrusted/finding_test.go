package untrusted

import (
	"errors"
	"strings"
	"testing"
)

func TestDecodeJSON(t *testing.T) {
	type doc struct {
		Name string `json:"name"`
	}

	t.Run("one object", func(t *testing.T) {
		var got doc
		if err := DecodeJSON([]byte(" {\"name\": \"a\"}\n"), &got); err != nil || got.Name != "a" {
			t.Fatalf("DecodeJSON() = %+v, %v, want name a", got, err)
		}
	})

	for name, raw := range map[string]string{
		"empty":         ``,
		"malformed":     `{"name": `,
		"unknown field": `{"name": "a", "extra": 1}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := DecodeJSON([]byte(raw), &doc{}); err == nil || errors.Is(err, ErrTrailingData) {
				t.Fatalf("DecodeJSON(%q) = %v, want a decoding error", raw, err)
			}
		})
	}

	for name, raw := range map[string]string{
		"second object": `{"name": "a"} {}`,
		"trailing text": `{"name": "a"} text`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := DecodeJSON([]byte(raw), &doc{}); !errors.Is(err, ErrTrailingData) {
				t.Fatalf("DecodeJSON(%q) = %v, want ErrTrailingData", raw, err)
			}
		})
	}
}

func TestCheckFinding(t *testing.T) {
	for _, tt := range []struct {
		name              string
		title, body, path string
		want              string
	}{
		{"no path", "t", "b", "", ""},
		{"multi-line body", "t", "a\nb", "a.go", ""},
		{"at the limits", strings.Repeat("t", MaxTitleSize), strings.Repeat("b", MaxBodySize), strings.Repeat("p", MaxPathSize), ""},
		{"empty title", "", "b", "", "has an empty title"},
		{"multi-line title", "a\nb", "b", "", "has a multi-line title"},
		{"long title", strings.Repeat("t", MaxTitleSize+1), "b", "", "title is longer than 256 bytes"},
		{"empty body", "t", "", "", "has an empty body"},
		{"long body", "t", strings.Repeat("b", MaxBodySize+1), "", "body is longer than 32768 bytes"},
		{"multi-line path", "t", "b", "a\nb", "has a multi-line path"},
		{"long path", "t", "b", strings.Repeat("p", MaxPathSize+1), "path is longer than 512 bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			if err := CheckFinding(tt.title, tt.body, tt.path); err != nil {
				got = err.Error()
			}
			if got != tt.want {
				t.Fatalf("CheckFinding() = %q, want %q", got, tt.want)
			}
		})
	}
}
