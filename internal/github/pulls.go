package github

import (
	"context"
	"fmt"
	"time"

	"github.com/chainguard-dev/clog"
	gogithub "github.com/google/go-github/v93/github"
)

const (
	// maxPullRequestPages bounds how many pages of pull requests one list call
	// reads.
	maxPullRequestPages = 20
	// GitHub lists at most 250 commits of a pull request.
	maxCommitPages          = 3
	maxPullRequestFilePages = MaxPullRequestFiles / perPage
	// maxReviewThreadPages bounds how many pages of review threads one list call
	// reads.
	maxReviewThreadPages = 10
)

// MaxPullRequestFiles is how many files of a pull request GitHub lists at most.
const MaxPullRequestFiles = 3000

// BranchRef is the head or base of a pull request.
type BranchRef struct {
	Ref string
	SHA string
	// Repo is in "owner/name" form, and empty when the repository was deleted.
	Repo string
}

// PullRequest is a pull request on GitHub.
type PullRequest struct {
	Number    int
	Title     string
	Body      string
	HTMLURL   string
	Author    string
	Labels    []string
	Assignees int
	Draft     bool
	Merged    bool
	UpdatedAt time.Time
	// ClosedAt is zero while the pull request is open. Merging also closes it.
	ClosedAt time.Time
	Head     BranchRef
	Base     BranchRef
	// Mergeable is nil while GitHub computes it, and in lists.
	Mergeable      *bool
	MergeableState string
}

func newPullRequest(p *gogithub.PullRequest) PullRequest {
	labels := make([]string, 0, len(p.Labels))
	for _, l := range p.Labels {
		labels = append(labels, l.GetName())
	}
	return PullRequest{
		Number:    p.GetNumber(),
		Title:     p.GetTitle(),
		Body:      p.GetBody(),
		HTMLURL:   p.GetHTMLURL(),
		Author:    p.GetUser().GetLogin(),
		Labels:    labels,
		Assignees: len(p.Assignees),
		Draft:     p.GetDraft(),
		// Lists have merged_at, but not merged.
		Merged:         p.MergedAt != nil,
		UpdatedAt:      p.GetUpdatedAt().Time,
		ClosedAt:       p.GetClosedAt().Time,
		Head:           newBranchRef(p.Head),
		Base:           newBranchRef(p.Base),
		Mergeable:      p.Mergeable,
		MergeableState: p.GetMergeableState(),
	}
}

func newBranchRef(b *gogithub.PullRequestBranch) BranchRef {
	return BranchRef{Ref: b.GetRef(), SHA: b.GetSHA(), Repo: b.GetRepo().GetFullName()}
}

// PullRequestQuery selects the pull requests that ListPullRequests returns.
type PullRequestQuery struct {
	// State is open, closed or all.
	State string
	// Branch, when set, selects those from this branch of the repository itself.
	Branch string
	// OldestFirst lists the oldest first instead of the newest.
	OldestFirst bool
}

// ListPullRequests returns repo's pull requests that match query. It reads up
// to maxPullRequestPages pages, and logs a warning when there are more.
func (c *Client) ListPullRequests(ctx context.Context, token, repo string, query PullRequestQuery) ([]PullRequest, error) {
	return c.listPullRequests(ctx, token, repo, query, maxPullRequestPages)
}

// ListAllOpenPullRequests returns every open pull request of repo, oldest first.
// Unlike ListPullRequests, it has no page limit.
func (c *Client) ListAllOpenPullRequests(ctx context.Context, token, repo string) ([]PullRequest, error) {
	return c.listPullRequests(ctx, token, repo, PullRequestQuery{State: "open", OldestFirst: true}, noPageLimit)
}

func (c *Client) listPullRequests(ctx context.Context, token, repo string, query PullRequestQuery, maxPages int) ([]PullRequest, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return nil, fmt.Errorf("list %s pull requests on %s: %w", query.State, repo, err)
	}
	opts := &gogithub.PullRequestListOptions{State: query.State, Sort: "created", Direction: "desc"}
	if query.Branch != "" {
		opts.Head = owner + ":" + query.Branch
	}
	if query.OldestFirst {
		opts.Direction = "asc"
	}
	items, more, err := readPages(maxPages, func(page gogithub.ListOptions) ([]*gogithub.PullRequest, *gogithub.Response, error) {
		opts.ListOptions = page
		return gh.PullRequests.List(ctx, owner, name, opts)
	})
	if err != nil {
		return nil, fmt.Errorf("list %s pull requests on %s: %w", query.State, repo, err)
	}
	if more {
		clog.FromContext(ctx).Warn("reached pull request page limit, the remaining pull requests are not read",
			"repo", repo, "state", query.State, "pages", maxPages, "per_page", perPage)
	}
	var out []PullRequest
	for _, i := range items {
		out = append(out, newPullRequest(i))
	}
	return out, nil
}

// GetPullRequest returns one of repo's pull requests.
func (c *Client) GetPullRequest(ctx context.Context, token, repo string, number int) (PullRequest, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return PullRequest{}, fmt.Errorf("get pull request %s: %w", issueRef(repo, number), err)
	}
	got, _, err := gh.PullRequests.Get(ctx, owner, name, number)
	if err == nil && got == nil {
		err = errEmptyResponse
	}
	if err != nil {
		return PullRequest{}, fmt.Errorf("get pull request %s: %w", issueRef(repo, number), apiError(err))
	}
	return newPullRequest(got), nil
}

// Commit is a commit of a pull request.
type Commit struct {
	// Parents counts the parent commits. A merge commit has more than one.
	Parents     int
	CommittedAt time.Time
}

