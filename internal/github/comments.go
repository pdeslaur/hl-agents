package github

import (
	"context"
	"fmt"
	"time"

	"github.com/chainguard-dev/clog"
	gogithub "github.com/google/go-github/v93/github"
)

// maxCommentPages bounds how many pages of comments one list call reads.
const maxCommentPages = 10

// Comment is a comment on an issue.
type Comment struct {
	ID      int64
	Body    string
	HTMLURL string
	Author  string
	// AuthorType is User or Bot, among others.
	AuthorType        string
	AuthorAssociation string
	CreatedAt         time.Time
}

func newComment(c *gogithub.IssueComment) Comment {
	return Comment{
		ID:                c.GetID(),
		Body:              c.GetBody(),
		HTMLURL:           c.GetHTMLURL(),
		Author:            c.GetUser().GetLogin(),
		AuthorType:        c.GetUser().GetType(),
		AuthorAssociation: c.GetAuthorAssociation(),
		CreatedAt:         c.GetCreatedAt().Time,
	}
}

// CreateComment comments on an issue.
func (c *Client) CreateComment(ctx context.Context, token, repo string, number int, body string) (Comment, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return Comment{}, fmt.Errorf("comment on %s: %w", issueRef(repo, number), err)
	}
	created, _, err := gh.Issues.CreateComment(ctx, owner, name, number, gogithub.IssueCommentRequest{Body: body})
	if err != nil {
		return Comment{}, fmt.Errorf("comment on %s: %w", issueRef(repo, number), apiError(err))
	}
	if created.GetID() == 0 {
		return Comment{}, fmt.Errorf("comment on %s: response has no comment ID", issueRef(repo, number))
	}
	return newComment(created), nil
}

// GetComment returns the issue comment with this id.
func (c *Client) GetComment(ctx context.Context, token, repo string, id int64) (Comment, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return Comment{}, fmt.Errorf("get comment %d on %s: %w", id, repo, err)
	}
	got, _, err := gh.Issues.GetComment(ctx, owner, name, id)
	if err == nil && got == nil {
		err = errEmptyResponse
	}
	if err != nil {
		return Comment{}, fmt.Errorf("get comment %d on %s: %w", id, repo, apiError(err))
	}
	return newComment(got), nil
}

// ListComments returns an issue's comments updated at or after since, or all
// of them when since is zero. It reads up to maxCommentPages pages, and logs a
// warning when there are more.
func (c *Client) ListComments(ctx context.Context, token, repo string, number int, since time.Time) ([]Comment, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return nil, fmt.Errorf("list comments on %s: %w", issueRef(repo, number), err)
	}
	opts := &gogithub.IssueListCommentsOptions{}
	if !since.IsZero() {
		opts.Since = new(since.UTC())
	}
	items, more, err := readPages(maxCommentPages, func(page gogithub.ListOptions) ([]*gogithub.IssueComment, *gogithub.Response, error) {
		opts.ListOptions = page
		return gh.Issues.ListComments(ctx, owner, name, number, opts)
	})
	if err != nil {
		return nil, fmt.Errorf("list comments on %s: %w", issueRef(repo, number), err)
	}
	if more {
		clog.FromContext(ctx).Warn("reached comment page limit, newer comments are not read",
			"repo", repo, "issue", number, "pages", maxCommentPages, "per_page", perPage)
	}
	var out []Comment
	for _, i := range items {
		out = append(out, newComment(i))
	}
	return out, nil
}
