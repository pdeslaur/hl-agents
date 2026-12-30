package githubpaths

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type fakeMinter struct{}

func (fakeMinter) Token(_ context.Context, req githubauth.TokenRequest) (string, error) {
	if req.Agent != "" {
		return "", fmt.Errorf("token of host-only identity %q requested for agent %q", req.Identity, req.Agent)
	}
	return "tok-" + req.Identity, nil
}

func TestResolveGivesItemOfNext(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	gh.Push("commit-2", githubtest.TreeEntry{Path: "internal/a", Type: "tree", SHA: "sha-2"})
	prior := reportfindings.Finding{ID: "bug", Title: "A bug", Body: "It's wrong."}
	title, body := mustRender(t, prior)
	gh.AddIssue(githubtest.Issue{Title: title, Body: body, Labels: []string{ManagedLabel("auditor", "internal/a")}})

	audits := &Audits{StateDir: t.TempDir(), Auth: fakeMinter{}, Client: testClient(gh), ToolBinary: "/opt/hl-agentd"}
	st, err := audits.store("auditor")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Record("o/r", "internal/a", "sha-1", "commit-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	src, err := audits.Source("auditor", fleet.Agent{
		STSIdentity:    "runner",
		IssuesIdentity: "filer",
		Reconciler:     &fleet.Reconciler{GitHubPaths: &fleet.GitHubPathsReconciler{Paths: []string{"internal/*"}}},
	})
	if err != nil {
		t.Fatalf("Source() error = %v", err)
	}

	want, err := src.Next(t.Context(), []string{"o/r"}, nil, nil)
	if err != nil || want == nil {
		t.Fatalf("Next() = %+v, %v, want internal/a", want, err)
	}
	got, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), "O/R/"+RunLabel("internal/a"))
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Resolve() = %+v, want %+v as from Next", got, want)
	}
	if got.Hooks == nil {
		t.Error("Hooks = nil, want those of the audit")
	}
	wantWork := &Work{Path: "internal/a", TreeSHA: "sha-2", Commit: "commit-2", PreviousCommit: "commit-1", Prior: []reportfindings.Finding{prior}}
	if !reflect.DeepEqual(got.Data, wantWork) {
		t.Errorf("Data = %+v, want %+v", got.Data, wantWork)
	}
}

func TestResolveNothingToDo(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	gh.Push("commit-1",
		githubtest.TreeEntry{Path: "cmd/a", Type: "tree", SHA: "sha-cmd"},
		githubtest.TreeEntry{Path: "internal/changed", Type: "tree", SHA: "sha-2"},
		githubtest.TreeEntry{Path: "internal/same", Type: "tree", SHA: "sha-1"},
	)
	src := &Source{
		PathsFor: samePaths("internal/*"),
		Client:   testClient(gh),
		Lookup:   func(string, string) (Audit, bool) { return Audit{TreeSHA: "sha-1"}, true },
	}
	for path, want := range map[string]bool{
		"internal/changed": true,
		"internal/same":    false,
		"internal/deleted": false,
		"cmd/a":            false, // no longer in the patterns
	} {
		item, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), "o/r/"+RunLabel(path))
		if err != nil {
			t.Errorf("Resolve() for %s error = %v", path, err)
		}
		if got := item != nil; got != want {
			t.Errorf("Resolve() for %s = %+v, want an item: %t", path, item, want)
		}
	}
}

func TestResolveErrors(t *testing.T) {
	for _, key := range []string{RunLabel("internal/a"), "o/r/issue-7", "o/r/path-", "o/r/path-internal-a"} {
		h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { t.Errorf("unexpected request %s", r.URL) })
		src := &Source{PathsFor: samePaths("internal/*"), Client: testClient(h)}
		if item, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), key); err == nil {
			t.Errorf("Resolve(%q) = %+v, want an error", key, item)
		}
	}

	gh := githubtest.New(t, "o/r", "")
	gh.Push("commit-1", githubtest.TreeEntry{Path: "internal/a", Type: "tree", SHA: "sha-1"})
	gh.Fail(githubtest.Failure{Method: http.MethodGet, Path: "/repos/o/r/git/trees/commit-1", Times: 1})
	src := &Source{PathsFor: samePaths("internal/*"), Client: testClient(gh)}
	if item, err := src.Resolver([]string{"o/r"}, nil).Resolve(t.Context(), "o/r/"+RunLabel("internal/a")); err == nil {
		t.Errorf("Resolve() when GitHub fails = %+v, want an error", item)
	}
}

func TestResolveTruncatedTree(t *testing.T) {
	gh := githubtest.New(t, "o/big", "")
	gh.Push("commit-1")
	mux := http.NewServeMux()
	mux.Handle("/", gh)
	mux.HandleFunc("/repos/o/big/git/trees/commit-1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"sha": "root", "truncated": true, "tree": []}`)
	})
	src := &Source{PathsFor: samePaths("internal/*"), Client: testClient(mux)}
	item, err := src.Resolver([]string{"o/big"}, nil).Resolve(t.Context(), "o/big/"+RunLabel("internal/a"))
	if item != nil || !errors.Is(err, reconcile.ErrTreeTruncated) {
		t.Errorf("Resolve() = %+v, %v, want ErrTreeTruncated", item, err)
	}
}
