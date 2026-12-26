package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/chainguard-dev/clog"
)

func TestListPullRequestsQuery(t *testing.T) {
	tests := map[string]struct {
		query PullRequestQuery
		want  map[string]string
	}{
		"newest first": {PullRequestQuery{State: "open"}, map[string]string{"state": "open", "direction": "desc", "head": ""}},
		"oldest first": {PullRequestQuery{State: "open", OldestFirst: true}, map[string]string{"state": "open", "direction": "asc", "head": ""}},
		"branch":       {PullRequestQuery{State: "closed", Branch: "agent/issue-1"}, map[string]string{"state": "closed", "head": "o:agent/issue-1"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
				for k, want := range tc.want {
					if got := r.URL.Query().Get(k); got != want {
						t.Errorf("%s = %q, want %q", k, got, want)
					}
				}
				_, _ = w.Write([]byte(`[{"number":1,"head":{"ref":"b","sha":"s","repo":null}},{"number":2,"merged_at":"2026-12-01T10:00:00Z"}]`))
			})
			got, err := c.ListPullRequests(context.Background(), "tok", "o/r", tc.query)
			want := []PullRequest{
				{Number: 1, Labels: []string{}, Head: BranchRef{Ref: "b", SHA: "s"}},
				{Number: 2, Labels: []string{}, Merged: true},
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("ListPullRequests() = %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

// reviewThreadsHandler serves total threads, each with its number as the line.
func reviewThreadsHandler(t *testing.T, total int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables struct {
				Cursor string `json:"cursor"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		first, _ := strconv.Atoi(req.Variables.Cursor)
		last := min(first+100, total)
		var nodes []string
		for n := first + 1; n <= last; n++ {
			nodes = append(nodes, fmt.Sprintf(`{"line":%d,"comments":{"nodes":[{"author":null,"body":"b"}]}}`, n))
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":%v,"endCursor":"%d"},"nodes":[%s]}}}}}`,
			last < total, last, strings.Join(nodes, ","))
	}
}

func TestListReviewThreadsPages(t *testing.T) {
	tests := map[string]struct {
		total, want int
		wantWarn    bool
	}{
		"none":       {total: 0, want: 0},
		"two pages":  {total: 101, want: 101},
		"at limit":   {total: 1000, want: 1000},
		"over limit": {total: 1001, want: 1000, wantWarn: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			ctx := clog.WithLogger(context.Background(), clog.New(slog.NewTextHandler(&log, nil)))
			c := newTestClient("https://api.example", reviewThreadsHandler(t, tc.total))
			got, err := c.ListReviewThreads(ctx, "secret-tok", "o/r", 7)
			if err != nil || len(got) != tc.want {
				t.Fatalf("listed %d, %v, want %d", len(got), err, tc.want)
			}
			if len(got) > 0 && got[len(got)-1].Line != tc.want {
				t.Errorf("last thread = %d, want %d", got[len(got)-1].Line, tc.want)
			}
			if warned := strings.Contains(log.String(), "page limit"); warned != tc.wantWarn {
				t.Errorf("warned = %v, want %v, log %q", warned, tc.wantWarn, log.String())
			}
			if strings.Contains(log.String(), "secret-tok") {
				t.Errorf("log has the token: %q", log.String())
			}
		})
	}
}

func TestGetBranchCommit(t *testing.T) {
	c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
		if want := "/repos/o/r/git/ref/heads/release/1%23a"; r.URL.RequestURI() != want {
			t.Errorf("request = %s, want %s", r.URL.RequestURI(), want)
		}
		_, _ = w.Write([]byte(`{"ref":"refs/heads/release/1#a","object":{"type":"commit","sha":"c1"}}`))
	})
	got, err := c.GetBranchCommit(context.Background(), "tok", "o/r", "release/1#a")
	if err != nil || got != "c1" {
		t.Fatalf("GetBranchCommit() = %q, %v, want c1", got, err)
	}
}

func TestGetTreeEscapesBranch(t *testing.T) {
	c := newTestClient("https://api.example", func(w http.ResponseWriter, r *http.Request) {
		if want := "/repos/o/r/git/trees/release/1%23a?recursive=1"; r.URL.RequestURI() != want {
			t.Errorf("request = %s, want %s", r.URL.RequestURI(), want)
		}
		_, _ = w.Write([]byte(`{"sha":"root","truncated":true,"tree":[{"path":"cmd","type":"tree","sha":"s"}]}`))
	})
	got, err := c.GetTree(context.Background(), "tok", "o/r", "release/1#a")
	want := Tree{SHA: "root", Truncated: true, Entries: []TreeEntry{{Path: "cmd", Type: "tree", SHA: "s"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("GetTree() = %+v, %v, want %+v", got, err, want)
	}
}
