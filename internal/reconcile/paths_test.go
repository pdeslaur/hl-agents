package reconcile

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestExpandPaths(t *testing.T) {
	trees := []TreeEntry{
		{Path: "cmd", SHA: "sha-cmd"},
		{Path: "cmd/hl", SHA: "sha-cmd-hl"},
		{Path: "cmd/hl-agentd", SHA: "sha-cmd-agentd"},
		{Path: "internal", SHA: "sha-internal"},
		{Path: "internal/dispatcher", SHA: "sha-disp"},
		{Path: "internal/reconcile", SHA: "sha-rec"},
		{Path: "internal/reconcile/sub", SHA: "sha-rec-sub"},
	}

	t.Run("one-level globs and deduplication", func(t *testing.T) {
		got, err := ExpandPaths([]string{"internal/*", "cmd/*", "internal/dispatcher"}, "sha-root", trees)
		if err != nil {
			t.Fatalf("ExpandPaths() error = %v", err)
		}
		want := []PathWork{
			{Path: "internal/dispatcher", TreeSHA: "sha-disp"},
			{Path: "internal/reconcile", TreeSHA: "sha-rec"},
			{Path: "cmd/hl", TreeSHA: "sha-cmd-hl"},
			{Path: "cmd/hl-agentd", TreeSHA: "sha-cmd-agentd"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ExpandPaths() = %+v, want %+v", got, want)
		}
	})

	t.Run("root dot and top-level star", func(t *testing.T) {
		got, err := ExpandPaths([]string{"*"}, "sha-root", trees)
		if err != nil {
			t.Fatalf("ExpandPaths(*) error = %v", err)
		}
		want := []PathWork{
			{Path: "cmd", TreeSHA: "sha-cmd"},
			{Path: "internal", TreeSHA: "sha-internal"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ExpandPaths(*) = %+v, want %+v", got, want)
		}

		gotRoot, err := ExpandPaths([]string{"."}, "sha-root", trees)
		if err != nil {
			t.Fatalf("ExpandPaths(.) error = %v", err)
		}
		wantRoot := []PathWork{{Path: ".", TreeSHA: "sha-root"}}
		if !reflect.DeepEqual(gotRoot, wantRoot) {
			t.Fatalf("ExpandPaths(.) = %+v, want %+v", gotRoot, wantRoot)
		}
	})

	t.Run("leading and trailing slashes normalized", func(t *testing.T) {
		got, err := ExpandPaths([]string{"/cmd/*/"}, "sha-root", trees)
		if err != nil {
			t.Fatalf("ExpandPaths() error = %v", err)
		}
		want := []PathWork{
			{Path: "cmd/hl", TreeSHA: "sha-cmd-hl"},
			{Path: "cmd/hl-agentd", TreeSHA: "sha-cmd-agentd"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ExpandPaths() = %+v, want %+v", got, want)
		}
	})

	t.Run("invalid glob fails clearly", func(t *testing.T) {
		_, err := ExpandPaths([]string{"internal/["}, "sha-root", trees)
		if err == nil {
			t.Fatal("expected error for invalid pattern")
		}
	})
}

func TestPathLabel(t *testing.T) {
	a := PathLabel("internal/dispatcher")
	b := PathLabel("internal/dispatcher")
	if a != b {
		t.Fatalf("PathLabel not deterministic: %q != %q", a, b)
	}
	// Distinct paths that collapse to the same slug must still get distinct labels.
	if PathLabel("a/b-c") == PathLabel("a-b/c") {
		t.Fatalf("PathLabel collision for a/b-c and a-b/c: %q", PathLabel("a/b-c"))
	}
	for _, p := range []string{"internal/dispatcher", ".", "cmd/hl-agentd", "a..b/c:d e"} {
		lbl := PathLabel(p)
		if !strings.HasPrefix(lbl, "path-") {
			t.Errorf("PathLabel(%q) = %q, want path- prefix", p, lbl)
		}
		if strings.ContainsAny(lbl, "/\\: .") {
			t.Errorf("PathLabel(%q) = %q contains unsafe characters", p, lbl)
		}
	}
}

func TestGitHubPathsSourceRotationAndSkipping(t *testing.T) {
	treeJSON := `{
		"sha": "root-sha",
		"truncated": false,
		"tree": [
			{"path": "cmd", "type": "tree", "sha": "sha-cmd"},
			{"path": "cmd/hl-agentd", "type": "tree", "sha": "sha-agentd-1"},
			{"path": "internal", "type": "tree", "sha": "sha-internal"},
			{"path": "internal/dispatcher", "type": "tree", "sha": "sha-disp-1"},
			{"path": "internal/reconcile", "type": "tree", "sha": "sha-rec-1"},
			{"path": "internal/reconcile/source.go", "type": "blob", "sha": "sha-blob"}
		]
	}`

	var gotAuth string
	poller := &GitHubPoller{
		Client: &github.Client{
			APIURL: "https://api.github.example",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					gotAuth = r.Header.Get("Authorization")
					switch r.URL.Path {
					case "/repos/pdeslaur/hl-agents":
						return jsonResp(http.StatusOK, `{"default_branch": "main"}`), nil
					case "/repos/pdeslaur/hl-agents/git/ref/heads/main":
						return jsonResp(http.StatusOK, `{"object": {"type": "commit", "sha": "commit-1"}}`), nil
					case "/repos/pdeslaur/hl-agents/git/trees/commit-1":
						if r.URL.Query().Get("recursive") != "1" {
							t.Errorf("recursive = %q, want 1", r.URL.Query().Get("recursive"))
						}
						return jsonResp(http.StatusOK, treeJSON), nil
					default:
						return jsonResp(http.StatusNotFound, `not found`), nil
					}
				}),
			},
		},
	}

	audits := map[string]PathAudit{}
	src := &GitHubPathsSource{
		Paths:  []string{"internal/*", "cmd/*"},
		Poller: poller,
		Lookup: func(repo, p string) (PathAudit, bool) {
			rec, ok := audits[repo+" "+p]
			return rec, ok
		},
	}

	tokenFor := func(_ context.Context, _ string) (string, error) { return "ghs_tok", nil }
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	wantOrder := []struct {
		path string
		sha  string
	}{
		{"internal/dispatcher", "sha-disp-1"},
		{"internal/reconcile", "sha-rec-1"},
		{"cmd/hl-agentd", "sha-agentd-1"},
	}
	for i, want := range wantOrder {
		item, err := src.Next(context.Background(), []string{"pdeslaur/hl-agents"}, tokenFor, nil)
		if err != nil {
			t.Fatalf("poll %d: Next() error = %v", i+1, err)
		}
		if item == nil {
			t.Fatalf("poll %d: Next() = nil, want %s", i+1, want.path)
		}
		if gotAuth != "Bearer ghs_tok" {
			t.Errorf("Authorization = %q, want Bearer ghs_tok", gotAuth)
		}
		pw, ok := item.Data.(*PathWork)
		if !ok || pw.Path != want.path || pw.TreeSHA != want.sha {
			t.Fatalf("poll %d: Data = %#v, want %+v", i+1, item.Data, want)
		}
		if item.Branch != "main" || item.Label != PathLabel(want.path) {
			t.Errorf("poll %d: Branch=%q Label=%q", i+1, item.Branch, item.Label)
		}
		audits[item.Repo+" "+pw.Path] = PathAudit{
			Repo:      item.Repo,
			Path:      pw.Path,
			TreeSHA:   pw.TreeSHA,
			AuditedAt: base.Add(time.Duration(i) * time.Hour),
		}
	}

	item, err := src.Next(context.Background(), []string{"pdeslaur/hl-agents"}, tokenFor, nil)
	if err != nil {
		t.Fatalf("poll 4: Next() error = %v", err)
	}
	if item != nil {
		t.Fatalf("poll 4: Next() = %+v, want nil when all SHAs unchanged", item)
	}

	// internal/reconcile was audited longer ago than cmd/hl-agentd, so it goes first.
	treeJSON = `{
		"sha": "root-sha-2",
		"truncated": false,
		"tree": [
			{"path": "cmd/hl-agentd", "type": "tree", "sha": "sha-agentd-2"},
			{"path": "internal/dispatcher", "type": "tree", "sha": "sha-disp-1"},
			{"path": "internal/reconcile", "type": "tree", "sha": "sha-rec-2"}
		]
	}`

	item, err = src.Next(context.Background(), []string{"pdeslaur/hl-agents"}, tokenFor, nil)
	if err != nil {
		t.Fatalf("poll 5: Next() error = %v", err)
	}
	if item == nil {
		t.Fatal("poll 5: Next() = nil, want internal/reconcile")
	}
	pw := item.Data.(*PathWork)
	if pw.Path != "internal/reconcile" || pw.TreeSHA != "sha-rec-2" {
		t.Fatalf("poll 5: got %+v, want internal/reconcile@sha-rec-2", pw)
	}

	item, err = src.Next(context.Background(), []string{"pdeslaur/hl-agents"}, tokenFor, func(_, label string) bool {
		return label == PathLabel("internal/reconcile")
	})
	if err != nil {
		t.Fatalf("poll 6: Next() error = %v", err)
	}
	if item == nil || item.Data.(*PathWork).Path != "cmd/hl-agentd" {
		t.Fatalf("poll 6: got %+v, want cmd/hl-agentd", item)
	}

	prompt, err := RenderPrompt("Audit {{.Data.Path}} at {{.Data.TreeSHA}} on {{.Branch}} in {{.Repo}}", PromptData{
		Agent:  "auditor",
		Repo:   item.Repo,
		Label:  item.Label,
		Branch: item.Branch,
		Data:   item.Data,
	})
	if err != nil {
		t.Fatalf("RenderPrompt() error = %v", err)
	}
	wantPrompt := "Audit cmd/hl-agentd at sha-agentd-2 on main in pdeslaur/hl-agents"
	if prompt != wantPrompt {
		t.Errorf("prompt = %q, want %q", prompt, wantPrompt)
	}
}

