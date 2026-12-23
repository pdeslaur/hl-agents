package githubpaths

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
)

func TestEncodeDecodeFinding(t *testing.T) {
	cases := []struct {
		name    string
		finding reportfindings.Finding
		prefix  string
		suffix  string
	}{
		{
			name: "basic",
			finding: reportfindings.Finding{
				ID:    "question-readuntrusted-dup",
				Title: "Deduplicate readUntrusted",
				Body:  "Details here.",
				Path:  "internal/question",
			},
			prefix: "Details here.\n\n",
			suffix: "\n",
		},
		{
			name: "without path",
			finding: reportfindings.Finding{
				ID:    "repo-wide",
				Title: "Check workflows",
				Body:  "Something to check.",
			},
			prefix: "Something to check.\n\n",
		},
		{
			name: "body with comment closer and dashes",
			finding: reportfindings.Finding{
				ID:    "html-comment-break",
				Title: "Handle --> and -- in markdown",
				Body:  "Watch out for --> closing comments, --- rules, <!-- opens, and a > b.",
				Path:  "internal/findings",
			},
			prefix: "Watch out for --> closing comments.\n\n",
			suffix: "\nFooter text.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			comment, err := EncodeFinding(tc.finding)
			if err != nil {
				t.Fatalf("EncodeFinding() err = %v", err)
			}
			if !strings.HasPrefix(comment, commentPrefix) || !strings.HasSuffix(comment, commentSuffix) {
				t.Fatalf("EncodeFinding() = %q, missing comment wrapper", comment)
			}
			inner := strings.TrimSuffix(strings.TrimPrefix(comment, commentPrefix), commentSuffix)
			if strings.Contains(inner, "--") {
				t.Errorf("encoded payload contains \"--\": %s", inner)
			}
			if strings.Contains(inner, ">") {
				t.Errorf("encoded payload contains \">\": %s", inner)
			}

			issueBody := tc.prefix + comment + tc.suffix
			got, ok, err := DecodeFinding(issueBody)
			if err != nil {
				t.Fatalf("DecodeFinding() err = %v", err)
			}
			if !ok {
				t.Fatal("DecodeFinding() ok = false, want true")
			}
			if got != tc.finding {
				t.Fatalf("DecodeFinding() =\n%+v\nwant\n%+v", got, tc.finding)
			}
		})
	}

	t.Run("no comment", func(t *testing.T) {
		got, ok, err := DecodeFinding("Just a regular issue body.")
		if err != nil || ok || got != (reportfindings.Finding{}) {
			t.Fatalf("DecodeFinding() = %+v, %v, %v, want zero, false, nil", got, ok, err)
		}
	})

	t.Run("unterminated comment", func(t *testing.T) {
		if _, _, err := DecodeFinding(commentPrefix + `{"id":"a"}`); err == nil {
			t.Fatal("DecodeFinding() accepted unterminated comment")
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		if _, _, err := DecodeFinding(commentPrefix + `{bad}` + commentSuffix); err == nil {
			t.Fatal("DecodeFinding() accepted invalid JSON")
		}
	})

	t.Run("unknown field", func(t *testing.T) {
		if _, _, err := DecodeFinding(commentPrefix + `{"id":"a","extra":1}` + commentSuffix); err == nil {
			t.Fatal("DecodeFinding() accepted unknown field")
		}
	})

	t.Run("trailing data", func(t *testing.T) {
		if _, _, err := DecodeFinding(commentPrefix + `{"id":"a"} {}` + commentSuffix); err == nil {
			t.Fatal("DecodeFinding() accepted trailing data")
		}
	})
}

func TestWritePriorFindings(t *testing.T) {
	t.Run("nil writes empty array", func(t *testing.T) {
		dir := t.TempDir()
		if err := WritePriorFindings(dir, nil); err != nil {
			t.Fatalf("WritePriorFindings() err = %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, PriorFindingsFileName))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Findings []reportfindings.Finding `json:"findings"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal prior.json: %v", err)
		}
		if doc.Findings == nil || len(doc.Findings) != 0 {
			t.Fatalf("doc.Findings = %#v, want empty non-nil slice", doc.Findings)
		}
	})

	t.Run("round trip findings", func(t *testing.T) {
		dir := t.TempDir()
		want := []reportfindings.Finding{
			{ID: "f-1", Title: "First", Body: "Details", Path: "internal/a"},
		}
		if err := WritePriorFindings(dir, want); err != nil {
			t.Fatalf("WritePriorFindings() err = %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, PriorFindingsFileName))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Findings []reportfindings.Finding `json:"findings"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal prior.json: %v", err)
		}
		if !slices.Equal(doc.Findings, want) {
			t.Fatalf("doc.Findings = %+v, want %+v", doc.Findings, want)
		}
	})
}
