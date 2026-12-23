package github

import (
	"context"
	"fmt"
	"time"

	"github.com/chainguard-dev/clog"
	gogithub "github.com/google/go-github/v93/github"
)

// maxIssuePages bounds how many pages of issues one list call reads.
const maxIssuePages = 20

// Issue is an issue on GitHub.
type Issue struct {
	Number  int
	State   string
	Title   string
	Body    string
	HTMLURL string
	Author  string
	Labels  []string
	// IsPullRequest is whether it's a pull request, which GetIssue also returns.
	IsPullRequest bool
	// ClosedAt is zero while the issue is open.
	ClosedAt time.Time
	// SubIssues counts all sub-issues, and CompletedSubIssues the closed ones.
	SubIssues          int
	CompletedSubIssues int
	// OpenBlockers counts the open issues that block this one.
	OpenBlockers int
}

func newIssue(i *gogithub.Issue) Issue {
	labels := make([]string, 0, len(i.Labels))
	for _, l := range i.Labels {
		labels = append(labels, l.GetName())
	}
	return Issue{
		Number:   i.GetNumber(),
		State:    i.GetState(),
		Title:    i.GetTitle(),
		Body:     i.GetBody(),
		HTMLURL:  i.GetHTMLURL(),
		Author:   i.GetUser().GetLogin(),
		Labels:   labels,
		ClosedAt: i.GetClosedAt().Time,

		IsPullRequest: i.IsPullRequest(),

		SubIssues:          i.GetSubIssuesSummary().GetTotal(),
		CompletedSubIssues: i.GetSubIssuesSummary().GetCompleted(),
		OpenBlockers:       i.GetIssueDependenciesSummary().GetBlockedBy(),
	}
}

// GetIssue returns one of repo's issues or pull requests.
func (c *Client) GetIssue(ctx context.Context, token, repo string, number int) (Issue, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return Issue{}, fmt.Errorf("get issue %s: %w", issueRef(repo, number), err)
	}
	got, _, err := gh.Issues.Get(ctx, owner, name, number)
	if err == nil && got == nil {
		err = errEmptyResponse
	}
	if err != nil {
		return Issue{}, fmt.Errorf("get issue %s: %w", issueRef(repo, number), apiError(err))
	}
	return newIssue(got), nil
}

// ListOpenIssues returns repo's open issues with label, newest first and
// without pull requests. It reads up to maxIssuePages pages, and logs a warning
// when there are more.
func (c *Client) ListOpenIssues(ctx context.Context, token, repo, label string) ([]Issue, error) {
	return c.listOpenIssues(ctx, token, repo, label, "desc", maxIssuePages)
}

// ListOldestOpenIssues is ListOpenIssues with the oldest issues first. An empty
// label lists all open issues.
func (c *Client) ListOldestOpenIssues(ctx context.Context, token, repo, label string) ([]Issue, error) {
	return c.listOpenIssues(ctx, token, repo, label, "asc", maxIssuePages)
}

// ListAllOpenIssues returns every open issue of repo, oldest first and without
// pull requests. Unlike the other lists, it has no page limit.
func (c *Client) ListAllOpenIssues(ctx context.Context, token, repo string) ([]Issue, error) {
	return c.listOpenIssues(ctx, token, repo, "", "asc", noPageLimit)
}

func (c *Client) listOpenIssues(ctx context.Context, token, repo, label, direction string, maxPages int) ([]Issue, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return nil, fmt.Errorf("list open issues on %s: %w", repo, err)
	}
	opts := &gogithub.IssueListByRepoOptions{State: "open", Sort: "created", Direction: direction}
	if label != "" {
		opts.Labels = []string{label}
	}
	items, more, err := readPages(maxPages, func(page gogithub.ListOptions) ([]*gogithub.Issue, *gogithub.Response, error) {
		opts.ListOptions = page
		items, resp, err := gh.Issues.ListByRepo(ctx, owner, name, opts)
		if err == nil {
			// GitHub refuses page numbers over 100 without this cursor.
			opts.After = resp.After
		}
		return items, resp, err
	})
	if err != nil {
		return nil, fmt.Errorf("list open issues on %s: %w", repo, err)
	}
	if more {
		clog.FromContext(ctx).Warn("reached issue page limit, the remaining issues are not read",
			"repo", repo, "label", label, "pages", maxPages, "per_page", perPage)
	}
	var out []Issue
	for _, i := range items {
		if !i.IsPullRequest() {
			out = append(out, newIssue(i))
		}
	}
	return out, nil
}

// CreateIssue opens an issue on repo.
func (c *Client) CreateIssue(ctx context.Context, token, repo, title, body string, labels []string) (Issue, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return Issue{}, fmt.Errorf("create issue on %s: %w", repo, err)
	}
	created, _, err := gh.Issues.Create(ctx, owner, name, gogithub.CreateIssueRequest{
		Title:  title,
		Body:   &body,
		Labels: labels,
	})
	if err != nil {
		return Issue{}, fmt.Errorf("create issue on %s: %w", repo, apiError(err))
	}
	if created.GetNumber() == 0 {
		return Issue{}, fmt.Errorf("create issue on %s: response has no issue number", repo)
	}
	return newIssue(created), nil
}

// UpdateIssue replaces an issue's title, body and labels.
func (c *Client) UpdateIssue(ctx context.Context, token, repo string, number int, title, body string, labels []string) error {
	return c.editIssue(ctx, "update", token, repo, number, gogithub.UpdateIssueRequest{
		Title:  &title,
		Body:   &body,
		Labels: labels,
	})
}

// UpdateIssueBody replaces an issue's body.
func (c *Client) UpdateIssueBody(ctx context.Context, token, repo string, number int, body string) error {
	return c.editIssue(ctx, "update", token, repo, number, gogithub.UpdateIssueRequest{Body: &body})
}

// CloseIssue closes an issue as completed.
func (c *Client) CloseIssue(ctx context.Context, token, repo string, number int) error {
	return c.editIssue(ctx, "close", token, repo, number, gogithub.UpdateIssueRequest{
		State:       new("closed"),
		StateReason: new("completed"),
	})
}

// editIssue sends req for an issue. verb says what it does in errors.
func (c *Client) editIssue(ctx context.Context, verb, token, repo string, number int, req gogithub.UpdateIssueRequest) error {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return fmt.Errorf("%s issue %s: %w", verb, issueRef(repo, number), err)
	}
	if _, _, err := gh.Issues.Update(ctx, owner, name, number, req); err != nil {
		return fmt.Errorf("%s issue %s: %w", verb, issueRef(repo, number), apiError(err))
	}
	return nil
}
