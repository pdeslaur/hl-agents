package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	gogithub "github.com/google/go-github/v94/github"
)

// EnsureLabel creates a label on repo unless it exists. An existing label keeps its color and description.
func (c *Client) EnsureLabel(ctx context.Context, token, repo, label, color, description string) error {
	gh, owner, name, err := c.repoClient(token, repo)
	if err != nil {
		return fmt.Errorf("check label %q on %s: %w", label, repo, err)
	}
	_, _, err = gh.Issues.GetLabel(ctx, owner, name, label)
	if err == nil {
		return nil
	}
	if err := apiError(err); !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("check label %q on %s: %w", label, repo, err)
	}

	req := gogithub.CreateIssueLabelRequest{Name: label}
	if color != "" {
		req.Color = &color
	}
	if description != "" {
		req.Description = &description
	}
	if _, _, err := gh.Issues.CreateLabel(ctx, owner, name, req); err != nil {
		err = apiError(err)
		var statusErr *StatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusUnprocessableEntity && strings.Contains(statusErr.Body, "already_exists") {
			return nil
		}
		return fmt.Errorf("create label %q on %s: %w", label, repo, err)
	}
	return nil
}
