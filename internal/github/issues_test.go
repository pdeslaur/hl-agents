package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chainguard-dev/clog"
)

func TestQuestionCalls(t *testing.T) {
	var gotBody map[string]string
	var gotAuth []string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /repos/o/r/issues/7/comments", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":10,"html_url":"u10","body":"b","created_at":"2026-12-01T10:00:00Z","user":{"login":"bot"},"author_association":"NONE"}`))
	})
	mux.HandleFunc("GET /repos/o/r/issues/7/comments", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("since") != "2026-12-01T10:00:00Z" {
			t.Errorf("since = %q", r.URL.Query().Get("since"))
		}
		_, _ = w.Write([]byte(`[{"id":11,"body":"/answer 1","author_association":"OWNER","user":{"login":"me"}}]`))
	})
	mux.HandleFunc("GET /repos/o/r/issues/comments/10", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Not Found", http.StatusNotFound)
	})
	mux.HandleFunc("GET /repos/o/r/issues/7", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"state":"open","body":"x"}`))
	})
	mux.HandleFunc("PATCH /repos/o/r/issues/7", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{}`))
	})
	c := newTestClient("https://api.example", mux.ServeHTTP)
	ctx := context.Background()

	created, err := c.CreateComment(ctx, "tok", "o/r", 7, "hello")
	if err != nil || created.ID != 10 || gotBody["body"] != "hello" || gotAuth[0] != "Bearer tok" {
		t.Fatalf("CreateComment() = %+v, %v, body %v", created, err, gotBody)
	}
	cs, err := c.ListComments(ctx, "tok", "o/r", 7, created.CreatedAt)
	if err != nil || len(cs) != 1 || cs[0].AuthorAssociation != "OWNER" || cs[0].Author != "me" {
		t.Fatalf("ListComments() = %+v, %v", cs, err)
	}
	if _, err := c.GetComment(ctx, "tok", "o/r", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetComment() err = %v, want ErrNotFound", err)
	}
	iss, err := c.GetIssue(ctx, "tok", "o/r", 7)
	if err != nil || iss.State != "open" || iss.Body != "x" {
		t.Fatalf("GetIssue() = %+v, %v", iss, err)
	}
	if err := c.UpdateIssueBody(ctx, "tok", "o/r", 7, "new"); err != nil || gotBody["body"] != "new" {
		t.Fatalf("UpdateIssueBody() = %v, body %v", err, gotBody)
	}
}

// operations are the REST calls that act on a repository.
var operations = map[string]func(context.Context, *Client, string) error{
	"GetIssue": func(ctx context.Context, c *Client, token string) error {
		_, err := c.GetIssue(ctx, token, "o/r", 7)
		return err
	},
	"ListOpenIssues": func(ctx context.Context, c *Client, token string) error {
		_, err := c.ListOpenIssues(ctx, token, "o/r", "audit")
		return err
	},
	"CreateIssue": func(ctx context.Context, c *Client, token string) error {
		_, err := c.CreateIssue(ctx, token, "o/r", "t", "b", nil)
		return err
	},
	"UpdateIssue": func(ctx context.Context, c *Client, token string) error {
		return c.UpdateIssue(ctx, token, "o/r", 7, "t", "b", []string{"l"})
	},
	"UpdateIssueBody": func(ctx context.Context, c *Client, token string) error {
		return c.UpdateIssueBody(ctx, token, "o/r", 7, "b")
	},
	"CloseIssue": func(ctx context.Context, c *Client, token string) error {
		return c.CloseIssue(ctx, token, "o/r", 7)
	},
	"CreateComment": func(ctx context.Context, c *Client, token string) error {
		_, err := c.CreateComment(ctx, token, "o/r", 7, "b")
		return err
	},
	"GetComment": func(ctx context.Context, c *Client, token string) error {
		_, err := c.GetComment(ctx, token, "o/r", 10)
		return err
	},
	"ListComments": func(ctx context.Context, c *Client, token string) error {
		_, err := c.ListComments(ctx, token, "o/r", 7, time.Time{})
		return err
	},
	"ListOldestOpenIssues": func(ctx context.Context, c *Client, token string) error {
		_, err := c.ListOldestOpenIssues(ctx, token, "o/r", "")
		return err
	},
	"ListAllOpenIssues": func(ctx context.Context, c *Client, token string) error {
		_, err := c.ListAllOpenIssues(ctx, token, "o/r")
		return err
	},
	"ListAllOpenPullRequests": func(ctx context.Context, c *Client, token string) error {
		_, err := c.ListAllOpenPullRequests(ctx, token, "o/r")
		return err
	},
	"ListPullRequests": func(ctx context.Context, c *Client, token string) error {
		_, err := c.ListPullRequests(ctx, token, "o/r", PullRequestQuery{State: "open"})
		return err
	},
	"GetPullRequest": func(ctx context.Context, c *Client, token string) error {
		_, err := c.GetPullRequest(ctx, token, "o/r", 7)
		return err
	},
	"ListPullRequestCommits": func(ctx context.Context, c *Client, token string) error {
		_, err := c.ListPullRequestCommits(ctx, token, "o/r", 7)
		return err
	},
	"ListCheckRuns": func(ctx context.Context, c *Client, token string) error {
		_, err := c.ListCheckRuns(ctx, token, "o/r", "abc")
		return err
	},
	"CreateCheckRun": func(ctx context.Context, c *Client, token string) error {
		_, err := c.CreateCheckRun(ctx, token, "o/r", "abc", CheckRunRequest{Name: "review"})
		return err
	},
	"UpdateCheckRun": func(ctx context.Context, c *Client, token string) error {
		_, err := c.UpdateCheckRun(ctx, token, "o/r", 7, CheckRunRequest{Name: "review"})
		return err
	},
	"ListPullRequestFiles": func(ctx context.Context, c *Client, token string) error {
		_, err := c.ListPullRequestFiles(ctx, token, "o/r", 7)
		return err
	},
	"ListCheckSuites": func(ctx context.Context, c *Client, token string) error {
		_, err := c.ListCheckSuites(ctx, token, "o/r", "abc")
		return err
	},
	"GetDefaultBranch": func(ctx context.Context, c *Client, token string) error {
		_, err := c.GetDefaultBranch(ctx, token, "o/r")
		return err
	},
	"GetBranchCommit": func(ctx context.Context, c *Client, token string) error {
		_, err := c.GetBranchCommit(ctx, token, "o/r", "main")
		return err
	},
	"GetTree": func(ctx context.Context, c *Client, token string) error {
		_, err := c.GetTree(ctx, token, "o/r", "main")
		return err
	},
}

func TestOperationErrors(t *testing.T) {
	rateLimited := http.Header{
		"X-Ratelimit-Remaining": {"0"},
		"X-Ratelimit-Reset":     {strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)},
	}
	tests := map[string]struct {
		code     int
		header   http.Header
		body     string
		notFound bool
	}{
		"not found":            {code: http.StatusNotFound, body: `{"message":"Not Found"}`, notFound: true},
		"gone":                 {code: http.StatusGone, body: `{"message":"This issue was deleted"}`, notFound: true},
		"rate limit":           {code: http.StatusForbidden, header: rateLimited, body: `{"message":"slow down"}`},
		"secondary rate limit": {code: http.StatusForbidden, body: `{"message":"slow down","documentation_url":"https://docs.github.com/x#secondary-rate-limits"}`},
		"two factor":           {code: http.StatusUnauthorized, header: http.Header{"X-Github-Otp": {"required; app"}}, body: `{"message":"otp"}`},
		"not JSON":             {code: http.StatusBadGateway, body: "bad gateway"},
	}
	for name, tc := range tests {
		for op, call := range operations {
			t.Run(name+"/"+op, func(t *testing.T) {
				c := newTestClient("https://api.example", func(w http.ResponseWriter, _ *http.Request) {
					for k, v := range tc.header {
						w.Header()[k] = v
					}
					w.WriteHeader(tc.code)
					_, _ = w.Write([]byte(tc.body))
				})
				err := call(context.Background(), c, "secret-tok")
				var statusErr *StatusError
				if !errors.As(err, &statusErr) || statusErr.StatusCode != tc.code || statusErr.Body != tc.body {
					t.Fatalf("err = %v, want a StatusError with status %d and body %q", err, tc.code, tc.body)
				}
				if got := errors.Is(err, ErrNotFound); got != tc.notFound {
					t.Errorf("errors.Is(%v, ErrNotFound) = %v, want %v", err, got, tc.notFound)
				}
				if strings.Contains(err.Error(), "secret-tok") {
					t.Errorf("error has the token: %v", err)
				}
			})
		}
	}
}

func TestOperationNetworkError(t *testing.T) {
	for op, call := range operations {
		t.Run(op, func(t *testing.T) {
			c := &Client{HTTPClient: &http.Client{Transport: failingTransport{}}}
			err := call(context.Background(), c, "secret-tok")
			if !errors.Is(err, errNetwork) {
				t.Fatalf("err = %v, want %v", err, errNetwork)
			}
			if strings.Contains(err.Error(), "secret-tok") {
				t.Errorf("error has the token: %v", err)
			}
		})
	}
}

var errNetwork = errors.New("connection refused")

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, errNetwork }

func TestOperationRequests(t *testing.T) {
	for op, call := range operations {
		for _, token := range []string{"", "tok"} {
			t.Run(op+"/token="+token, func(t *testing.T) {
				var got http.Header
				var gotPath string
				c := newTestClient("https://api.example/v3/", func(w http.ResponseWriter, r *http.Request) {
					got, gotPath = r.Header, r.URL.Path
					w.WriteHeader(http.StatusBadGateway)
				})
				_ = call(context.Background(), c, token)
				if !strings.HasPrefix(gotPath+"/", "/v3/repos/o/r/") {
					t.Errorf("path = %q, want it under APIURL", gotPath)
				}
				if got.Get("User-Agent") != "hl-agents" {
					t.Errorf("User-Agent = %q", got.Get("User-Agent"))
				}
				want := ""
				if token != "" {
					want = "Bearer " + token
				}
				if got.Get("Authorization") != want {
					t.Errorf("Authorization = %q, want %q", got.Get("Authorization"), want)
				}
			})
		}
	}
}

func TestDefaultTimeout(t *testing.T) {
	gh, err := (&Client{}).rest("tok")
	if err != nil {
		t.Fatal(err)
	}
	if got := gh.Client().Timeout; got != 15*time.Second {
		t.Errorf("Timeout = %v, want 15s", got)
	}
}

// An empty response isn't an issue that is closed, or a comment with no text.
func TestEmptyResponse(t *testing.T) {
	for _, op := range []string{"GetIssue", "GetComment", "CreateIssue", "CreateComment", "GetPullRequest", "ListCheckRuns", "ListCheckSuites", "CreateCheckRun", "UpdateCheckRun", "GetDefaultBranch", "GetBranchCommit", "GetTree"} {
		t.Run(op, func(t *testing.T) {
			c := newTestClient("https://api.example", func(http.ResponseWriter, *http.Request) {})
			if err := operations[op](context.Background(), c, "tok"); err == nil {
				t.Fatal("err = nil, want error")
			}
		})
	}
}

func TestInvalidRepo(t *testing.T) {
	c := newTestClient("https://api.example", func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
	})
	for _, repo := range []string{"", "o", "o/", "/r", "o/r/issues"} {
		if _, err := c.GetIssue(context.Background(), "tok", repo, 7); err == nil {
			t.Errorf("GetIssue(%q) err = nil, want error", repo)
		}
	}
}

func TestIssueWrites(t *testing.T) {
	var method string
	var body map[string]any
	c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
		method, body = r.Method+" "+r.URL.Path, nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"number":7,"state":"open","title":"t","body":"b","html_url":"u7","labels":[{"name":"l"}]}`))
	})
	ctx := context.Background()
	check := func(wantMethod string, wantBody map[string]any) {
		t.Helper()
		if method != wantMethod || !reflect.DeepEqual(body, wantBody) {
			t.Errorf("request = %s %v, want %s %v", method, body, wantMethod, wantBody)
		}
	}

	iss, err := c.CreateIssue(ctx, "tok", "o/r", "t", "b", []string{"l"})
	want := Issue{Number: 7, State: "open", Title: "t", Body: "b", HTMLURL: "u7", Labels: []string{"l"}}
	if err != nil || !reflect.DeepEqual(iss, want) {
		t.Fatalf("CreateIssue() = %+v, %v, want %+v", iss, err, want)
	}
	check("POST /repos/o/r/issues", map[string]any{"title": "t", "body": "b", "labels": []any{"l"}})

	if err := c.UpdateIssue(ctx, "tok", "o/r", 7, "t2", "", []string{"l2"}); err != nil {
		t.Fatalf("UpdateIssue() err = %v", err)
	}
	check("PATCH /repos/o/r/issues/7", map[string]any{"title": "t2", "body": "", "labels": []any{"l2"}})

	if err := c.CloseIssue(ctx, "tok", "o/r", 7); err != nil {
		t.Fatalf("CloseIssue() err = %v", err)
	}
	check("PATCH /repos/o/r/issues/7", map[string]any{"state": "closed", "state_reason": "completed"})
}

