package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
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

// nextPageLink is the Link header that GitHub sends when r's list has another page.
func nextPageLink(r *http.Request) string {
	next := *r.URL
	q := next.Query()
	q.Set("page", strconv.Itoa(pageOf(r)+1))
	next.RawQuery = q.Encode()
	return fmt.Sprintf(`<%s>; rel="next"`, next.String())
}

func withNextPage(r *http.Request, resp *http.Response) *http.Response {
	resp.Header.Set("Link", nextPageLink(r))
	return resp
}

func pageOf(r *http.Request) int {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil {
		return 1
	}
	return page
}

func TestGitHubPollerNextIssue(t *testing.T) {
	var gotAuth string
	p := &GitHubPoller{
		Client: &github.Client{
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
		},
	}

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok", nil)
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
		Client: &github.Client{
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
		},
	}

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl", IssueFilter{Label: "agent"}, "", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss != nil {
		t.Fatalf("NextIssue() = %+v, want nil", iss)
	}
}

func TestGitHubPollerAPIError(t *testing.T) {
	p := &GitHubPoller{
		Client: &github.Client{
			APIURL: "https://api.github.example",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return jsonResp(http.StatusForbidden, `rate limit exceeded`), nil
				}),
			},
		},
	}
	_, err := p.NextIssue(context.Background(), "pdeslaur/hl", IssueFilter{Label: "agent"}, "", nil)
	if err == nil || !strings.Contains(err.Error(), "rate limit exceeded") {
		t.Fatalf("expected API error, got %v", err)
	}
}

func TestGitHubPollerNotFoundErrorFormat(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			p := &GitHubPoller{
				Client: &github.Client{
					APIURL: "https://api.github.example",
					HTTPClient: &http.Client{
						Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
							return jsonResp(status, `{"message":"Not Found"}`), nil
						}),
					},
				},
			}
			_, err := p.NextIssue(context.Background(), "pdeslaur/missing", IssueFilter{Label: "agent"}, "", nil)
			want := "not found on github: " + http.StatusText(status)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("NextIssue() error = %v, want substring %q", err, want)
			}
		})
	}
}

func TestGitHubPollerExcludeLabelsAndAnyRules(t *testing.T) {
	mkPoller := func(issuesJSON string) *GitHubPoller {
		return &GitHubPoller{
			Client: &github.Client{
				APIURL: "https://api.github.example",
				HTTPClient: &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						switch {
						case r.Method == http.MethodGet && r.URL.Path == "/repos/pdeslaur/hl-agents/issues":
							if r.URL.Query().Has("labels") {
								t.Errorf("unexpected labels query param: %q", r.URL.Query().Get("labels"))
							}
							return jsonResp(http.StatusOK, issuesJSON), nil
						case r.Method == http.MethodGet && r.URL.Path == "/repos/pdeslaur/hl-agents/pulls":
							return jsonResp(http.StatusOK, `[]`), nil
						default:
							t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
							return jsonResp(http.StatusNotFound, ``), nil
						}
					}),
				},
			},
		}
	}

	filter := IssueFilter{
		ExcludeLabels: []string{"agent", "needs-human"},
		Any: []IssueRule{
			{Authors: []string{"pdeslaur", "octo-sts[bot]"}},
			{Label: "needs-triage"},
		},
	}

	p := mkPoller(`[
		{"number": 1, "title": "Stranger unlabeled", "user": {"login": "stranger"}, "labels": []},
		{"number": 2, "title": "Already agent", "user": {"login": "pdeslaur"}, "labels": [{"name": "Agent"}]},
		{"number": 3, "title": "Excluded even with needs-triage", "user": {"login": "stranger"}, "labels": [{"name": "needs-triage"}, {"name": "needs-human"}]},
		{"number": 4, "title": "From octo-sts", "user": {"login": "octo-sts[bot]"}, "labels": []}
	]`)
	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", filter, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 4 || iss.Author != "octo-sts[bot]" {
		t.Fatalf("NextIssue() = %+v, want #4 by octo-sts[bot]", iss)
	}

	p2 := mkPoller(`[
		{"number": 5, "title": "Stranger unlabeled", "user": {"login": "stranger"}, "labels": []},
		{"number": 6, "title": "Stranger vetted", "user": {"login": "stranger"}, "labels": [{"name": "Needs-Triage"}]}
	]`)
	iss, err = p2.NextIssue(context.Background(), "pdeslaur/hl-agents", filter, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 6 || iss.Author != "stranger" {
		t.Fatalf("NextIssue() = %+v, want #6 by stranger", iss)
	}
}

