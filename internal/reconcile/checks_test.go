package reconcile

import (
	"slices"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
)

// failedChecks calls FailedChecks for a commit that has runs and no pull request.
func failedChecks(t *testing.T, conclusions []string, runs ...githubtest.CheckRun) ([]PRFinding, bool) {
	t.Helper()
	gh := githubtest.New(t, "o/r", "tok")
	gh.AddIssue(githubtest.Issue{HeadSHA: "abc", CheckRuns: runs})
	client := &github.Client{APIURL: "https://api.github.example", HTTPClient: gh.HTTPClient()}
	findings, pending, err := FailedChecks(t.Context(), client, "tok", "o/r", "abc", conclusions)
	if err != nil {
		t.Fatalf("FailedChecks() error = %v, want none", err)
	}
	return findings, pending
}

func TestFailedChecksReportsOnlyTheConclusions(t *testing.T) {
	findings, pending := failedChecks(t, []string{"failure", "timed_out"},
		githubtest.CheckRun{Name: "a", Status: "completed", Conclusion: "failure"},
		githubtest.CheckRun{Name: "b", Status: "completed", Conclusion: "cancelled"},
		githubtest.CheckRun{Name: "c", Status: "completed", Conclusion: "success"},
		githubtest.CheckRun{Name: "d", Status: "completed", Conclusion: "timed_out"},
	)
	var got []string
	for _, f := range findings {
		got = append(got, f.Conclusion)
	}
	if want := []string{"failure", "timed_out"}; pending || !slices.Equal(got, want) {
		t.Errorf("FailedChecks() conclusions = %q, pending = %v, want %q and false", got, pending, want)
	}
}

func TestFailedChecksWaitsForRunningChecks(t *testing.T) {
	findings, pending := failedChecks(t, []string{"failure"},
		githubtest.CheckRun{Name: "a", Status: "completed", Conclusion: "failure"},
		githubtest.CheckRun{Name: "b", Status: "in_progress"},
	)
	if !pending || len(findings) != 0 {
		t.Errorf("FailedChecks() = %+v, pending = %v, want no findings and true", findings, pending)
	}
}

func TestFailedChecksBoundsAndWrapsText(t *testing.T) {
	long := strings.Repeat("x", 2*MaxFindingOutputBytes)
	run := githubtest.CheckRun{Name: long, Status: "completed", Conclusion: "failure", HTMLURL: "javascript:alert(1)", Summary: long, Text: long}
	findings, _ := failedChecks(t, []string{"failure"}, slices.Repeat([]githubtest.CheckRun{run}, MaxFindings+1)...)
	if len(findings) != MaxFindings {
		t.Fatalf("len(findings) = %d, want %d", len(findings), MaxFindings)
	}
	f := findings[0]
	const start, end = "<untrusted-content>", "</untrusted-content>"
	for _, field := range []struct {
		name, text string
		limit      int
	}{
		{"Name", f.Name, MaxFindingNameBytes},
		{"Summary", f.Summary, MaxFindingSummaryBytes},
		{"Output", f.Output, MaxFindingOutputBytes},
	} {
		if !strings.HasPrefix(field.text, start) || !strings.HasSuffix(field.text, end) {
			t.Errorf("%s isn't wrapped as untrusted, want it in %s", field.name, start)
		}
		if got, want := len(field.text), field.limit+len(start+end); got > want {
			t.Errorf("len(%s) = %d, want at most %d", field.name, got, want)
		}
	}
	if f.DetailsURL != "" {
		t.Errorf("DetailsURL = %q, want none for an unsafe address", f.DetailsURL)
	}
}
