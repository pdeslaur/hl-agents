package github

import (
	"context"
	"fmt"
	"net/url"
)

// GetDefaultBranch returns the name of repo's default branch.
func (c *Client) GetDefaultBranch(ctx context.Context, token, repo string) (string, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return "", fmt.Errorf("get repository %s: %w", repo, err)
	}
	got, _, err := gh.Repositories.Get(ctx, owner, name)
	if err != nil {
		return "", fmt.Errorf("get repository %s: %w", repo, apiError(err))
	}
	if got.GetDefaultBranch() == "" {
		return "", fmt.Errorf("get repository %s: response has no default branch", repo)
	}
	return got.GetDefaultBranch(), nil
}

// GetBranchCommit returns the SHA of the commit that branch points to.
func (c *Client) GetBranchCommit(ctx context.Context, token, repo, branch string) (string, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return "", fmt.Errorf("get commit of %s (%s): %w", repo, branch, err)
	}
	got, _, err := gh.Git.GetRef(ctx, owner, name, "heads/"+branch)
	if err == nil && got.GetObject().GetSHA() == "" {
		err = errEmptyResponse
	}
	if err != nil {
		return "", fmt.Errorf("get commit of %s (%s): %w", repo, branch, apiError(err))
	}
	return got.GetObject().GetSHA(), nil
}

// Tree is the content of a git tree and all the trees below it.
type Tree struct {
	SHA string
	// Truncated is set when GitHub left entries out because there are too many.
	Truncated bool
	Entries   []TreeEntry
}

// TreeEntry is a file or directory in a Tree.
type TreeEntry struct {
	Path string
	// Type is tree for a directory, and blob for a file.
	Type string
	SHA  string
}

// GetTree returns the whole tree of ref, a branch or a SHA. For a branch or a commit, GitHub sets Tree.SHA to the
// commit's SHA, not the tree's.
func (c *Client) GetTree(ctx context.Context, token, repo, ref string) (Tree, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return Tree{}, fmt.Errorf("get tree of %s (%s): %w", repo, ref, err)
	}
	// go-github puts the name in the path as it is, and branches can have a slash.
	got, _, err := gh.Git.GetTree(ctx, owner, name, url.PathEscape(ref), true)
	if err == nil && got == nil {
		err = errEmptyResponse
	}
	if err != nil {
		return Tree{}, fmt.Errorf("get tree of %s (%s): %w", repo, ref, apiError(err))
	}
	out := Tree{SHA: got.GetSHA(), Truncated: got.GetTruncated()}
	for _, e := range got.Entries {
		out.Entries = append(out.Entries, TreeEntry{Path: e.GetPath(), Type: e.GetType(), SHA: e.GetSHA()})
	}
	return out, nil
}
