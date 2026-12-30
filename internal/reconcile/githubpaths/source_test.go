package githubpaths

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
)

func testClient(h http.Handler) *github.Client {
	return &github.Client{
		APIURL:     "https://api.github.example",
		HTTPClient: &http.Client{Transport: githubtest.Transport(h)},
	}
}

// samePaths returns a Source.PathsFor that gives every repository the same patterns.
func samePaths(patterns ...string) func(string) []string {
	return func(string) []string { return patterns }
}

// queriesTo returns the queries of the requests that gh received for path.
func queriesTo(gh *githubtest.GitHub, path string) []url.Values {
	var out []url.Values
	for _, r := range gh.Requests() {
		if r.Path == path {
			out = append(out, r.Query)
		}
	}
	return out
}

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
		want := []Work{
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
		want := []Work{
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
		wantRoot := []Work{{Path: ".", TreeSHA: "sha-root"}}
		if !reflect.DeepEqual(gotRoot, wantRoot) {
			t.Fatalf("ExpandPaths(.) = %+v, want %+v", gotRoot, wantRoot)
		}
	})

	t.Run("leading and trailing slashes normalized", func(t *testing.T) {
		got, err := ExpandPaths([]string{"/cmd/*/"}, "sha-root", trees)
		if err != nil {
			t.Fatalf("ExpandPaths() error = %v", err)
		}
		want := []Work{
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

func TestRunLabel(t *testing.T) {
	a := RunLabel("internal/dispatcher")
	b := RunLabel("internal/dispatcher")
	if a != b {
		t.Fatalf("RunLabel not deterministic: %q != %q", a, b)
	}
	// Distinct paths that collapse to the same slug must still get distinct labels.
	if RunLabel("a/b-c") == RunLabel("a-b/c") {
		t.Fatalf("RunLabel collision for a/b-c and a-b/c: %q", RunLabel("a/b-c"))
	}
	for _, p := range []string{"internal/dispatcher", ".", "cmd/hl-agentd", "a..b/c:d e"} {
		lbl := RunLabel(p)
		if !strings.HasPrefix(lbl, "path-") {
			t.Errorf("RunLabel(%q) = %q, want path- prefix", p, lbl)
		}
		if strings.ContainsAny(lbl, "/\\: .") {
			t.Errorf("RunLabel(%q) = %q contains unsafe characters", p, lbl)
		}
	}
}

func TestSourceRotationAndSkipping(t *testing.T) {
	// The fake rejects requests without this token.
	gh := githubtest.New(t, "pdeslaur/hl-agents", "ghs_tok")
	gh.Push("commit-1",
		githubtest.TreeEntry{Path: "cmd", Type: "tree", SHA: "sha-cmd"},
		githubtest.TreeEntry{Path: "cmd/hl-agentd", Type: "tree", SHA: "sha-agentd-1"},
		githubtest.TreeEntry{Path: "internal", Type: "tree", SHA: "sha-internal"},
		githubtest.TreeEntry{Path: "internal/dispatcher", Type: "tree", SHA: "sha-disp-1"},
		githubtest.TreeEntry{Path: "internal/reconcile", Type: "tree", SHA: "sha-rec-1"},
		githubtest.TreeEntry{Path: "internal/reconcile/source.go", Type: "blob", SHA: "sha-blob"},
	)

	audits := map[string]Audit{}
	src := &Source{
		PathsFor: samePaths("internal/*", "cmd/*"),
		Client:   testClient(gh),
		Lookup: func(repo, p string) (Audit, bool) {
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
		pw, ok := item.Data.(*Work)
		if !ok || pw.Path != want.path || pw.TreeSHA != want.sha {
			t.Fatalf("poll %d: Data = %#v, want %+v", i+1, item.Data, want)
		}
		if item.Branch != "main" || item.Label != RunLabel(want.path) {
			t.Errorf("poll %d: Branch=%q Label=%q", i+1, item.Branch, item.Label)
		}
		if item.Work != want.path {
			t.Errorf("poll %d: Work = %q, want %q", i+1, item.Work, want.path)
		}
		audits[item.Repo+" "+pw.Path] = Audit{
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
	gh.Push("commit-2",
		githubtest.TreeEntry{Path: "cmd/hl-agentd", Type: "tree", SHA: "sha-agentd-2"},
		githubtest.TreeEntry{Path: "internal/dispatcher", Type: "tree", SHA: "sha-disp-1"},
		githubtest.TreeEntry{Path: "internal/reconcile", Type: "tree", SHA: "sha-rec-2"},
	)

	item, err = src.Next(context.Background(), []string{"pdeslaur/hl-agents"}, tokenFor, nil)
	if err != nil {
		t.Fatalf("poll 5: Next() error = %v", err)
	}
	if item == nil {
		t.Fatal("poll 5: Next() = nil, want internal/reconcile")
	}
	pw := item.Data.(*Work)
	if pw.Path != "internal/reconcile" || pw.TreeSHA != "sha-rec-2" {
		t.Fatalf("poll 5: got %+v, want internal/reconcile@sha-rec-2", pw)
	}

	item, err = src.Next(context.Background(), []string{"pdeslaur/hl-agents"}, tokenFor, func(_, label string) bool {
		return label == RunLabel("internal/reconcile")
	})
	if err != nil {
		t.Fatalf("poll 6: Next() error = %v", err)
	}
	if item == nil || item.Data.(*Work).Path != "cmd/hl-agentd" {
		t.Fatalf("poll 6: got %+v, want cmd/hl-agentd", item)
	}

	prompt, err := reconcile.RenderPrompt("Audit {{.Data.Path}} at {{.Data.TreeSHA}} on {{.Branch}} in {{.Repo}}", reconcile.PromptData{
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

	for _, commit := range []string{"commit-1", "commit-2"} {
		queries := queriesTo(gh, "/repos/pdeslaur/hl-agents/git/trees/"+commit)
		if len(queries) == 0 {
			t.Errorf("the tree of %s was never read", commit)
		}
		for _, q := range queries {
			if q.Get("recursive") != "1" {
				t.Errorf("recursive = %q, want 1", q.Get("recursive"))
			}
		}
	}
}

func TestSourceTruncatedTree(t *testing.T) {
	gh := githubtest.New(t, "o/big", "")
	gh.Push("commit-1")
	mux := http.NewServeMux()
	mux.Handle("/", gh)
	mux.HandleFunc("/repos/o/big/git/trees/commit-1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"sha": "root", "truncated": true, "tree": []}`)
	})
	src := &Source{PathsFor: samePaths("internal/*"), Client: testClient(mux)}

	item, err := src.Next(context.Background(), []string{"o/big"}, nil, nil)
	if item != nil || !errors.Is(err, reconcile.ErrTreeTruncated) {
		t.Fatalf("Next() = (%+v, %v), want (nil, ErrTreeTruncated)", item, err)
	}
}

func TestStoreRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "paths", "audit.json")

	st, err := OpenStore(file)
	if err != nil {
		t.Fatalf("OpenStore(new) error = %v", err)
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

	reopened, err := OpenStore(file)
	if err != nil {
		t.Fatalf("OpenStore(reopen) error = %v", err)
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
	reopened2, err := OpenStore(file)
	if err != nil {
		t.Fatalf("OpenStore(reopen2) error = %v", err)
	}
	recA2, ok := reopened2.Get("o/r", "internal/a")
	if !ok || recA2.TreeSHA != "sha-a-2" || recA2.Commit != "commit-3" || !recA2.AuditedAt.Equal(t3) {
		t.Fatalf("Get(a updated) = (%+v, %v), want sha-a-2 from commit-3 at %v", recA2, ok, t3)
	}
}

func TestStoreLoadsCurrentFormat(t *testing.T) {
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
	st, err := OpenStore(file)
	if err != nil {
		t.Fatalf("OpenStore() = %v", err)
	}
	rec, ok := st.Get("o/r", "internal/a")
	wantTime := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	if !ok || rec.TreeSHA != "sha-a" || !rec.AuditedAt.Equal(wantTime) {
		t.Fatalf("Get() = (%+v, %v), want sha-a at %v", rec, ok, wantTime)
	}
}

func TestSourceStateWithoutCommits(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.json")
	raw := `[
		{"repo": "o/r", "path": ".", "treeSha": "commit-1", "auditedAt": "2026-12-21T06:00:00Z"},
		{"repo": "o/r", "path": "cmd", "treeSha": "sha-cmd-1", "auditedAt": "2026-12-21T07:00:00Z"}
	]`
	if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(file)
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}

	gh := githubtest.New(t, "o/r", "")
	gh.Push("commit-1", githubtest.TreeEntry{Path: "cmd", Type: "tree", SHA: "sha-cmd-1"})
	src := &Source{PathsFor: samePaths(".", "cmd"), Lookup: st.Get, Client: testClient(gh)}

	item, err := src.Next(context.Background(), []string{"o/r"}, nil, nil)
	if err != nil || item != nil {
		t.Fatalf("unchanged: Next() = %+v, %v, want nil, nil", item, err)
	}

	gh.Push("commit-2", githubtest.TreeEntry{Path: "cmd", Type: "tree", SHA: "sha-cmd-2"})
	for _, want := range []Work{
		{Path: ".", TreeSHA: "commit-2", Commit: "commit-2"},
		{Path: "cmd", TreeSHA: "sha-cmd-2", Commit: "commit-2"},
	} {
		item, err := src.Next(context.Background(), []string{"o/r"}, nil, func(_, label string) bool {
			return label != RunLabel(want.Path)
		})
		if err != nil || item == nil {
			t.Fatalf("changed %s: Next() = %+v, %v, want an item", want.Path, item, err)
		}
		if got := item.Data.(*Work); !reflect.DeepEqual(*got, want) {
			t.Errorf("changed %s: Data = %+v, want %+v", want.Path, *got, want)
		}
	}
}
