package reconcile

import (
	"context"
	"slices"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// FindingCIFailure is the Kind of the findings that FailedChecks returns.
const FindingCIFailure = "ci_failure"

// Bounds on the findings of a work item, whose text is untrusted, before they reach an agent prompt.
const (
	MaxFindingNameBytes    = 256
	MaxFindingSummaryBytes = 2048
	MaxFindingOutputBytes  = 8192
	MaxFindings            = 20
)

// FailedChecks returns the check runs on commit sha that ended with one of conclusions, which are lowercase, up to
// MaxFindings. When pending is true, some are still running and there are no findings yet.
func FailedChecks(ctx context.Context, client *github.Client, token, repo, sha string, conclusions []string) (findings []PRFinding, pending bool, err error) {
	runs, err := client.ListCheckRuns(ctx, token, repo, sha)
	if err != nil {
		return nil, false, err
	}

	for _, cr := range runs {
		if !strings.EqualFold(cr.Status, "completed") {
			return nil, true, nil
		}
	}

	for _, cr := range runs {
		conclusion := strings.ToLower(cr.Conclusion)
		if !slices.Contains(conclusions, conclusion) {
			continue
		}
		if len(findings) >= MaxFindings {
			break
		}

		summaryText := strings.TrimSpace(cr.Title)
		if s := strings.TrimSpace(cr.Summary); s != "" {
			if summaryText != "" {
				summaryText += "\n\n" + s
			} else {
				summaryText = s
			}
		}

		detailsURL := untrusted.URL(cr.HTMLURL)
		if detailsURL == "" {
			detailsURL = untrusted.URL(cr.DetailsURL)
		}

		findings = append(findings, PRFinding{
			Kind:       FindingCIFailure,
			Name:       untrusted.Wrap(cr.Name, MaxFindingNameBytes),
			Conclusion: conclusion,
			Summary:    untrusted.Wrap(summaryText, MaxFindingSummaryBytes),
			Output:     untrusted.Wrap(cr.Text, MaxFindingOutputBytes),
			DetailsURL: detailsURL,
		})
	}
	return findings, false, nil
}
