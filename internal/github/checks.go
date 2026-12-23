package github

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/chainguard-dev/clog"
	gogithub "github.com/google/go-github/v93/github"
)

const (
	// maxCheckRunPages bounds how many pages of check runs one list call reads.
	maxCheckRunPages = 20
	// maxCheckSuitePages bounds how many pages of check suites one list call
	// reads.
	maxCheckSuitePages = 10
)

// CheckRun is a check run on a commit.
type CheckRun struct {
	ID   int64
	Name string
	// App is the slug of the GitHub App that published it.
	App        string
	Status     string
	Conclusion string
	HTMLURL    string
	DetailsURL string
	Title      string
	Summary    string
	Text       string
}

func newCheckRun(r *gogithub.CheckRun) CheckRun {
	return CheckRun{
		ID:         r.GetID(),
		Name:       r.GetName(),
		App:        r.GetApp().GetSlug(),
		Status:     r.GetStatus(),
		Conclusion: r.GetConclusion(),
		HTMLURL:    r.GetHTMLURL(),
		DetailsURL: r.GetDetailsURL(),
		Title:      r.GetOutput().GetTitle(),
		Summary:    r.GetOutput().GetSummary(),
		Text:       r.GetOutput().GetText(),
	}
}

// CheckRunRequest is what CreateCheckRun and UpdateCheckRun send. Name is
// required, and other empty fields are left out.
type CheckRunRequest struct {
	Name        string
	Status      string
	Conclusion  string
	CompletedAt time.Time
	Output      *CheckOutput
}

// CheckOutput is the text of a check run.
type CheckOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Text    string `json:"text,omitempty"`
	// Annotations can have at most 50 entries, GitHub's limit per request.
	Annotations []CheckAnnotation `json:"annotations,omitempty"`
}

// CheckAnnotation is a note on lines of a pull request's diff.
type CheckAnnotation struct {
	Path      string `json:"path"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	// AnnotationLevel is notice, warning or failure.
	AnnotationLevel string `json:"annotationLevel"`
	Title           string `json:"title,omitempty"`
	Message         string `json:"message"`
}

// CreateCheckRun adds a check run to a commit.
func (c *Client) CreateCheckRun(ctx context.Context, token, repo, sha string, req CheckRunRequest) (CheckRun, error) {
	if req.Name == "" {
		return CheckRun{}, errors.New("create check run: name is required")
	}
	if sha == "" {
		return CheckRun{}, errors.New("create check run: commit is required")
	}
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return CheckRun{}, fmt.Errorf("create check run %q on %s@%s: %w", req.Name, repo, sha, err)
	}
	created, _, err := gh.Checks.CreateCheckRun(ctx, owner, name, gogithub.CreateCheckRunOptions{
		Name:        req.Name,
		HeadSHA:     sha,
		Status:      optional(req.Status),
		Conclusion:  optional(req.Conclusion),
		CompletedAt: checkTime(req.CompletedAt),
		Output:      checkRunOutput(req.Output),
	})
	if err != nil {
		return CheckRun{}, fmt.Errorf("create check run %q on %s@%s: %w", req.Name, repo, sha, apiError(err))
	}
	if created.GetID() == 0 {
		return CheckRun{}, fmt.Errorf("create check run %q on %s@%s: response has no check run ID", req.Name, repo, sha)
	}
	return newCheckRun(created), nil
}

// UpdateCheckRun changes the check run with this id.
func (c *Client) UpdateCheckRun(ctx context.Context, token, repo string, id int64, req CheckRunRequest) (CheckRun, error) {
	if id <= 0 {
		return CheckRun{}, errors.New("update check run: id must be positive")
	}
	if req.Name == "" {
		return CheckRun{}, errors.New("update check run: name is required")
	}
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return CheckRun{}, fmt.Errorf("update check run %d on %s: %w", id, repo, err)
	}
	updated, _, err := gh.Checks.UpdateCheckRun(ctx, owner, name, id, gogithub.UpdateCheckRunOptions{
		Name:        req.Name,
		Status:      optional(req.Status),
		Conclusion:  optional(req.Conclusion),
		CompletedAt: checkTime(req.CompletedAt),
		Output:      checkRunOutput(req.Output),
	})
	if err == nil && updated == nil {
		err = errEmptyResponse
	}
	if err != nil {
		return CheckRun{}, fmt.Errorf("update check run %d on %s: %w", id, repo, apiError(err))
	}
	out := newCheckRun(updated)
	out.ID = id
	return out, nil
}

// optional returns nil for an empty s, so that the request leaves it out.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func checkTime(t time.Time) *gogithub.Timestamp {
	if t.IsZero() {
		return nil
	}
	return &gogithub.Timestamp{Time: t.UTC().Truncate(time.Second)}
}

func checkRunOutput(o *CheckOutput) *gogithub.CheckRunOutput {
	if o == nil {
		return nil
	}
	out := &gogithub.CheckRunOutput{Title: &o.Title, Summary: &o.Summary, Text: optional(o.Text)}
	for _, a := range o.Annotations {
		out.Annotations = append(out.Annotations, &gogithub.CheckRunAnnotation{
			Path:            &a.Path,
			StartLine:       &a.StartLine,
			EndLine:         &a.EndLine,
			AnnotationLevel: &a.AnnotationLevel,
			Title:           optional(a.Title),
			Message:         &a.Message,
		})
	}
	return out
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
		out = append(out, newCheckRun(i))
	}
	return out, nil
}

// CheckSuite is the group of check runs that one GitHub App has on a commit.
// GitHub Actions has one per workflow run, from before its jobs start.
type CheckSuite struct {
	// App is the slug of the GitHub App.
	App        string
	Status     string
	Conclusion string
	// CheckRuns counts the check runs in it. A suite without any can stay queued
	// forever, because GitHub creates one for each app on every push.
	CheckRuns int
	CreatedAt time.Time
}

// ListCheckSuites returns the check suites of a commit. It reads up to
// maxCheckSuitePages pages, and logs a warning when there are more.
func (c *Client) ListCheckSuites(ctx context.Context, token, repo, sha string) ([]CheckSuite, error) {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return nil, fmt.Errorf("list check suites on %s@%s: %w", repo, sha, err)
	}
	items, more, err := readPages(maxCheckSuitePages, func(page gogithub.ListOptions) ([]*gogithub.CheckSuite, *gogithub.Response, error) {
		got, resp, err := gh.Checks.ListCheckSuitesForRef(ctx, owner, name, sha, &gogithub.ListCheckSuiteOptions{ListOptions: page})
		if err != nil {
			return nil, resp, err
		}
		if got == nil {
			return nil, resp, errEmptyResponse
		}
		return got.CheckSuites, resp, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list check suites on %s@%s: %w", repo, sha, err)
	}
	if more {
		clog.FromContext(ctx).Warn("reached check suite page limit, the remaining check suites are not read",
			"repo", repo, "sha", sha, "pages", maxCheckSuitePages, "per_page", perPage)
	}
	var out []CheckSuite
	for _, i := range items {
		out = append(out, CheckSuite{
			App:        i.GetApp().GetSlug(),
			Status:     i.GetStatus(),
			Conclusion: i.GetConclusion(),
			CheckRuns:  int(i.GetLatestCheckRunsCount()),
			CreatedAt:  i.GetCreatedAt().Time,
		})
	}
	return out, nil
}
