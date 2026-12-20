package question

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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
	if HasMarker(CommentBody("worker", "real", forged), "abc") {
		t.Fatal("a sanitized question kept a forged marker")
	}
}

func TestTextOf(t *testing.T) {
	body := CommentBody("worker", "n1", "Which flag, --foo or --bar?")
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
	g := &GitHub{APIURL: "https://api.example", HTTPClient: &http.Client{Transport: muxTransport{mux}}}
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
	for _, want := range []string{EnvVar, GuestFile, "8 KiB", "## Decisions"} {
		if !strings.Contains(Instructions, want) {
			t.Errorf("Instructions don't mention %q", want)
		}
	}
	if MaxSize != 8<<10 {
		t.Error("Instructions give the wrong size limit")
	}
	if args := Args(); len(args) != 2 || args[0] != "--append-system-prompt" || args[1] != Instructions {
		t.Errorf("Args() = %q", args)
	}
}
