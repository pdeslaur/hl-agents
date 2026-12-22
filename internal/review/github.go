package review

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/pdeslaur/hl-agents/internal/github"
)

// maxPRFilePages bounds how many pages of pull request files one call reads.
// GitHub caps pull request file lists at 3,000 files (30 pages of 100).
const maxPRFilePages = 30

// CheckRun is the created or updated check run returned by GitHub.
type CheckRun struct {
	ID      int64  `json:"id"`
	HTMLURL string `json:"html_url"`
}

// CreateCheckRequest creates a check run on a commit.
type CreateCheckRequest struct {
	Name        string       `json:"name"`
	HeadSHA     string       `json:"head_sha"`
	Status      string       `json:"status,omitempty"`
	Conclusion  string       `json:"conclusion,omitempty"`
	ExternalID  string       `json:"external_id,omitempty"`
	StartedAt   string       `json:"started_at,omitempty"`
	CompletedAt string       `json:"completed_at,omitempty"`
	Output      *CheckOutput `json:"output,omitempty"`
}

// UpdateCheckRequest updates an existing check run.
type UpdateCheckRequest struct {
	Name        string       `json:"name,omitempty"`
	Status      string       `json:"status,omitempty"`
	Conclusion  string       `json:"conclusion,omitempty"`
	CompletedAt string       `json:"completed_at,omitempty"`
	Output      *CheckOutput `json:"output,omitempty"`
}

// API is the part of GitHub's REST API that reviews use.
type API interface {
	CreateCheckRun(ctx context.Context, token, repo string, req CreateCheckRequest) (CheckRun, error)
	UpdateCheckRun(ctx context.Context, token, repo string, id int64, req UpdateCheckRequest) (CheckRun, error)
	ListPRChangedLines(ctx context.Context, token, repo string, pr int) (ChangedLines, error)
}

// GitHub implements API with GitHub's REST API using the shared github.Client.
type GitHub struct {
	Client *github.Client
}

// CreateCheckRun implements API.
func (g *GitHub) CreateCheckRun(ctx context.Context, token, repo string, req CreateCheckRequest) (CheckRun, error) {
	if req.Name == "" {
		return CheckRun{}, errors.New("create check run: name is required")
	}
	if req.HeadSHA == "" {
		return CheckRun{}, errors.New("create check run: head_sha is required")
	}
	var cr CheckRun
	p := "/repos/" + repo + "/check-runs"
	if err := g.client().Do(ctx, http.MethodPost, p, token, req, &cr); err != nil {
		return CheckRun{}, fmt.Errorf("create check run %q on %s@%s: %w", req.Name, repo, req.HeadSHA, err)
	}
	if cr.ID == 0 {
		return CheckRun{}, fmt.Errorf("create check run %q on %s@%s: response has no check run ID", req.Name, repo, req.HeadSHA)
	}
	return cr, nil
}

// UpdateCheckRun implements API.
func (g *GitHub) UpdateCheckRun(ctx context.Context, token, repo string, id int64, req UpdateCheckRequest) (CheckRun, error) {
	if id <= 0 {
		return CheckRun{}, errors.New("update check run: id must be positive")
	}
	var cr CheckRun
	p := "/repos/" + repo + "/check-runs/" + strconv.FormatInt(id, 10)
	if err := g.client().Do(ctx, http.MethodPatch, p, token, req, &cr); err != nil {
		return CheckRun{}, fmt.Errorf("update check run %d on %s: %w", id, repo, err)
	}
	if cr.ID == 0 {
		cr.ID = id
	}
	return cr, nil
}

// ListPRChangedLines implements API by listing a pull request's files and
// extracting the head-side added/modified line numbers from each file's patch.
func (g *GitHub) ListPRChangedLines(ctx context.Context, token, repo string, pr int) (ChangedLines, error) {
	changed := make(ChangedLines)
	for page := 1; page <= maxPRFilePages; page++ {
		q := url.Values{
			"per_page": {"100"},
			"page":     {strconv.Itoa(page)},
		}
		var files []struct {
			Filename string `json:"filename"`
			Patch    string `json:"patch"`
		}
		p := fmt.Sprintf("/repos/%s/pulls/%d/files?%s", repo, pr, q.Encode())
		if err := g.client().Do(ctx, http.MethodGet, p, token, nil, &files); err != nil {
			return nil, fmt.Errorf("list files on %s#%d: %w", repo, pr, err)
		}
		for _, f := range files {
			if f.Filename == "" || f.Patch == "" {
				continue
			}
			if lines := ParsePatch(f.Patch); len(lines) > 0 {
				changed[f.Filename] = lines
			}
		}
		if len(files) < 100 {
			break
		}
	}
	return changed, nil
}

func (g *GitHub) client() *github.Client {
	if g != nil && g.Client != nil {
		return g.Client
	}
	return &github.Client{}
}

// PublishOptions configures publishing a review check run from a findings
// directory. Name and HeadSHA are always supplied by the host, never the agent.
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

// Publish reads FileName from opts.Dir, turns it into a completed check
// (Failure, Success, or Neutral), and creates or updates the check run via api.
// A missing or invalid findings file is not an error: it publishes a Neutral
// check with the reason.
func Publish(ctx context.Context, api API, opts PublishOptions) (CheckRun, Check, error) {
	if api == nil {
		return CheckRun{}, Check{}, errors.New("publish review check: nil API")
	}
	if opts.Name == "" {
		return CheckRun{}, Check{}, errors.New("publish review check: name is required")
	}
	if opts.CheckRunID <= 0 && opts.HeadSHA == "" {
		return CheckRun{}, Check{}, errors.New("publish review check: head_sha is required")
	}

	res, readErr := ReadFile(opts.Dir, opts.Secret)
	chk := BuildCheck(res, readErr, opts.Changed)

	now := opts.Now
	if now == nil {
		now = time.Now
	}
	completedAt := now().UTC().Format(time.RFC3339)

	output := chk.Output
	var (
		cr  CheckRun
		err error
	)
	if opts.CheckRunID > 0 {
		cr, err = api.UpdateCheckRun(ctx, opts.Token, opts.Repo, opts.CheckRunID, UpdateCheckRequest{
			Name:        opts.Name,
			Status:      StatusCompleted,
			Conclusion:  chk.Conclusion,
			CompletedAt: completedAt,
			Output:      &output,
		})
	} else {
		cr, err = api.CreateCheckRun(ctx, opts.Token, opts.Repo, CreateCheckRequest{
			Name:        opts.Name,
			HeadSHA:     opts.HeadSHA,
			Status:      StatusCompleted,
			Conclusion:  chk.Conclusion,
			CompletedAt: completedAt,
			Output:      &output,
		})
	}
	if err != nil {
		return CheckRun{}, chk, err
	}
	return cr, chk, nil
}
