package question

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
)

// DefaultAPIURL is the GitHub REST API base URL.
const DefaultAPIURL = github.DefaultAPIURL

// ErrNotFound is returned for a comment or issue that doesn't exist, such as
// a deleted one.
var ErrNotFound = github.ErrNotFound

// Comment is a comment on an issue.
type Comment struct {
	ID                int64
	Body              string
	HTMLURL           string
	Author            string
	AuthorAssociation string
	CreatedAt         time.Time
}

// Issue is the part of an issue that questions need.
type Issue struct {
	State string
	Body  string
}

// API is the part of GitHub's REST API that questions use. Every call takes
// the token of the agent's questionIdentity, which stays on the host.
type API interface {
	GetIssue(ctx context.Context, token, repo string, issue int) (Issue, error)
	UpdateIssueBody(ctx context.Context, token, repo string, issue int, body string) error
	CreateComment(ctx context.Context, token, repo string, issue int, body string) (Comment, error)
	GetComment(ctx context.Context, token, repo string, id int64) (Comment, error)
	// ListComments returns the issue's comments updated at or after since.
	ListComments(ctx context.Context, token, repo string, issue int, since time.Time) ([]Comment, error)
}

// GitHub implements API with GitHub's REST API.
type GitHub struct {
	Client *github.Client
}

type rawComment struct {
	ID                int64     `json:"id"`
	Body              string    `json:"body"`
	HTMLURL           string    `json:"html_url"`
	AuthorAssociation string    `json:"author_association"`
	CreatedAt         time.Time `json:"created_at"`
	User              struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (c rawComment) comment() Comment {
	return Comment{
		ID:                c.ID,
		Body:              c.Body,
		HTMLURL:           c.HTMLURL,
		Author:            c.User.Login,
		AuthorAssociation: c.AuthorAssociation,
		CreatedAt:         c.CreatedAt,
	}
}

// GetIssue implements API.
func (g *GitHub) GetIssue(ctx context.Context, token, repo string, issue int) (Issue, error) {
	var raw struct {
		State string `json:"state"`
		Body  string `json:"body"`
	}
	if err := g.client().Do(ctx, http.MethodGet, issuePath(repo, issue), token, nil, &raw); err != nil {
		return Issue{}, fmt.Errorf("get issue %s#%d: %w", repo, issue, err)
	}
	return Issue{State: raw.State, Body: raw.Body}, nil
}

// UpdateIssueBody implements API.
func (g *GitHub) UpdateIssueBody(ctx context.Context, token, repo string, issue int, body string) error {
	if err := g.client().Do(ctx, http.MethodPatch, issuePath(repo, issue), token, map[string]string{"body": body}, nil); err != nil {
		return fmt.Errorf("update issue %s#%d: %w", repo, issue, err)
	}
	return nil
}

// CreateComment implements API.
func (g *GitHub) CreateComment(ctx context.Context, token, repo string, issue int, body string) (Comment, error) {
	var raw rawComment
	if err := g.client().Do(ctx, http.MethodPost, issuePath(repo, issue)+"/comments", token, map[string]string{"body": body}, &raw); err != nil {
		return Comment{}, fmt.Errorf("comment on %s#%d: %w", repo, issue, err)
	}
	if raw.ID == 0 {
		return Comment{}, fmt.Errorf("comment on %s#%d: response has no comment ID", repo, issue)
	}
	return raw.comment(), nil
}

// GetComment implements API.
func (g *GitHub) GetComment(ctx context.Context, token, repo string, id int64) (Comment, error) {
	var raw rawComment
	p := "/repos/" + repo + "/issues/comments/" + strconv.FormatInt(id, 10)
	if err := g.client().Do(ctx, http.MethodGet, p, token, nil, &raw); err != nil {
		return Comment{}, fmt.Errorf("get comment %d on %s: %w", id, repo, err)
	}
	return raw.comment(), nil
}

// maxCommentPages bounds how many pages of comments one call reads.
const maxCommentPages = 10

// ListComments implements API.
func (g *GitHub) ListComments(ctx context.Context, token, repo string, issue int, since time.Time) ([]Comment, error) {
	var out []Comment
	for page := 1; page <= maxCommentPages; page++ {
		q := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if !since.IsZero() {
			q.Set("since", since.UTC().Format(time.RFC3339))
		}
		var raw []rawComment
		if err := g.client().Do(ctx, http.MethodGet, issuePath(repo, issue)+"/comments?"+q.Encode(), token, nil, &raw); err != nil {
			return nil, fmt.Errorf("list comments on %s#%d: %w", repo, issue, err)
		}
		for _, c := range raw {
			out = append(out, c.comment())
		}
		if len(raw) < 100 {
			break
		}
	}
	return out, nil
}

func issuePath(repo string, issue int) string {
	return "/repos/" + repo + "/issues/" + strconv.Itoa(issue)
}

func (g *GitHub) client() *github.Client {
	if g != nil && g.Client != nil {
		return g.Client
	}
	return &github.Client{}
}
