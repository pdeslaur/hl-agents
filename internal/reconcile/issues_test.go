package reconcile

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestGitHubPollerNextIssue(t *testing.T) {
	var gotAuth string
	p := &GitHubPoller{
		APIURL: "https://api.github.example",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotAuth = r.Header.Get("Authorization")
				switch r.URL.Path {
				case "/repos/pdeslaur/hl-agents/issues":
					if r.URL.Query().Get("labels") != "agent" {
						t.Errorf("labels = %q, want agent", r.URL.Query().Get("labels"))
					}
					return jsonResp(http.StatusOK, `[
						{"number": 10, "title": "PR disguised as issue", "pull_request": {"url": "..."}},
						{"number": 11, "title": "Already has PR", "body": "desc 11"},
						{"number": 12, "title": "Actionable issue", "body": "fix the thing", "html_url": "https://github.com/pdeslaur/hl-agents/issues/12"}
					]`), nil
				case "/repos/pdeslaur/hl-agents/pulls":
					return jsonResp(http.StatusOK, `[
						{"head": {"ref": "agent/issue-11"}}
					]`), nil
				default:
					return jsonResp(http.StatusNotFound, `not found`), nil
				}
			}),
		},
	}

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok")
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if gotAuth != "Bearer ghs_tok" {
		t.Errorf("Authorization = %q, want Bearer ghs_tok", gotAuth)
	}
	if iss == nil || iss.Number != 12 || iss.Title != "Actionable issue" {
		t.Fatalf("NextIssue() = %+v, want #12", iss)
	}

	tmpl := "Work on #{{.Issue.Number}} ({{.Issue.Title}}) in {{.Repo}} on {{.Branch}}: {{.Issue.Body}}"
	prompt, err := RenderPrompt(tmpl, PromptData{
		Agent:  "issue-worker",
		Repo:   "pdeslaur/hl-agents",
		Label:  RunLabel(iss.Number),
		Branch: BranchName(iss.Number),
		Issue:  iss,
	})
	if err != nil {
		t.Fatalf("RenderPrompt() error = %v", err)
	}
	want := "Work on #12 (Actionable issue) in pdeslaur/hl-agents on agent/issue-12: fix the thing"
	if prompt != want {
		t.Errorf("prompt = %q, want %q", prompt, want)
	}
}

func TestGitHubPollerNoActionableIssues(t *testing.T) {
	p := &GitHubPoller{
		APIURL: "https://api.github.example",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/repos/pdeslaur/hl/issues":
					return jsonResp(http.StatusOK, `[{"number": 5, "title": "In flight"}]`), nil
				case "/repos/pdeslaur/hl/pulls":
					return jsonResp(http.StatusOK, `[{"head": {"ref": "agent/issue-5"}}]`), nil
				default:
					return jsonResp(http.StatusNotFound, ``), nil
				}
			}),
		},
	}

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl", IssueFilter{Label: "agent"}, "")
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss != nil {
		t.Fatalf("NextIssue() = %+v, want nil", iss)
	}
}

func TestGitHubPollerAPIError(t *testing.T) {
	p := &GitHubPoller{
		APIURL: "https://api.github.example",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return jsonResp(http.StatusForbidden, `rate limit exceeded`), nil
			}),
		},
	}
	_, err := p.NextIssue(context.Background(), "pdeslaur/hl", IssueFilter{Label: "agent"}, "")
	if err == nil || !strings.Contains(err.Error(), "rate limit exceeded") {
		t.Fatalf("expected API error, got %v", err)
	}
}

func TestGitHubPollerExcludeLabelsAndAuthors(t *testing.T) {
	var labeled []string
	p := &GitHubPoller{
		APIURL: "https://api.github.example",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/pdeslaur/hl-agents/issues":
					if r.URL.Query().Has("labels") {
						t.Errorf("unexpected labels query param: %q", r.URL.Query().Get("labels"))
					}
					return jsonResp(http.StatusOK, `[
						{"number": 1, "title": "Stranger issue", "user": {"login": "stranger"}, "labels": []},
						{"number": 2, "title": "Already labeled", "user": {"login": "pdeslaur"}, "labels": [{"name": "Agent"}]},
						{"number": 3, "title": "Needs human", "user": {"login": "stranger"}, "labels": [{"name": "needs-triage"}]},
						{"number": 4, "title": "Ready for triage", "user": {"login": "PDeslaur"}, "labels": [{"name": "bug"}]}
					]`), nil
				case r.Method == http.MethodPost && r.URL.Path == "/repos/pdeslaur/hl-agents/issues/1/labels":
					body, _ := io.ReadAll(r.Body)
					labeled = append(labeled, strings.TrimSpace(string(body)))
					return jsonResp(http.StatusOK, `[{"name": "needs-triage"}]`), nil
				case r.Method == http.MethodGet && r.URL.Path == "/repos/pdeslaur/hl-agents/pulls":
					return jsonResp(http.StatusOK, `[]`), nil
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					return jsonResp(http.StatusNotFound, ``), nil
				}
			}),
		},
	}

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{
		ExcludeLabels:        []string{"agent", "needs-triage"},
		Authors:              []string{"pdeslaur"},
		UntrustedAuthorLabel: "needs-triage",
	}, "ghs_tok")
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 4 || iss.Author != "PDeslaur" {
		t.Fatalf("NextIssue() = %+v, want #4 by PDeslaur", iss)
	}
	if len(labeled) != 1 || labeled[0] != `{"labels":["needs-triage"]}` {
		t.Errorf("labeled = %v, want [{\"labels\":[\"needs-triage\"]}]", labeled)
	}
}