func TestGitHubPollerSkipsBlockedAndParentIssues(t *testing.T) {
	mkPoller := func(issuesJSON string) *GitHubPoller {
		return &GitHubPoller{
			Client: &github.Client{
				APIURL: "https://api.github.example",
				HTTPClient: &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						switch r.URL.Path {
						case "/repos/pdeslaur/hl-agents/issues":
							return jsonResp(http.StatusOK, issuesJSON), nil
						case "/repos/pdeslaur/hl-agents/pulls":
							return jsonResp(http.StatusOK, `[]`), nil
						default:
							return jsonResp(http.StatusNotFound, ``), nil
						}
					}),
				},
			},
		}
	}

	p := mkPoller(`[
		{"number": 20, "title": "Parent with open sub-issues", "sub_issues_summary": {"total": 3, "completed": 1}},
		{"number": 21, "title": "Blocked by open issue", "issue_dependencies_summary": {"blocked_by": 1, "total_blocked_by": 2}},
		{"number": 22, "title": "Previously blocked, now clear", "issue_dependencies_summary": {"blocked_by": 0, "total_blocked_by": 2}}
	]`)
	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 22 {
		t.Fatalf("NextIssue() = %+v, want #22", iss)
	}

	p2 := mkPoller(`[
		{"number": 23, "title": "Parent with all sub-issues done", "sub_issues_summary": {"total": 2, "completed": 2}}
	]`)
	iss, err = p2.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 23 {
		t.Fatalf("NextIssue() = %+v, want #23", iss)
	}

	iss, err = p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "needs-polish", IncludeBlocked: true}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue(IncludeBlocked) error = %v", err)
	}
	if iss == nil || iss.Number != 20 {
		t.Fatalf("NextIssue(IncludeBlocked) = %+v, want #20", iss)
	}
}

func TestGitHubIssuesSourcePartialFailure(t *testing.T) {
	src := &GitHubIssuesSource{
		Filter: IssueFilter{Label: "agent"},
		Poller: &GitHubPoller{
			Client: &github.Client{
				APIURL: "https://api.github.example",
				HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch r.URL.Path {
					case "/repos/o/good/issues":
						return jsonResp(http.StatusOK, `[{"number": 5, "title": "t"}]`), nil
					case "/repos/o/good/pulls":
						return jsonResp(http.StatusOK, `[]`), nil
					}
					return jsonResp(http.StatusInternalServerError, `boom`), nil
				})},
			},
		},
	}
	tokenFor := func(_ context.Context, repo string) (string, error) {
		if repo == "o/notoken" {
			return "", io.ErrUnexpectedEOF
		}
		return "tok", nil
	}
	item, err := src.Next(context.Background(), []string{"o/notoken", "o/bad", "o/good"}, tokenFor, nil)
	if err != nil {
		t.Fatalf("Next() error = %v, want nil", err)
	}
	if item == nil || item.Repo != "o/good" || item.Issue.Number != 5 {
		t.Fatalf("Next() = %+v, want issue 5 in o/good", item)
	}

}