// pagedHandler serves total items in pages, with a Link header to the next.
func pagedHandler(t *testing.T, total int, item func(n int) string) (h http.HandlerFunc, requests *int) {
	requests = new(int)
	return func(w http.ResponseWriter, r *http.Request) {
		*requests++
		q := r.URL.Query()
		if q.Get("per_page") != "100" {
			t.Errorf("per_page = %q, want 100", q.Get("per_page"))
		}
		page := 1
		if p := q.Get("page"); p != "" {
			page, _ = strconv.Atoi(p)
		}
		first, last := (page-1)*100+1, min(page*100, total)
		if last < total {
			next := *r.URL
			q.Set("page", strconv.Itoa(page+1))
			next.RawQuery = q.Encode()
			w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, next.String()))
		}
		var items []string
		for n := first; n <= last; n++ {
			items = append(items, item(n))
		}
		_, _ = w.Write([]byte("[" + strings.Join(items, ",") + "]"))
	}, requests
}

func TestListPages(t *testing.T) {
	issue := func(n int) string {
		if n%100 == 0 {
			return fmt.Sprintf(`{"number":%d,"pull_request":{"url":"u"}}`, n)
		}
		return fmt.Sprintf(`{"number":%d}`, n)
	}
	comment := func(n int) string { return fmt.Sprintf(`{"id":%d}`, n) }
	listIssues := func(ctx context.Context, c *Client) (int, error) {
		out, err := c.ListOpenIssues(ctx, "secret-tok", "o/r", "audit")
		return len(out), err
	}
	listComments := func(ctx context.Context, c *Client) (int, error) {
		out, err := c.ListComments(ctx, "secret-tok", "o/r", 7, time.Time{})
		return len(out), err
	}
	listAllIssues := func(ctx context.Context, c *Client) (int, error) {
		out, err := c.ListAllOpenIssues(ctx, "secret-tok", "o/r")
		return len(out), err
	}
	listAllPRs := func(ctx context.Context, c *Client) (int, error) {
		out, err := c.ListAllOpenPullRequests(ctx, "secret-tok", "o/r")
		return len(out), err
	}
	file := func(n int) string { return fmt.Sprintf(`{"filename":"f%d"}`, n) }
	listFiles := func(ctx context.Context, c *Client) (int, error) {
		out, err := c.ListPullRequestFiles(ctx, "secret-tok", "o/r", 7)
		return len(out), err
	}
	tests := map[string]struct {
		total    int
		item     func(int) string
		list     func(context.Context, *Client) (int, error)
		want     int
		wantWarn bool
	}{
		// One item per page of issues is a pull request, which is left out.
		"issues":                {total: 250, item: issue, list: listIssues, want: 248},
		"issues at limit":       {total: 2000, item: issue, list: listIssues, want: 1980},
		"issues over limit":     {total: 2500, item: issue, list: listIssues, want: 1980, wantWarn: true},
		"all issues":            {total: 2500, item: issue, list: listAllIssues, want: 2475},
		"all pull requests":     {total: 2500, item: issue, list: listAllPRs, want: 2500},
		"comments":              {total: 250, item: comment, list: listComments, want: 250},
		"comments at limit":     {total: 1000, item: comment, list: listComments, want: 1000},
		"comments over limit":   {total: 1500, item: comment, list: listComments, want: 1000, wantWarn: true},
		"files at limit":        {total: 3000, item: file, list: listFiles, want: 3000},
		"files over limit":      {total: 3001, item: file, list: listFiles, want: 3000, wantWarn: true},
		"no comments":           {total: 0, item: comment, list: listComments, want: 0},
		"exactly one full page": {total: 100, item: comment, list: listComments, want: 100},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			ctx := clog.WithLogger(context.Background(), clog.New(slog.NewTextHandler(&log, nil)))
			h, requests := pagedHandler(t, tc.total, tc.item)
			got, err := tc.list(ctx, newTestClient("https://api.example", h))
			if err != nil || got != tc.want {
				t.Fatalf("listed %d, %v, want %d", got, err, tc.want)
			}
			if warned := strings.Contains(log.String(), "page limit"); warned != tc.wantWarn {
				t.Errorf("warned = %v, want %v, log %q", warned, tc.wantWarn, log.String())
			}
			if strings.Contains(log.String(), "secret-tok") {
				t.Errorf("log has the token: %q", log.String())
			}
			if *requests > 31 {
				t.Errorf("%d requests, want at most one past the limit", *requests)
			}
		})
	}
}

func TestListIssuesSendsCursor(t *testing.T) {
	c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		if page != "" && r.URL.Query().Get("after") != "cursor-"+page {
			http.Error(w, "Pagination with the page parameter is not supported", http.StatusUnprocessableEntity)
			return
		}
		switch page {
		case "":
			w.Header().Set("Link", `<https://api.example/issues?page=2&after=cursor-2>; rel="next"`)
		case "2":
			w.Header().Set("Link", `<https://api.example/issues?page=3&after=cursor-3>; rel="next"`)
		}
		_, _ = w.Write([]byte(`[{"number":1}]`))
	})
	got, err := c.ListAllOpenIssues(context.Background(), "tok", "o/r")
	if err != nil || len(got) != 3 {
		t.Errorf("ListAllOpenIssues() = %d issues, %v, want one from each of 3 pages", len(got), err)
	}
}
