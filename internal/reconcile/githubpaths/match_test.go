package githubpaths

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// keysOfNext returns the keys of all items that Next gives, by passing over those it gave before.
func keysOfNext(t *testing.T, src *Source, repo string) []string {
	t.Helper()
	var keys []string
	for {
		item, err := src.Next(t.Context(), []string{repo}, nil, func(repo, label string) bool {
			return slices.Contains(keys, reconcile.ItemKey(repo, label))
		})
		if err != nil {
			t.Fatalf("Next() error = %v", err)
		}
		if item == nil {
			return keys
		}
		keys = append(keys, reconcile.ItemKey(item.Repo, item.Label))
	}
}

func TestEachRepositoryUsesItsOwnPatterns(t *testing.T) {
	gh := http.NewServeMux()
	for _, repo := range []string{"example/app", "example/plugin"} {
		fake := githubtest.New(t, repo, "")
		fake.Push("commit-1",
			githubtest.TreeEntry{Path: "cmd", Type: "tree", SHA: "sha-1"},
			githubtest.TreeEntry{Path: "internal", Type: "tree", SHA: "sha-1"},
			githubtest.TreeEntry{Path: "internal/a", Type: "tree", SHA: "sha-1"},
		)
		gh.Handle("/repos/"+repo+"/", fake)
		gh.Handle("/repos/"+repo, fake)
	}
	src, err := (&Audits{Client: testClient(gh)}).Source("auditor", fleet.Agent{Reconciler: &fleet.Reconciler{
		GitHubPaths: &fleet.GitHubPathsReconciler{
			Paths:     []string{"internal/*"},
			RepoPaths: map[string][]string{"example/plugin": {".", "cmd"}},
		},
	}})
	if err != nil {
		t.Fatalf("Source() error = %v", err)
	}

	for repo, paths := range map[string][]string{
		"example/app":    {"internal/a"},
		"example/plugin": {".", "cmd"},
	} {
		var want []string
		for _, path := range paths {
			want = append(want, reconcile.ItemKey(repo, RunLabel(path)))
		}
		if got := keysOfNext(t, src, repo); !slices.Equal(got, want) {
			t.Errorf("Next() for %s gives %q, want %q", repo, got, want)
		}
		head, err := reconcile.ReadHead(t.Context(), src.Client, "", repo)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := src.Match(repo, reconcile.Items{Head: &head}); err != nil || !slices.Equal(got, want) {
			t.Errorf("Match() for %s = %q, %v, want %q", repo, got, err, want)
		}
		resolver := src.Resolver([]string{"example/app", "example/plugin"}, nil)
		for _, path := range []string{".", "cmd", "internal/a"} {
			item, err := resolver.Resolve(t.Context(), reconcile.ItemKey(repo, RunLabel(path)))
			if err != nil {
				t.Errorf("Resolve() for %s in %s error = %v", path, repo, err)
			}
			if got, want := item != nil, slices.Contains(paths, path); got != want {
				t.Errorf("Resolve() for %s in %s = %+v, want an item: %t", path, repo, item, want)
			}
		}
	}
}

func TestMatchSelectsWhatNextPicks(t *testing.T) {
	gh := githubtest.New(t, "o/r", "")
	gh.Push("commit-2",
		githubtest.TreeEntry{Path: "docs", Type: "tree", SHA: "sha-2"},
		githubtest.TreeEntry{Path: "internal/new", Type: "tree", SHA: "sha-2"},
		githubtest.TreeEntry{Path: "internal/old", Type: "tree", SHA: "sha-2"},
		githubtest.TreeEntry{Path: "internal/recent", Type: "tree", SHA: "sha-2"},
		githubtest.TreeEntry{Path: "internal/same", Type: "tree", SHA: "sha-1"},
		githubtest.TreeEntry{Path: "internal/file.go", Type: "blob", SHA: "sha-2"},
	)
	now := time.Now()
	audits := map[string]Audit{
		"internal/old":    {TreeSHA: "sha-1", AuditedAt: now.Add(-3 * time.Hour)},
		"internal/recent": {TreeSHA: "sha-1", AuditedAt: now.Add(-time.Hour)},
		"internal/same":   {TreeSHA: "sha-1", AuditedAt: now.Add(-4 * time.Hour)},
		".":               {TreeSHA: "commit-1", AuditedAt: now.Add(-2 * time.Hour)},
	}
	src := &Source{
		PathsFor: samePaths("internal/*", "."),
		Client:   testClient(gh),
		Lookup: func(_, path string) (Audit, bool) {
			last, ok := audits[path]
			return last, ok
		},
	}
	var want []string
	for _, path := range []string{"internal/new", "internal/old", ".", "internal/recent"} {
		want = append(want, reconcile.ItemKey("o/r", RunLabel(path)))
	}
	if got := keysOfNext(t, src, "o/r"); !slices.Equal(got, want) {
		t.Errorf("Next() gives %q, want %q", got, want)
	}
	head, err := reconcile.ReadHead(t.Context(), src.Client, "", "o/r")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := src.Match("o/r", reconcile.Items{Head: &head}); err != nil || !slices.Equal(got, want) {
		t.Errorf("Match() = %q, %v, want %q", got, err, want)
	}
	if got, err := src.Match("o/r", reconcile.Items{}); err != nil || len(got) != 0 {
		t.Errorf("Match() without a head = %q, %v, want none", got, err)
	}
}
