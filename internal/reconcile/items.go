package reconcile

import (
	"context"
	"errors"
	"fmt"

	"github.com/pdeslaur/hl-agents/internal/github"
)

// Items are what a repository has for agents to work on. It can have only some of them, such as the ones that changed.
type Items struct {
	// Issues are open, without pull requests.
	Issues []github.Issue
	// PullRequests are open. Without them, issues that already have one look like work.
	PullRequests []github.PullRequest
	// Head is nil when it isn't known.
	Head *Head
}

// ItemKinds says which fields of Items a Matcher reads.
type ItemKinds struct {
	Issues, PullRequests, Head bool
}

// Matcher selects the items that a reconciler wants, by what lists of them show.
type Matcher interface {
	Kinds() ItemKinds
	// Match returns the keys of the items to look up with a Resolver, in the order to work on them. repo has to be
	// spelled as in the agent's repos. Match doesn't call GitHub, so an item can turn out to need no work.
	Match(repo string, items Items) ([]string, error)
}

// ErrTreeTruncated means GitHub cut a recursive tree response short, so its directory SHAs can't be trusted.
var ErrTreeTruncated = errors.New("git tree response truncated")

// Head is the last commit of a repository's default branch.
type Head struct {
	Branch string
	Commit string
	Tree   github.Tree
}

// ReadHead reads repo's Head from GitHub. It returns ErrTreeTruncated when the tree is too large.
func ReadHead(ctx context.Context, client *github.Client, token, repo string) (Head, error) {
	branch, err := client.GetDefaultBranch(ctx, token, repo)
	if err != nil {
		return Head{}, err
	}
	commit, err := client.GetBranchCommit(ctx, token, repo, branch)
	if err != nil {
		return Head{}, err
	}
	// Asking by the tree's own SHA would change the root folder's saved TreeSHA and audit it again.
	tree, err := client.GetTree(ctx, token, repo, commit)
	if err != nil {
		return Head{}, err
	}
	if tree.Truncated {
		return Head{}, fmt.Errorf("git tree for %s (%s): %w", repo, commit, ErrTreeTruncated)
	}
	return Head{Branch: branch, Commit: commit, Tree: tree}, nil
}
