package githubissues

import (
	"context"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
)

// ErrNotFound is returned for a comment or issue that doesn't exist, such as
// a deleted one.
var ErrNotFound = github.ErrNotFound

// QuestionAPI is the part of GitHub's API that questions use. github.Client
// implements it. Every call takes the token of the agent's questionIdentity,
// which stays on the host.
type QuestionAPI interface {
	GetIssue(ctx context.Context, token, repo string, issue int) (github.Issue, error)
	UpdateIssueBody(ctx context.Context, token, repo string, issue int, body string) error
	CreateComment(ctx context.Context, token, repo string, issue int, body string) (github.Comment, error)
	GetComment(ctx context.Context, token, repo string, id int64) (github.Comment, error)
	// ListComments returns the issue's comments updated at or after since.
	ListComments(ctx context.Context, token, repo string, issue int, since time.Time) ([]github.Comment, error)
}