func TestGitHubPathsSourceTruncatedTree(t *testing.T) {
	src := &GitHubPathsSource{
		Paths: []string{"internal/*"},
		Poller: &GitHubPoller{
			Client: &github.Client{
				APIURL: "https://api.github.example",
				HTTPClient: &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						switch r.URL.Path {
						case "/repos/o/big":
							return jsonResp(http.StatusOK, `{"default_branch": "main"}`), nil
						case "/repos/o/big/git/ref/heads/main":
							return jsonResp(http.StatusOK, `{"object": {"type": "commit", "sha": "commit-1"}}`), nil
						case "/repos/o/big/git/trees/commit-1":
							return jsonResp(http.StatusOK, `{"sha": "root", "truncated": true, "tree": []}`), nil
						default:
							return jsonResp(http.StatusNotFound, ``), nil
						}
					}),
				},
			},
		},
	}

	item, err := src.Next(context.Background(), []string{"o/big"}, nil, nil)
	if item != nil || !errors.Is(err, ErrTreeTruncated) {
		t.Fatalf("Next() = (%+v, %v), want (nil, ErrTreeTruncated)", item, err)
	}
}

func TestPathStoreRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "paths", "audit.json")

	st, err := OpenPathStore(file)
	if err != nil {
		t.Fatalf("OpenPathStore(new) error = %v", err)
	}
	if _, ok := st.Get("o/r", "internal/a"); ok {
		t.Fatal("expected missing record in empty store")
	}

	t1 := time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	if err := st.Record("o/r", "internal/b", "sha-b", "commit-1", t1); err != nil {
		t.Fatalf("Record(b) error = %v", err)
	}
	if err := st.Record("o/r", "internal/a", "sha-a", "commit-2", t2); err != nil {
		t.Fatalf("Record(a) error = %v", err)
	}
	if di, err := os.Stat(filepath.Dir(file)); err != nil || di.Mode().Perm() != 0o700 {
		t.Fatalf("path audit dir mode = %v, %v, want 0700", di, err)
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("path audit file mode = %v, %v, want 0600", fi, err)
	}

	reopened, err := OpenPathStore(file)
	if err != nil {
		t.Fatalf("OpenPathStore(reopen) error = %v", err)
	}
	recA, ok := reopened.Get("o/r", "internal/a")
	if !ok || recA.TreeSHA != "sha-a" || recA.Commit != "commit-2" || !recA.AuditedAt.Equal(t2) {
		t.Fatalf("Get(a) = (%+v, %v), want sha-a from commit-2 at %v", recA, ok, t2)
	}
	recB, ok := reopened.Get("o/r", "internal/b")
	if !ok || recB.TreeSHA != "sha-b" || recB.Commit != "commit-1" || !recB.AuditedAt.Equal(t1) {
		t.Fatalf("Get(b) = (%+v, %v), want sha-b from commit-1 at %v", recB, ok, t1)
	}

	t3 := time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC)
	if err := reopened.Record("o/r", "internal/a", "sha-a-2", "commit-3", t3); err != nil {
		t.Fatalf("Record(a update) error = %v", err)
	}
	reopened2, err := OpenPathStore(file)
	if err != nil {
		t.Fatalf("OpenPathStore(reopen2) error = %v", err)
	}
	recA2, ok := reopened2.Get("o/r", "internal/a")
	if !ok || recA2.TreeSHA != "sha-a-2" || recA2.Commit != "commit-3" || !recA2.AuditedAt.Equal(t3) {
		t.Fatalf("Get(a updated) = (%+v, %v), want sha-a-2 from commit-3 at %v", recA2, ok, t3)
	}
}

