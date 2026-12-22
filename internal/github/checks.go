package github

import (
	"context"
	"fmt"

	"github.com/chainguard-dev/clog"
	gogithub "github.com/google/go-github/v93/github"
)

// maxCheckRunPages bounds how many pages of check runs one list call reads.
const maxCheckRunPages = 20

// CheckRun is a check run on a commit.
type CheckRun struct {
	Name       string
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
