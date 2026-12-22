package findings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/github"
)

// maxIssuePages bounds how many pages of open issues one list call reads.
const maxIssuePages = 20

// GitHub implements IssuesAPI with GitHub's REST API.
type GitHub struct {
	Client *github.Client
}

type rawIssue struct {
	Number      int              `json:"number"`
	Title       string           `json:"title"`
	Body        string           `json:"body"`
	HTMLURL     string           `json:"html_url"`
	PullRequest *json.RawMessage `json:"pull_request"`
	Labels      []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func (ri rawIssue) issue() Issue {
	labels := make([]string, 0, len(ri.Labels))
	for _, l := range ri.Labels {
		labels = append(labels, l.Name)
	}
	return Issue{
		Number:  ri.Number,
		Title:   ri.Title,
		Body:    ri.Body,
		HTMLURL: ri.HTMLURL,
		Labels:  labels,
	}
}

// ListOpenIssues implements IssuesAPI.
func (g *GitHub) ListOpenIssues(ctx context.Context, token, repo, label string) ([]Issue, error) {
	var out []Issue
	for page := 1; page <= maxIssuePages; page++ {
		q := url.Values{
			"state":    {"open"},
			"labels":   {label},
			"per_page": {"100"},
			"page":     {strconv.Itoa(page)},
		}
		var raw []rawIssue
		p := "/repos/" + repo + "/issues?" + q.Encode()
		if err := g.client().Do(ctx, http.MethodGet, p, token, nil, &raw); err != nil {
			return nil, fmt.Errorf("list open issues on %s: %w", repo, err)
		}
		for _, ri := range raw {
			if ri.PullRequest != nil {
				continue
			}
			out = append(out, ri.issue())
		}
		if len(raw) < 100 {
			break
		}
	}
	return out, nil
}

// EnsureLabel implements IssuesAPI.
func (g *GitHub) EnsureLabel(ctx context.Context, token, repo, name, color, description string) error {
	p := "/repos/" + repo + "/labels/" + url.PathEscape(name)
	err := g.client().Do(ctx, http.MethodGet, p, token, nil, nil)
	if err == nil {
		return nil
	}
	if !errors.Is(err, github.ErrNotFound) {
		return fmt.Errorf("check label %q on %s: %w", name, repo, err)
	}

	payload := struct {
		Name        string `json:"name"`
		Color       string `json:"color,omitempty"`
		Description string `json:"description,omitempty"`
	}{
		Name:        name,
		Color:       color,
		Description: description,
	}
	createPath := "/repos/" + repo + "/labels"
	if err := g.client().Do(ctx, http.MethodPost, createPath, token, payload, nil); err != nil {
		var statusErr *github.StatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusUnprocessableEntity && strings.Contains(statusErr.Body, "already_exists") {
			return nil
		}
		return fmt.Errorf("create label %q on %s: %w", name, repo, err)
	}
	return nil
}

// CreateIssue implements IssuesAPI.
func (g *GitHub) CreateIssue(ctx context.Context, token, repo, title, body string, labels []string) (Issue, error) {
	payload := struct {
		Title  string   `json:"title"`
		Body   string   `json:"body"`
		Labels []string `json:"labels,omitempty"`
	}{
		Title:  title,
		Body:   body,
		Labels: labels,
	}
	var raw rawIssue
	p := "/repos/" + repo + "/issues"
	if err := g.client().Do(ctx, http.MethodPost, p, token, payload, &raw); err != nil {
		return Issue{}, fmt.Errorf("create issue on %s: %w", repo, err)
	}
	if raw.Number == 0 {
		return Issue{}, fmt.Errorf("create issue on %s: response has no issue number", repo)
	}
	return raw.issue(), nil
}

// UpdateIssue implements IssuesAPI.
func (g *GitHub) UpdateIssue(ctx context.Context, token, repo string, number int, title, body string, labels []string) error {
	payload := struct {
		Title  string   `json:"title"`
		Body   string   `json:"body"`
		Labels []string `json:"labels"`
	}{
		Title:  title,
		Body:   body,
		Labels: labels,
	}
	if err := g.client().Do(ctx, http.MethodPatch, issuePath(repo, number), token, payload, nil); err != nil {
		return fmt.Errorf("update issue %s#%d: %w", repo, number, err)
	}
	return nil
}

// CreateComment implements IssuesAPI.
func (g *GitHub) CreateComment(ctx context.Context, token, repo string, number int, body string) error {
	if err := g.client().Do(ctx, http.MethodPost, issuePath(repo, number)+"/comments", token, map[string]string{"body": body}, nil); err != nil {
		return fmt.Errorf("comment on %s#%d: %w", repo, number, err)
	}
	return nil
}

// CloseIssue implements IssuesAPI.
func (g *GitHub) CloseIssue(ctx context.Context, token, repo string, number int) error {
	payload := map[string]string{
		"state":        "closed",
		"state_reason": "completed",
	}
	if err := g.client().Do(ctx, http.MethodPatch, issuePath(repo, number), token, payload, nil); err != nil {
		return fmt.Errorf("close issue %s#%d: %w", repo, number, err)
	}
	return nil
}

func issuePath(repo string, number int) string {
	return "/repos/" + repo + "/issues/" + strconv.Itoa(number)
}

func (g *GitHub) client() *github.Client {
	if g != nil && g.Client != nil {
		return g.Client
	}
	return &github.Client{}
}
