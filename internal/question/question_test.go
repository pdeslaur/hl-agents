package question

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
)

func TestReadFile(t *testing.T) {
	t.Run("no question", func(t *testing.T) {
		got, err := ReadFile(t.TempDir())
		if err != nil || got != "" {
			t.Fatalf("ReadFile() = %q, %v", got, err)
		}
	})
	t.Run("regular file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte("  Which flag?\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadFile(dir)
		if err != nil || got != "Which flag?" {
			t.Fatalf("ReadFile() = %q, %v", got, err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		secret := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(secret, []byte("host secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, filepath.Join(dir, FileName)); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadFile(dir); err == nil {
			t.Fatalf("ReadFile() followed a symlink: %q", got)
		}
	})
	t.Run("fifo", func(t *testing.T) {
		dir := t.TempDir()
		if err := syscall.Mkfifo(filepath.Join(dir, FileName), 0o600); err != nil {
			t.Skip(err)
		}
		if _, err := ReadFile(dir); err == nil {
			t.Fatal("ReadFile() read a fifo")
		}
	})
	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, FileName), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(dir); err == nil {
			t.Fatal("ReadFile() read a directory")
		}
	})
	t.Run("too large", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(strings.Repeat("a", MaxSize+1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(dir); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("ReadFile() err = %v, want ErrTooLarge", err)
		}
	})
	t.Run("invalid utf-8", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte{0xff, 0xfe}, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(dir); err == nil {
			t.Fatal("ReadFile() accepted invalid UTF-8")
		}
	})
}

