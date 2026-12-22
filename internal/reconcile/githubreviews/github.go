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
	Dir        string
	Secret     string
	Changed    ChangedLines
	Now        func() time.Time
}

// Publish turns FileName in opts.Dir into a completed check, and creates or updates the check run with it.
// A missing or invalid file isn't an error: it publishes a Neutral check with the reason.
func Publish(ctx context.Context, gh *github.Client, opts PublishOptions) (github.CheckRun, Check, error) {
	if opts.Name == "" {
		return github.CheckRun{}, Check{}, errors.New("publish review check: name is required")
	}
	if opts.CheckRunID <= 0 && opts.HeadSHA == "" {
		return github.CheckRun{}, Check{}, errors.New("publish review check: head_sha is required")
	}

	res, readErr := ReadFile(opts.Dir, opts.Secret)
	chk := BuildCheck(res, readErr, opts.Changed)

	now := opts.Now
	if now == nil {
		now = time.Now
	}
	req := github.CheckRunRequest{
		Name:        opts.Name,
		Status:      StatusCompleted,
		Conclusion:  chk.Conclusion,
		CompletedAt: now(),
		Output:      &chk.Output,
	}

	var (
		cr  github.CheckRun
		err error
	)
	if opts.CheckRunID > 0 {
		cr, err = gh.UpdateCheckRun(ctx, opts.Token, opts.Repo, opts.CheckRunID, req)
	} else {
		cr, err = gh.CreateCheckRun(ctx, opts.Token, opts.Repo, opts.HeadSHA, req)
	}
	return cr, chk, err
}
