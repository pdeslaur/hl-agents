package githubpaths

import (
	"slices"
	"testing"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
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
		Paths:  []string{"internal/*", "."},
		Client: testClient(gh),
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
