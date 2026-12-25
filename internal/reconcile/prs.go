package reconcile

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/github"
)

// PullRequest is an open GitHub pull request eligible for agent reconciliation.
type PullRequest struct {
	Number  int      `json:"number"`
	Title   string   `json:"title"`
	Body    string   `json:"body"`
	HTMLURL string   `json:"html_url"`
	Author  string   `json:"author,omitempty"`
	Labels  []string `json:"labels,omitempty"`
	HeadRef string   `json:"head_ref"`
	HeadSHA string   `json:"head_sha"`
	BaseRef string   `json:"base_ref"`
	Draft   bool     `json:"draft,omitempty"`
}

// PRFinding is one actionable problem on an open pull request. Name, Summary and Output are untrusted text,
// bounded in length and wrapped in <untrusted-content> tags.
type PRFinding struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Conclusion string `json:"conclusion,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Output     string `json:"output,omitempty"`
	DetailsURL string `json:"details_url,omitempty"`
}

// PRSelector selects open GitHub pull requests by what a list of them shows.
type PRSelector struct {
	// BranchPrefix restricts polling to PRs whose head ref has this prefix.
	BranchPrefix string
	// Label restricts polling to PRs carrying this label (case-insensitive).
	Label string
	// ExcludeLabels skips any PR carrying one of these labels (case-insensitive).
	ExcludeLabels []string
	// Authors, when non-empty, restricts selection to PRs by these GitHub logins (case-insensitive).
	Authors []string
	// SkipAssigned skips PRs that have one or more assignees.
	SkipAssigned bool
}

// Selects reports whether pr matches. It never does when pr comes from a fork or a deleted repository.
func (s PRSelector) Selects(repo string, pr github.PullRequest) bool {
	if !IsSameRepoPR(repo, pr.Head, pr.Base) || pr.Head.Ref == "" || pr.Head.SHA == "" {
		return false
	}
	if !strings.HasPrefix(pr.Head.Ref, s.BranchPrefix) {
		return false
	}
	if s.SkipAssigned && pr.Assignees > 0 {
		return false
	}
	if s.Label != "" && !containsFold(pr.Labels, s.Label) {
		return false
	}
	if s.ExcludedBy(pr) != "" {
		return false
	}
	return len(s.Authors) == 0 || containsFold(s.Authors, pr.Author)
}

// ExcludedBy returns the first of ExcludeLabels that pr has, or "" when it has none.
func (s PRSelector) ExcludedBy(pr github.PullRequest) string {
	for _, l := range s.ExcludeLabels {
		if containsFold(pr.Labels, l) {
			return l
		}
	}
	return ""
}

func containsFold(list []string, want string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, want) })
}

// MergeabilityKnown reports whether GitHub has checked pr for conflicts. pr has to be the full response, not one from a
// list.
func MergeabilityKnown(pr github.PullRequest) bool {
	return pr.Mergeable != nil && !strings.EqualFold(pr.MergeableState, "unknown")
}

// PRRunLabel returns the worktree/session/attempt label for a pull request number.
func PRRunLabel(number int) string {
	return fmt.Sprintf("pr-%d", number)
}

// PRNumber returns the number of the pull request whose PRRunLabel is label, or 0 when it's another kind of label.
func PRNumber(label string) int {
	number, err := strconv.Atoi(strings.TrimPrefix(label, "pr-"))
	if err != nil || number < 0 || PRRunLabel(number) != label {
		return 0
	}
	return number
}

// IsSameRepoPR reports whether head and base are both in repo, so that a pull request between them isn't from a fork.
func IsSameRepoPR(repo string, head, base github.BranchRef) bool {
	if !strings.EqualFold(head.Repo, repo) {
		return false
	}
	return base.Repo == "" || strings.EqualFold(head.Repo, base.Repo)
}
