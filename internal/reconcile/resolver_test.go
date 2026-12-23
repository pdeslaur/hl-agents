package reconcile

import (
	"context"
	"errors"
	"testing"
)

func TestParseItemKey(t *testing.T) {
	repo, label, err := ParseItemKey(ItemKey("owner/app", "issue-42"))
	if repo != "owner/app" || label != "issue-42" || err != nil {
		t.Errorf("ParseItemKey() = %q, %q, %v, want owner/app, issue-42 and no error", repo, label, err)
	}
	for _, key := range []string{"", "issue-42", "app/issue-42", "/app/issue-42", "owner//issue-42", "owner/app/", "owner/app/issue-42/x"} {
		if repo, label, err := ParseItemKey(key); err == nil {
			t.Errorf("ParseItemKey(%q) = %q, %q, want an error", key, repo, label)
		}
	}
}

func TestPRNumber(t *testing.T) {
	for label, want := range map[string]int{"pr-7": 7, "7": 0, "pr-": 0, "pr-0": 0, "pr--7": 0, "pr-07": 0, "issue-7": 0} {
		if got := PRNumber(label); got != want {
			t.Errorf("PRNumber(%q) = %d, want %d", label, got, want)
		}
	}
}

func TestResolverUsesConfiguredRepo(t *testing.T) {
	tokenFor := func(_ context.Context, repo string) (string, error) { return "tok " + repo, nil }
	r := NewResolver([]string{"Owner/App"}, tokenFor, func(_ context.Context, repo, token, label string) (*WorkItem, error) {
		if token != "tok Owner/App" {
			t.Errorf("token = %q, want the one for Owner/App", token)
		}
		return &WorkItem{Repo: repo, Label: label}, nil
	})
	item, err := r.Resolve(t.Context(), "owner/app/issue-42")
	if err != nil || item == nil || item.Repo != "Owner/App" || item.Label != "issue-42" {
		t.Errorf("Resolve() = %+v, %v, want issue-42 of Owner/App", item, err)
	}
	if item, err := r.Resolve(t.Context(), "owner/other/issue-42"); item != nil || err != nil {
		t.Errorf("Resolve() for another repository = %+v, %v, want nothing", item, err)
	}
}

func TestResolverTokenError(t *testing.T) {
	mintErr := errors.New("no token")
	tokenFor := func(context.Context, string) (string, error) { return "", mintErr }
	r := NewResolver([]string{"o/r"}, tokenFor, func(context.Context, string, string, string) (*WorkItem, error) {
		t.Error("looked up the item without a token")
		return nil, nil
	})
	if _, err := r.Resolve(t.Context(), "o/r/pr-7"); !errors.Is(err, mintErr) {
		t.Errorf("Resolve() error = %v, want %v", err, mintErr)
	}
}