// ListPullRequestCommits returns a pull request's commits, oldest first. GitHub
// lists at most 250.
func (c *Client) ListPullRequestCommits(ctx context.Context, token, repo string, number int) ([]Commit, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return nil, fmt.Errorf("list commits on %s: %w", issueRef(repo, number), err)
	}
	items, more, err := readPages(maxCommitPages, func(page gogithub.ListOptions) ([]*gogithub.RepositoryCommit, *gogithub.Response, error) {
		return gh.PullRequests.ListCommits(ctx, owner, name, number, &page)
	})
	if err != nil {
		return nil, fmt.Errorf("list commits on %s: %w", issueRef(repo, number), err)
	}
	if more {
		clog.FromContext(ctx).Warn("reached commit page limit, newer commits are not read",
			"repo", repo, "pr", number, "pages", maxCommitPages, "per_page", perPage)
	}
	var out []Commit
	for _, i := range items {
		out = append(out, Commit{
			Parents:     len(i.Parents),
			CommittedAt: i.GetCommit().GetCommitter().GetDate().Time,
		})
	}
	return out, nil
}

// PullRequestFile is a file that a pull request changes.
type PullRequestFile struct {
	Path string
	// PreviousPath is empty unless the file was renamed.
	PreviousPath string
	// Patch is the file's unified diff. It's empty for binary files and when the
	// diff is too large.
	Patch string
}

// ListPullRequestFiles returns the files that a pull request changes. GitHub
// lists at most MaxPullRequestFiles.
func (c *Client) ListPullRequestFiles(ctx context.Context, token, repo string, number int) ([]PullRequestFile, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return nil, fmt.Errorf("list files on %s: %w", issueRef(repo, number), err)
	}
	items, more, err := readPages(maxPullRequestFilePages, func(page gogithub.ListOptions) ([]*gogithub.CommitFile, *gogithub.Response, error) {
		return gh.PullRequests.ListFiles(ctx, owner, name, number, &page)
	})
	if err != nil {
		return nil, fmt.Errorf("list files on %s: %w", issueRef(repo, number), err)
	}
	if more {
		clog.FromContext(ctx).Warn("reached file page limit, the remaining files are not read",
			"repo", repo, "pr", number, "pages", maxPullRequestFilePages, "per_page", perPage)
	}
	var out []PullRequestFile
	for _, i := range items {
		out = append(out, PullRequestFile{Path: i.GetFilename(), PreviousPath: i.GetPreviousFilename(), Patch: i.GetPatch()})
	}
	return out, nil
}

// ReviewThread is a thread of review comments on a pull request.
type ReviewThread struct {
	Resolved bool
	Path     string
	// Line is 0 when the thread isn't on a line of the current diff.
	Line int
	// Comments are the last 20 of the thread, oldest first.
	Comments []ReviewComment
}

// ReviewComment is a comment in a ReviewThread.
type ReviewComment struct {
	Body    string
	HTMLURL string
	// Author is empty when the account was deleted.
	Author string
	// AuthorType is User or Bot, among others.
	AuthorType        string
	AuthorAssociation string
}

const reviewThreadsQuery = `query($owner: String!, $name: String!, $number: Int!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 100, after: $cursor) {
        pageInfo {
          hasNextPage
          endCursor
        }
        nodes {
          isResolved
          path
          line
          comments(last: 20) {
            nodes {
              author {
                __typename
                login
              }
              authorAssociation
              body
              url
            }
          }
        }
      }
    }
  }
}`

type reviewThreadsPage struct {
	Repository struct {
		PullRequest struct {
			ReviewThreads struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []struct {
					IsResolved bool   `json:"isResolved"`
					Path       string `json:"path"`
					Line       int    `json:"line"`
					Comments   struct {
						Nodes []struct {
							Author struct {
								TypeName string `json:"__typename"`
								Login    string `json:"login"`
							} `json:"author"`
							AuthorAssociation string `json:"authorAssociation"`
							Body              string `json:"body"`
							URL               string `json:"url"`
						} `json:"nodes"`
					} `json:"comments"`
				} `json:"nodes"`
			} `json:"reviewThreads"`
		} `json:"pullRequest"`
	} `json:"repository"`
}

// ListReviewThreads returns a pull request's review threads, resolved ones
// included. It reads up to maxReviewThreadPages pages, and logs a warning when
// there are more.
func (c *Client) ListReviewThreads(ctx context.Context, token, repo string, number int) ([]ReviewThread, error) {
	_, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return nil, fmt.Errorf("list review threads on %s: %w", issueRef(repo, number), err)
	}
	variables := map[string]any{"owner": owner, "name": name, "number": number}
	var out []ReviewThread
	for range maxReviewThreadPages {
		var page reviewThreadsPage
		if err := c.GraphQL(ctx, token, reviewThreadsQuery, variables, &page); err != nil {
			return nil, fmt.Errorf("list review threads on %s: %w", issueRef(repo, number), err)
		}
		threads := page.Repository.PullRequest.ReviewThreads
		for _, n := range threads.Nodes {
			th := ReviewThread{Resolved: n.IsResolved, Path: n.Path, Line: n.Line}
			for _, rc := range n.Comments.Nodes {
				th.Comments = append(th.Comments, ReviewComment{
					Body:              rc.Body,
					HTMLURL:           rc.URL,
					Author:            rc.Author.Login,
					AuthorType:        rc.Author.TypeName,
					AuthorAssociation: rc.AuthorAssociation,
				})
			}
			out = append(out, th)
		}
		if !threads.PageInfo.HasNextPage {
			return out, nil
		}
		variables["cursor"] = threads.PageInfo.EndCursor
	}
	clog.FromContext(ctx).Warn("reached review thread page limit, the remaining threads are not read",
		"repo", repo, "pr", number, "pages", maxReviewThreadPages, "per_page", perPage)
	return out, nil
}
