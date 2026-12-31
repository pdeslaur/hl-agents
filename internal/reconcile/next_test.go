package reconcile

import (
	"context"
	"errors"
	"testing"
)

func TestNextInReposPassesOverFailures(t *testing.T) {
	tokenFor := func(_ context.Context, repo string) (string, error) {
		if repo == "o/notoken" {
			return "", errors.New("no token")
		}
		return "tok " + repo, nil
	}
	next := func(_ context.Context, repo, token string) (*WorkItem, error) {
		if token != "tok "+repo {
			t.Errorf("token = %q, want the one for %s", token, repo)
		}
		switch repo {
		case "o/broken":
			return nil, errors.New("rate limited")
		case "o/idle":
			return nil, nil
		}
		return &WorkItem{Repo: repo}, nil
	}
	item, err := NextInRepos(t.Context(), "test", []string{"o/notoken", "o/broken", "o/idle", "o/first", "o/second"}, tokenFor, next)
	if err != nil || item == nil || item.Repo != "o/first" {
		t.Errorf("NextInRepos() = %+v, %v, want the item of o/first", item, err)
	}
	if item, err := NextInRepos(t.Context(), "test", []string{"o/broken", "o/idle"}, tokenFor, next); item != nil || err != nil {
		t.Errorf("NextInRepos() with one repository that can be read = %+v, %v, want nothing", item, err)
	}
}

func TestNextInReposAllFail(t *testing.T) {
	mintErr, pollErr := errors.New("no token"), errors.New("rate limited")
	tokenFor := func(_ context.Context, repo string) (string, error) {
		if repo == "o/notoken" {
			return "", mintErr
		}
		return "tok", nil
	}
	item, err := NextInRepos(t.Context(), "test", []string{"o/notoken", "o/broken"}, tokenFor, func(context.Context, string, string) (*WorkItem, error) {
		return nil, pollErr
	})
	if item != nil || !errors.Is(err, mintErr) || !errors.Is(err, pollErr) {
		t.Fatalf("NextInRepos() = %+v, %v, want both errors", item, err)
	}
	want := "test reconciler: all repositories failed: mint token o/notoken: no token\npoll o/broken: rate limited"
	if err.Error() != want {
		t.Errorf("NextInRepos() error = %q, want %q", err, want)
	}
}