func TestSanitize(t *testing.T) {
	for in, want := range map[string]string{
		"ask @octocat or @org/team":     "ask @\u200boctocat or @\u200borg/team",
		"hidden <!-- @admin --> text":   "hidden &lt;!-- @\u200badmin --> text",
		"entity &#64;octocat &commat;x": "entity &amp;#64;octocat &amp;commat;x",
		"hex &#x40;octocat":             "hex &amp;#x40;octocat",
		"a\r\nb\x00c\x1b[31m":           "a\nbc[31m",
		"plain question?":               "plain question?",
		"email me@example.com":          "email me@\u200bexample.com",
	} {
		if got := Sanitize(in); got != want {
			t.Errorf("Sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCommentForgedMarker(t *testing.T) {
	// A question can't carry the marker of another question.
	forged := Sanitize(marker("abc"))
	if HasMarker(CommentBody(Question{Agent: "worker", Nonce: "real", Text: forged}), "abc") {
		t.Fatal("a sanitized question kept a forged marker")
	}
}

func TestTextOf(t *testing.T) {
	body := CommentBody(Question{Agent: "worker", Nonce: "n1", Text: "Which flag, --foo or --bar?"})
	if got := TextOf("worker", "n1", body); got != "Which flag, --foo or --bar?" {
		t.Errorf("TextOf() = %q", got)
	}
	edited := strings.Replace(body, "--foo or --bar", "[redacted]", 1)
	if got := TextOf("worker", "n1", edited); got != "Which flag, [redacted]?" {
		t.Errorf("TextOf(edited) = %q", got)
	}
	if got := TextOf("worker", "n1", "rewritten by @someone\r\n"); got != "rewritten by @\u200bsomeone" {
		t.Errorf("TextOf(rewritten) = %q", got)
	}
}

func TestCommentBodyOptions(t *testing.T) {
	q := Question{
		Agent:          "worker",
		Nonce:          "n1",
		Text:           "How should the config be shared with the guest?",
		Options:        []string{"Mount the config folder read-only", "Bake it into the images", "Fetch it at startup"},
		Recommendation: 2,
	}
	want := header("worker") + "\n\n" + `**Question:** How should the config be shared with the guest?

1. Mount the config folder read-only
2. Bake it into the images (recommended)
3. Fetch it at startup

Reply with ` + "`/answer <number>`" + ` and any extra notes.

` + marker("n1") + "\n"
	body := CommentBody(q)
	if body != want {
		t.Fatalf("CommentBody() =\n%s\nwant\n%s", body, want)
	}
	if got, want := TextOf("worker", "n1", body), "How should the config be shared with the guest?\n\n"+
		"1. Mount the config folder read-only\n2. Bake it into the images (recommended)\n3. Fetch it at startup"; got != want {
		t.Errorf("TextOf() = %q, want %q", got, want)
	}
}

func TestReadJSON(t *testing.T) {
	write := func(t *testing.T, content string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, JSONFileName), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Run("no question", func(t *testing.T) {
		got, err := ReadJSON(t.TempDir())
		if err != nil || got != nil {
			t.Fatalf("ReadJSON() = %+v, %v", got, err)
		}
	})
	t.Run("valid", func(t *testing.T) {
		got, err := ReadJSON(write(t, `{"question": " Which flag? ", "options": [" --foo", "--bar "], "recommendation": 2}`))
		if err != nil {
			t.Fatal(err)
		}
		want := Draft{Question: "Which flag?", Options: []string{"--foo", "--bar"}, Recommendation: 2}
		if got.Question != want.Question || !slices.Equal(got.Options, want.Options) || got.Recommendation != want.Recommendation {
			t.Fatalf("ReadJSON() = %+v, want %+v", got, want)
		}
	})
	for name, content := range map[string]string{
		"malformed":               `{"question": "Which flag?", "options": ["a", "b"`,
		"empty file":              ``,
		"not an object":           `["a", "b"]`,
		"unknown field":           `{"question": "Q?", "options": ["a", "b"], "recommendation": 1, "issue": 7}`,
		"trailing data":           `{"question": "Q?", "options": ["a", "b"], "recommendation": 1} {}`,
		"empty question":          `{"question": " ", "options": ["a", "b"], "recommendation": 1}`,
		"one option":              `{"question": "Q?", "options": ["a"], "recommendation": 1}`,
		"too many options":        `{"question": "Q?", "options": ["a", "b", "c", "d", "e", "f"], "recommendation": 1}`,
		"empty option":            `{"question": "Q?", "options": ["a", " "], "recommendation": 1}`,
		"multi-line option":       `{"question": "Q?", "options": ["a", "b\nc"], "recommendation": 1}`,
		"long option":             `{"question": "Q?", "options": ["a", "` + strings.Repeat("b", MaxOptionSize+1) + `"], "recommendation": 1}`,
		"no recommendation":       `{"question": "Q?", "options": ["a", "b"]}`,
		"recommendation too high": `{"question": "Q?", "options": ["a", "b"], "recommendation": 3}`,
		"option not a string":     `{"question": "Q?", "options": ["a", 2], "recommendation": 1}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := ReadJSON(write(t, content)); err == nil {
				t.Fatalf("ReadJSON() = %+v, want an error", got)
			}
		})
	}
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		secret := filepath.Join(t.TempDir(), "secret.json")
		if err := os.WriteFile(secret, []byte(`{"question": "Q?", "options": ["a", "b"], "recommendation": 1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, filepath.Join(dir, JSONFileName)); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadJSON(dir); err == nil {
			t.Fatalf("ReadJSON() followed a symlink: %+v", got)
		}
	})
	t.Run("too large", func(t *testing.T) {
		dir := write(t, `{"question": "`+strings.Repeat("a", MaxSize)+`", "options": ["a", "b"], "recommendation": 1}`)
		if _, err := ReadJSON(dir); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("ReadJSON() err = %v, want ErrTooLarge", err)
		}
	})
}

func TestDraftSanitize(t *testing.T) {
	got, err := Draft{Question: "cc @admin", Options: []string{"ask @octocat", "<!-- hide -->"}, Recommendation: 1}.Sanitize()
	if err != nil {
		t.Fatal(err)
	}
	if got.Question != "cc @\u200badmin" || got.Options[0] != "ask @\u200boctocat" || got.Options[1] != "&lt;!-- hide -->" || got.Recommendation != 1 {
		t.Fatalf("Sanitize() = %+v", got)
	}
	if _, err := (Draft{Question: "Q?", Options: []string{"a", "\x00"}}).Sanitize(); err == nil {
		t.Fatal("Sanitize() kept an option left empty")
	}
	if !(Draft{Question: "Q?", Options: []string{"a", "use tok-x"}}).Contains("tok-x") {
		t.Fatal("Contains() missed an option")
	}
}

func TestChosen(t *testing.T) {
	options := []string{"Mount the config folder read-only", "Bake it into the images", "Fetch it at startup"}
	for answer, want := range map[string]string{
		"2":                     "Option 2: Bake it into the images",
		"2 keep it small":       "Option 2: Bake it into the images\n\nkeep it small",
		"3\n\nWith a retry.":    "Option 3: Fetch it at startup\n\nWith a retry.",
		"4 out of range":        "4 out of range",
		"0":                     "0",
		"+2":                    "+2",
		"2. keep it small":      "2. keep it small",
		"Option 1, but smaller": "Option 1, but smaller",
	} {
		if got := Chosen(answer, options); got != want {
			t.Errorf("Chosen(%q) = %q, want %q", answer, got, want)
		}
	}
	if got := Chosen("2 notes", nil); got != "2 notes" {
		t.Errorf("Chosen() without options = %q", got)
	}
}

func TestParseAnswer(t *testing.T) {
	for body, want := range map[string]string{
		"/answer option 1":       "option 1",
		"\n  /answer\nUse --foo": "Use --foo",
		"/answer":                "",
		"/answers option 1":      "",
		"I think /answer 1":      "",
		"> /answer 1":            "",
	} {
		got, ok := ParseAnswer(body)
		if got != want || ok != (want != "") {
			t.Errorf("ParseAnswer(%q) = %q, %v, want %q", body, got, ok, want)
		}
	}
}

func TestFindAnswer(t *testing.T) {
	asked := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	comments := []Comment{
		{ID: 5, Body: "/answer too early", AuthorAssociation: "OWNER", CreatedAt: asked.Add(-time.Minute)},
		{ID: 11, Body: "/answer from a stranger", AuthorAssociation: "NONE", CreatedAt: asked.Add(time.Minute)},
		{ID: 12, Body: "/answer from a contributor", AuthorAssociation: "CONTRIBUTOR", CreatedAt: asked.Add(time.Minute)},
		{ID: 13, Body: "I'd /answer later", AuthorAssociation: "OWNER", CreatedAt: asked.Add(time.Minute)},
		{ID: 15, Body: "/answer second", AuthorAssociation: "MEMBER", CreatedAt: asked.Add(3 * time.Minute)},
		{ID: 14, Body: "/answer first", AuthorAssociation: "COLLABORATOR", CreatedAt: asked.Add(2 * time.Minute)},
	}
	got := FindAnswer(comments, 10, asked)
	if got == nil || got.ID != 14 {
		t.Fatalf("FindAnswer() = %+v, want comment 14", got)
	}
	if got := FindAnswer(comments[:4], 10, asked); got != nil {
		t.Fatalf("FindAnswer() = %+v, want none", got)
	}
}

var decision = Decision{
	Question:    "Which flag?",
	QuestionURL: "https://github.com/o/r/issues/1#issuecomment-10",
	Answer:      "Use --foo, ask @someone",
	AnswerURL:   "https://github.com/o/r/issues/1#issuecomment-11",
	Author:      "octocat",
}

func TestAddDecision(t *testing.T) {
	entry := decision.markdown("\n")
	if !strings.Contains(entry, "> Use --foo, ask @\u200bsomeone") {
		t.Fatalf("entry doesn't neutralize mentions:\n%s", entry)
	}
	details := "<details>\n<summary>Agent notes</summary>\n\n## Decisions\n\nhidden\n</details>\n"

	for name, tc := range map[string]struct{ body, want string }{
		"empty body": {"", "## Decisions\n\n" + entry + "\n"},
		"no section": {"Add a flag.\n", "Add a flag.\n\n## Decisions\n\n" + entry + "\n"},
		"above details": {
			"Add a flag.\n\n" + details,
			"Add a flag.\n\n## Decisions\n\n" + entry + "\n\n" + details,
		},
		"existing section": {
			"Add a flag.\n\n## Decisions\n\nEarlier.\n\n## Notes\n\nKeep.\n" + details,
			"Add a flag.\n\n## Decisions\n\nEarlier.\n\n" + entry + "\n\n## Notes\n\nKeep.\n" + details,
		},
		"heading in a code block": {
			"```\n## Decisions\n<details>\n```\n",
			"```\n## Decisions\n<details>\n```\n\n## Decisions\n\n" + entry + "\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := AddDecision(tc.body, decision)
			if got != tc.want {
				t.Fatalf("AddDecision() =\n%q\nwant\n%q", got, tc.want)
			}
			if !HasDecision(got, decision.AnswerURL) {
				t.Fatal("HasDecision() = false after AddDecision")
			}
		})
	}

	t.Run("crlf", func(t *testing.T) {
		got := AddDecision("Add a flag.\r\n\r\n<details>\r\nx\r\n</details>", decision)
		if !strings.HasPrefix(got, "Add a flag.\r\n\r\n## Decisions\r\n\r\n**Question**") ||
			!strings.HasSuffix(got, "\r\n\r\n<details>\r\nx\r\n</details>") {
			t.Fatalf("AddDecision() = %q", got)
		}
	})
}

func TestStorePersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q", "questions.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	q := Question{Agent: "worker", Repo: "o/r", Issue: 7, Nonce: "n", Text: "Which?", CreatedAt: time.Now().UTC()}
	if ok, err := s.Add(q); !ok || err != nil {
		t.Fatalf("Add() = %v, %v", ok, err)
	}
	other := q
	other.Agent = "other"
	if ok, _ := s.Add(other); ok {
		t.Fatal("Add() accepted a second question on the same issue")
	}
	q.CommentID = 99
	if err := s.Update(q); err != nil {
		t.Fatal(err)
	}
	if di, err := os.Stat(filepath.Dir(path)); err != nil || di.Mode().Perm() != 0o700 {
		t.Fatalf("questions dir mode = %v, %v", di, err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("questions file mode = %v, %v", fi.Mode(), err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s.Get("o/r", 7)
	if !ok || got.CommentID != 99 || !got.Posted() {
		t.Fatalf("Get() after reopen = %+v, %v", got, ok)
	}
	if l := s.List("worker"); len(l) != 1 {
		t.Fatalf("List() = %+v", l)
	}
	if err := s.Delete("o/r", 7); err != nil {
		t.Fatal(err)
	}
	s, _ = Open(path)
	if _, ok := s.Get("o/r", 7); ok {
		t.Fatal("question still there after Delete")
	}
}

func TestStoreLoadsCurrentFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "questions.json")
	raw := `[
  {
    "agent": "worker",
    "repo": "o/r",
    "issue": 7,
    "nonce": "n1",
    "text": "Which flag?",
    "options": [
      "--foo",
      "--bar"
    ],
    "recommendation": 1,
    "createdAt": "2026-12-19T10:00:00Z",
    "commentId": 99,
    "commentUrl": "https://github.com/o/r/issues/7#issuecomment-99",
    "postedAt": "2026-12-19T10:01:00Z"
  }
]
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	got, ok := s.Get("o/r", 7)
	if !ok {
		t.Fatal("Get(o/r, 7) not found")
	}
	if got.Agent != "worker" || got.Nonce != "n1" || got.Text != "Which flag?" ||
		!slices.Equal(got.Options, []string{"--foo", "--bar"}) || got.Recommendation != 1 ||
		got.CommentID != 99 || got.CommentURL != "https://github.com/o/r/issues/7#issuecomment-99" {
		t.Fatalf("loaded question = %+v", got)
	}
}

func TestGitHub(t *testing.T) {
	var gotBody map[string]string
	var gotAuth []string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /repos/o/r/issues/7/comments", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":10,"html_url":"u10","body":"b","created_at":"2026-12-01T10:00:00Z","user":{"login":"bot"},"author_association":"NONE"}`))
	})
	mux.HandleFunc("GET /repos/o/r/issues/7/comments", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("since") != "2026-12-01T10:00:00Z" {
			t.Errorf("since = %q", r.URL.Query().Get("since"))
		}
		_, _ = w.Write([]byte(`[{"id":11,"body":"/answer 1","author_association":"OWNER","user":{"login":"me"}}]`))
	})
	mux.HandleFunc("GET /repos/o/r/issues/comments/10", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Not Found", http.StatusNotFound)
	})
	mux.HandleFunc("GET /repos/o/r/issues/7", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"state":"open","body":"x"}`))
	})
	mux.HandleFunc("PATCH /repos/o/r/issues/7", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{}`))
	})
	g := &GitHub{Client: &github.Client{APIURL: "https://api.example", HTTPClient: &http.Client{Transport: muxTransport{mux}}}}
	ctx := context.Background()

	c, err := g.CreateComment(ctx, "tok", "o/r", 7, "hello")
	if err != nil || c.ID != 10 || gotBody["body"] != "hello" || gotAuth[0] != "Bearer tok" {
		t.Fatalf("CreateComment() = %+v, %v, body %v", c, err, gotBody)
	}
	cs, err := g.ListComments(ctx, "tok", "o/r", 7, c.CreatedAt)
	if err != nil || len(cs) != 1 || cs[0].AuthorAssociation != "OWNER" || cs[0].Author != "me" {
		t.Fatalf("ListComments() = %+v, %v", cs, err)
	}
	if _, err := g.GetComment(ctx, "tok", "o/r", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetComment() err = %v, want ErrNotFound", err)
	}
	iss, err := g.GetIssue(ctx, "tok", "o/r", 7)
	if err != nil || iss.State != "open" || iss.Body != "x" {
		t.Fatalf("GetIssue() = %+v, %v", iss, err)
	}
	if err := g.UpdateIssueBody(ctx, "tok", "o/r", 7, "new"); err != nil || gotBody["body"] != "new" {
		t.Fatalf("UpdateIssueBody() = %v, body %v", err, gotBody)
	}
}

// muxTransport serves requests with a handler, without a network.
type muxTransport struct{ h http.Handler }

func (m muxTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	m.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func TestInstructions(t *testing.T) {
	for _, want := range []string{ToolName, "## Decisions", "secrets"} {
		if !strings.Contains(Instructions, want) {
			t.Errorf("Instructions don't mention %q", want)
		}
	}
	// The mechanics are in the tool's description, not the system prompt.
	for _, unwanted := range []string{EnvVar, GuestFile, "rename"} {
		if strings.Contains(Instructions, unwanted) {
			t.Errorf("Instructions mention %q", unwanted)
		}
	}
}
