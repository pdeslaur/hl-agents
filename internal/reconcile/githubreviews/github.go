package githubreviews

import (
	"context"
	"errors"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
)

// ListChangedLines returns the lines that a pull request changes, from the patch of each of its files.
func ListChangedLines(ctx context.Context, gh *github.Client, token, repo string, pr int) (ChangedLines, error) {
	files, err := gh.ListPullRequestFiles(ctx, token, repo, pr)
	if err != nil {
		return nil, err
	}
	changed := make(ChangedLines)
	for _, f := range files {
		if lines := ParsePatch(f.Patch); f.Path != "" && len(lines) > 0 {
			changed[f.Path] = lines
		}
	}
	return changed, nil
}

// PublishOptions configures Publish. Name and HeadSHA always come from the host, never the agent.
type PublishOptions struct {
	Token      string
	Repo       string
	Name       string
	HeadSHA    string
	CheckRunID int64 // When > 0, updates the existing check run; otherwise creates one.
	Check      Check
	Now        func() time.Time
}

// Publish completes the check run with opts.Check, and creates it first if it has to.
func Publish(ctx context.Context, gh *github.Client, opts PublishOptions) (github.CheckRun, error) {
	if opts.Name == "" {
		return github.CheckRun{}, errors.New("publish review check: name is required")
	}
	if opts.CheckRunID <= 0 && opts.HeadSHA == "" {
		return github.CheckRun{}, errors.New("publish review check: head_sha is required")
	}

	now := opts.Now
	if now == nil {
		now = time.Now
	}
	req := github.CheckRunRequest{
		Name:        opts.Name,
		Status:      StatusCompleted,
		Conclusion:  opts.Check.Conclusion,
		CompletedAt: now(),
		Output:      &opts.Check.Output,
	}

	if opts.CheckRunID > 0 {
		return gh.UpdateCheckRun(ctx, opts.Token, opts.Repo, opts.CheckRunID, req)
	}
	return gh.CreateCheckRun(ctx, opts.Token, opts.Repo, opts.HeadSHA, req)
}