func TestPathStoreLoadsCurrentFormat(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.json")
	raw := `[
  {
    "repo": "o/r",
    "path": "internal/a",
    "treeSha": "sha-a",
    "auditedAt": "2026-12-21T06:00:00Z"
  }
]
`
	if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := OpenPathStore(file)
	if err != nil {
		t.Fatalf("OpenPathStore() = %v", err)
	}
	rec, ok := st.Get("o/r", "internal/a")
	wantTime := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	if !ok || rec.TreeSHA != "sha-a" || !rec.AuditedAt.Equal(wantTime) {
		t.Fatalf("Get() = (%+v, %v), want sha-a at %v", rec, ok, wantTime)
	}
}

func TestGitHubPathsSourceStateWithoutCommits(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.json")
	raw := `[
		{"repo": "o/r", "path": ".", "treeSha": "commit-1", "auditedAt": "2026-12-21T06:00:00Z"},
		{"repo": "o/r", "path": "cmd", "treeSha": "sha-cmd-1", "auditedAt": "2026-12-21T07:00:00Z"}
	]`
	if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := OpenPathStore(file)
	if err != nil {
		t.Fatalf("OpenPathStore() error = %v", err)
	}

	commit, cmdSHA := "commit-1", "sha-cmd-1"
	src := &GitHubPathsSource{
		Paths:  []string{".", "cmd"},
		Lookup: st.Get,
		Poller: &GitHubPoller{Client: &github.Client{
			APIURL: "https://api.github.example",
			HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/repos/o/r":
					return jsonResp(http.StatusOK, `{"default_branch": "main"}`), nil
				case "/repos/o/r/git/ref/heads/main":
					return jsonResp(http.StatusOK, `{"object": {"type": "commit", "sha": "`+commit+`"}}`), nil
				case "/repos/o/r/git/trees/" + commit:
					// Like GitHub, the top-level sha is the commit's when asked by commit.
					return jsonResp(http.StatusOK, `{"sha": "`+commit+`", "tree": [{"path": "cmd", "type": "tree", "sha": "`+cmdSHA+`"}]}`), nil
				default:
					return jsonResp(http.StatusNotFound, `not found`), nil
				}
			})},
		}},
	}

	item, err := src.Next(context.Background(), []string{"o/r"}, nil, nil)
	if err != nil || item != nil {
		t.Fatalf("unchanged: Next() = %+v, %v, want nil, nil", item, err)
	}

	commit, cmdSHA = "commit-2", "sha-cmd-2"
	for _, want := range []PathWork{
		{Path: ".", TreeSHA: "commit-2", Commit: "commit-2"},
		{Path: "cmd", TreeSHA: "sha-cmd-2", Commit: "commit-2"},
	} {
		item, err := src.Next(context.Background(), []string{"o/r"}, nil, func(_, label string) bool {
			return label != PathLabel(want.Path)
		})
		if err != nil || item == nil {
			t.Fatalf("changed %s: Next() = %+v, %v, want an item", want.Path, item, err)
		}
		if got := item.Data.(*PathWork); !reflect.DeepEqual(*got, want) {
			t.Errorf("changed %s: Data = %+v, want %+v", want.Path, *got, want)
		}
	}
}

func TestSourceForGitHubPaths(t *testing.T) {
	src, err := SourceFor(&fleet.Trigger{
		GitHubPaths: &fleet.GitHubPathsTrigger{Paths: []string{"internal/*"}},
	}, nil)
	if err != nil {
		t.Fatalf("SourceFor(githubPaths) error = %v", err)
	}
	ps, ok := src.(*GitHubPathsSource)
	if !ok || !slices.Equal(ps.Paths, []string{"internal/*"}) {
		t.Fatalf("SourceFor(githubPaths) = %#v", src)
	}

	if _, err := SourceFor(&fleet.Trigger{
		GitHubIssues: &fleet.GitHubIssuesTrigger{},
		GitHubPaths:  &fleet.GitHubPathsTrigger{Paths: []string{"internal/*"}},
	}, nil); err == nil {
		t.Fatal("expected error when both githubIssues and githubPaths are set")
	}
}