func TestGitHubIssuesSourceAllFail(t *testing.T) {
	src := &GitHubIssuesSource{
		Poller: &GitHubPoller{
			Client: &github.Client{
				APIURL: "https://api.github.example",
				HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return jsonResp(http.StatusForbidden, `rate limit exceeded`), nil
				})},
			},
		},
	}
	tokenFor := func(_ context.Context, repo string) (string, error) {
		if repo == "o/notoken" {
			return "", io.ErrUnexpectedEOF
		}
		return "tok", nil
	}
	item, err := src.Next(context.Background(), []string{"o/notoken", "o/a"}, tokenFor, nil)
	if err == nil || item != nil {
		t.Fatalf("Next() = %+v, %v; want error", item, err)
	}
	for _, want := range []string{"mint token o/notoken", "rate limit exceeded"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

func TestGitHubPollerSkipsIssueWithMergedPR(t *testing.T) {
	var closedQueries []string
	p := &GitHubPoller{
		Client: &github.Client{
			APIURL: "https://api.github.example",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch r.URL.Path {
					case "/repos/pdeslaur/hl-agents/issues":
						return jsonResp(http.StatusOK, `[
							{"number": 30, "title": "Open PR"},
							{"number": 31, "title": "Merged PR, issue still listed open"},
							{"number": 32, "title": "PR closed without merging"}
						]`), nil
					case "/repos/pdeslaur/hl-agents/pulls":
						q := r.URL.Query()
						if q.Get("state") == "open" {
							return jsonResp(http.StatusOK, `[{"head": {"ref": "agent/issue-30"}}]`), nil
						}
						if q.Get("state") != "closed" {
							t.Errorf("state = %q, want open or closed", q.Get("state"))
						}
						closedQueries = append(closedQueries, q.Get("head"))
						switch q.Get("head") {
						case "pdeslaur:agent/issue-31":
							return jsonResp(http.StatusOK, `[
								{"number": 40, "merged_at": null},
								{"number": 41, "merged_at": "2026-12-01T19:50:16Z"}
							]`), nil
						case "pdeslaur:agent/issue-32":
							return jsonResp(http.StatusOK, `[{"number": 42, "merged_at": null}]`), nil
						}
						return jsonResp(http.StatusOK, `[]`), nil
					default:
						return jsonResp(http.StatusNotFound, ``), nil
					}
				}),
			},
		},
	}

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 32 {
		t.Fatalf("NextIssue() = %+v, want #32", iss)
	}
	want := []string{"pdeslaur:agent/issue-31", "pdeslaur:agent/issue-32"}
	if strings.Join(closedQueries, ",") != strings.Join(want, ",") {
		t.Errorf("closed PR queries = %v, want %v", closedQueries, want)
	}
}

func TestGitHubPollerMergedPRCheckError(t *testing.T) {
	p := &GitHubPoller{
		Client: &github.Client{
			APIURL: "https://api.github.example",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch {
					case r.URL.Path == "/repos/o/r/issues":
						return jsonResp(http.StatusOK, `[{"number": 1, "title": "t"}]`), nil
					case r.URL.Query().Get("state") == "open":
						return jsonResp(http.StatusOK, `[]`), nil
					default:
						return jsonResp(http.StatusInternalServerError, `boom`), nil
					}
				}),
			},
		},
	}
	iss, err := p.NextIssue(context.Background(), "o/r", IssueFilter{}, "", nil)
	if err == nil || iss != nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("NextIssue() = %+v, %v; want error", iss, err)
	}
}

func TestGitHubPollerPaginationMatchOnSecondPage(t *testing.T) {
	var issuePages []string
	p := &GitHubPoller{
		Client: &github.Client{
			APIURL: "https://api.github.example",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch r.URL.Path {
					case "/repos/pdeslaur/hl-agents/issues":
						q := r.URL.Query()
						if q.Get("sort") != "created" || q.Get("direction") != "asc" {
							t.Errorf("sort=%q direction=%q, want created/asc", q.Get("sort"), q.Get("direction"))
						}
						if q.Get("per_page") != "100" {
							t.Errorf("per_page=%q, want 100", q.Get("per_page"))
						}
						page := strconv.Itoa(pageOf(r))
						issuePages = append(issuePages, page)
						switch page {
						case "1":
							// Full page of 100 items, all filtered out (excluded label, blocked, PR).
							items := make([]map[string]any, 100)
							for i := range 100 {
								switch i % 3 {
								case 0:
									items[i] = map[string]any{
										"number": i + 1,
										"title":  fmt.Sprintf("Excluded %d", i+1),
										"labels": []map[string]string{{"name": "blocked"}},
									}
								case 1:
									items[i] = map[string]any{
										"number":       i + 1,
										"title":        fmt.Sprintf("PR %d", i+1),
										"pull_request": map[string]string{"url": "..."},
									}
								default:
									items[i] = map[string]any{
										"number":                     i + 1,
										"title":                      fmt.Sprintf("Blocked %d", i+1),
										"issue_dependencies_summary": map[string]int{"blocked_by": 1},
									}
								}
							}
							b, _ := json.Marshal(items)
							return withNextPage(r, jsonResp(http.StatusOK, string(b))), nil
						case "2":
							return jsonResp(http.StatusOK, `[
								{"number": 101, "title": "First ready on page 2"},
								{"number": 102, "title": "Second ready on page 2"}
							]`), nil
						default:
							t.Errorf("unexpected issue page %q", page)
							return jsonResp(http.StatusOK, `[]`), nil
						}
					case "/repos/pdeslaur/hl-agents/pulls":
						return jsonResp(http.StatusOK, `[]`), nil
					default:
						return jsonResp(http.StatusNotFound, ``), nil
					}
				}),
			},
		},
	}

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{
		ExcludeLabels: []string{"blocked"},
	}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 101 {
		t.Fatalf("NextIssue() = %+v, want #101 (oldest match on page 2)", iss)
	}
	if strings.Join(issuePages, ",") != "1,2" {
		t.Errorf("issue pages fetched = %v, want [1 2]", issuePages)
	}
}

