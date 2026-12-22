package github

import (
	"context"
	"fmt"
	"time"

	"github.com/chainguard-dev/clog"
	gogithub "github.com/google/go-github/v93/github"
)

const (
	// maxCheckRunPages bounds how many pages of check runs one list call reads.
	maxCheckRunPages = 20
	// maxCheckSuitePages bounds how many pages of check suites one list call
	// reads.
	maxCheckSuitePages = 10
)

// CheckRun is a check run on a commit.
type CheckRun struct {
	Name string
	// App is the slug of the GitHub App that published it.
	App        string
	Status     string
	Conclusion string
	HTMLURL    string
	DetailsURL string
	Title      string
	Summary    string
	Text       string
}

// ListCheckRuns returns the latest run of each check on a commit. It reads up
// to maxCheckRunPages pages, and logs a warning when there are more.
func (c *Client) ListCheckRuns(ctx context.Context, token, repo, sha string) ([]CheckRun, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return nil, fmt.Errorf("list check runs on %s@%s: %w", repo, sha, err)
	}
	items, more, err := readPages(maxCheckRunPages, func(page gogithub.ListOptions) ([]*gogithub.CheckRun, *gogithub.Response, error) {
		got, resp, err := gh.Checks.ListCheckRunsForRef(ctx, owner, name, sha, &gogithub.ListCheckRunsOptions{
			Filter:      new("latest"),
			ListOptions: page,
		})
		if err != nil {
			return nil, resp, err
		}
		if got == nil {
			return nil, resp, errEmptyResponse
		}
		return got.CheckRuns, resp, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list check runs on %s@%s: %w", repo, sha, err)
	}
	if more {
		clog.FromContext(ctx).Warn("reached check run page limit, the remaining check runs are not read",
			"repo", repo, "sha", sha, "pages", maxCheckRunPages, "per_page", perPage)
	}
	var out []CheckRun
	for _, i := range items {
		out = append(out, CheckRun{
			Name:       i.GetName(),
			App:        i.GetApp().GetSlug(),
			Status:     i.GetStatus(),
			Conclusion: i.GetConclusion(),
			HTMLURL:    i.GetHTMLURL(),
			DetailsURL: i.GetDetailsURL(),
			Title:      i.GetOutput().GetTitle(),
			Summary:    i.GetOutput().GetSummary(),
			Text:       i.GetOutput().GetText(),
		})
	}
	return out, nil
}

// CheckSuite is the group of check runs that one GitHub App has on a commit.
// GitHub Actions has one per workflow run, from before its jobs start.
type CheckSuite struct {
	// App is the slug of the GitHub App.
	App        string
	Status     string
	Conclusion string
	// CheckRuns counts the check runs in it. A suite without any can stay queued
	// forever, because GitHub creates one for each app on every push.
	CheckRuns int
	CreatedAt time.Time
}

// ListCheckSuites returns the check suites of a commit. It reads up to
// maxCheckSuitePages pages, and logs a warning when there are more.
func (c *Client) ListCheckSuites(ctx context.Context, token, repo, sha string) ([]CheckSuite, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return nil, fmt.Errorf("list check suites on %s@%s: %w", repo, sha, err)
	}
	items, more, err := readPages(maxCheckSuitePages, func(page gogithub.ListOptions) ([]*gogithub.CheckSuite, *gogithub.Response, error) {
		got, resp, err := gh.Checks.ListCheckSuitesForRef(ctx, owner, name, sha, &gogithub.ListCheckSuiteOptions{ListOptions: page})
		if err != nil {
			return nil, resp, err
		}
		if got == nil {
			return nil, resp, errEmptyResponse
		}
		return got.CheckSuites, resp, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list check suites on %s@%s: %w", repo, sha, err)
	}
	if more {
		clog.FromContext(ctx).Warn("reached check suite page limit, the remaining check suites are not read",
			"repo", repo, "sha", sha, "pages", maxCheckSuitePages, "per_page", perPage)
	}
	var out []CheckSuite
	for _, i := range items {
		out = append(out, CheckSuite{
			App:        i.GetApp().GetSlug(),
			Status:     i.GetStatus(),
			Conclusion: i.GetConclusion(),
			CheckRuns:  int(i.GetLatestCheckRunsCount()),
			CreatedAt:  i.GetCreatedAt().Time,
		})
	}
	return out, nil
}