func TestGitHubPollerIssuePageLimit(t *testing.T) {
	fullPage := make([]map[string]any, 100)
	for i := range 100 {
		fullPage[i] = map[string]any{
			"number": i + 1,
			"title":  "Excluded",
			"labels": []map[string]string{{"name": "skip"}},
		}
	}
	fullPageBytes, _ := json.Marshal(fullPage)
	fullPageJSON := string(fullPageBytes)

	pagesFetched := 0
	p := &GitHubPoller{
		Client: &github.Client{
			APIURL: "https://api.github.example",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/repos/pdeslaur/hl-agents/issues" {
						pagesFetched++
						return withNextPage(r, jsonResp(http.StatusOK, fullPageJSON)), nil
					}
					return jsonResp(http.StatusNotFound, ``), nil
				}),
			},
		},
	}

	var logBuf bytes.Buffer
	ctx := clog.WithLogger(context.Background(), clog.New(slog.NewTextHandler(&logBuf, nil)))

	iss, err := p.NextIssue(ctx, "pdeslaur/hl-agents", IssueFilter{ExcludeLabels: []string{"skip"}}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss != nil {
		t.Fatalf("NextIssue() = %+v, want nil", iss)
	}
	if pagesFetched != 20 {
		t.Errorf("pagesFetched = %d, want 20", pagesFetched)
	}
	if !strings.Contains(logBuf.String(), "reached issue page limit") {
		t.Errorf("expected warning in logs, got %q", logBuf.String())
	}
}

func TestGitHubPollerOpenPRPagination(t *testing.T) {
	page1PRs := make([]map[string]any, 100)
	for i := range 100 {
		page1PRs[i] = map[string]any{
			"head": map[string]string{"ref": fmt.Sprintf("other/branch-%d", i)},
		}
	}
	page1PRsBytes, _ := json.Marshal(page1PRs)
	page1PRsJSON := string(page1PRsBytes)

	var prPages []string
	p := &GitHubPoller{
		Client: &github.Client{
			APIURL: "https://api.github.example",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch r.URL.Path {
					case "/repos/pdeslaur/hl-agents/issues":
						return jsonResp(http.StatusOK, `[
							{"number": 1, "title": "Has open PR on page 2"},
							{"number": 2, "title": "Ready issue"}
						]`), nil
					case "/repos/pdeslaur/hl-agents/pulls":
						q := r.URL.Query()
						if q.Get("state") == "closed" {
							return jsonResp(http.StatusOK, `[]`), nil
						}
						page := strconv.Itoa(pageOf(r))
						prPages = append(prPages, page)
						switch page {
						case "1":
							return withNextPage(r, jsonResp(http.StatusOK, page1PRsJSON)), nil
						case "2":
							return jsonResp(http.StatusOK, `[{"head": {"ref": "agent/issue-1"}}]`), nil
						default:
							t.Errorf("unexpected PR page %q", page)
							return jsonResp(http.StatusOK, `[]`), nil
						}
					default:
						return jsonResp(http.StatusNotFound, ``), nil
					}
				}),
			},
		},
	}

	iss, err := p.NextIssue(context.Background(), "pdeslaur/hl-agents", IssueFilter{Label: "agent"}, "ghs_tok", nil)
	if err != nil {
		t.Fatalf("NextIssue() error = %v", err)
	}
	if iss == nil || iss.Number != 2 {
		t.Fatalf("NextIssue() = %+v, want #2", iss)
	}
	if strings.Join(prPages, ",") != "1,2" {
		t.Errorf("PR pages fetched = %v, want [1 2]", prPages)
	}
}
