// Package githubtest is a fake GitHub for tests. It keeps issues, pull
// requests, comments, labels and a file tree in memory, and answers the requests
// of the real client without a network connection.
package githubtest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Transport returns a transport that answers requests with h in the calling
// goroutine, without a network connection.
func Transport(h http.Handler) http.RoundTripper { return handlerTransport{h} }

type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

// defaultBranch is the name of the repository's default branch.
const defaultBranch = "main"

// Issue is an issue on the fake GitHub.
type Issue struct {
	Number      int
	Title       string
	Body        string
	State       string
	StateReason string
	Author      string
	Labels      []string
	// SubIssues counts all sub-issues, and CompletedSubIssues the closed ones.
	SubIssues          int
	CompletedSubIssues int
	// Blockers counts all issues that block this one, and OpenBlockers the open ones.
	Blockers     int
	OpenBlockers int
	// IsPullRequest marks a pull request, which GitHub also lists as an issue.
	IsPullRequest bool
	// Branch is the branch that a pull request comes from, in the repository itself.
	Branch string
	// MergedAt is zero for a pull request that isn't merged.
	MergedAt time.Time
}

// TreeEntry is a file or directory in the repository.
type TreeEntry struct {
	Path string
	// Type is tree for a directory, and blob for a file.
	Type string
	SHA  string
}

// Comment is a comment on an issue.
type Comment struct {
	ID        int64
	Body      string
	CreatedAt time.Time
}

// Request is a request that the fake received.
type Request struct {
	Method string
	Path   string
	Query  url.Values
}

// GitHub is a fake GitHub with one repository. It fails the test on a request
// it doesn't know.
type GitHub struct {
	t     testing.TB
	repo  string
	token string
	mux   *http.ServeMux

	mu            sync.Mutex
	issues        map[int]*Issue
	comments      map[int][]Comment
	labels        map[string]bool        // by lowercase name
	commit        string                 // that the default branch points to
	trees         map[string][]TreeEntry // by commit
	requests      []Request
	lastIssue     int
	lastCommentID int64
}

// New returns a fake GitHub with an empty repo, in "owner/name" form. When
// token isn't empty, requests without it get a 401.
func New(t testing.TB, repo, token string) *GitHub {
	g := &GitHub{
		t:        t,
		repo:     repo,
		token:    token,
		mux:      http.NewServeMux(),
		issues:   map[int]*Issue{},
		comments: map[int][]Comment{},
		labels:   map[string]bool{},
		trees:    map[string][]TreeEntry{},
	}
	base := "/repos/" + repo
	g.mux.HandleFunc("GET "+base, g.getRepo)
	g.mux.HandleFunc("GET "+base+"/git/ref/heads/{branch...}", g.getBranch)
	g.mux.HandleFunc("GET "+base+"/git/trees/{commit}", g.getTree)
	g.mux.HandleFunc("GET "+base+"/pulls", g.listPullRequests)
	g.mux.HandleFunc("GET "+base+"/issues", g.listIssues)
	g.mux.HandleFunc("POST "+base+"/issues", g.createIssue)
	g.mux.HandleFunc("GET "+base+"/issues/{number}", g.getIssue)
	g.mux.HandleFunc("PATCH "+base+"/issues/{number}", g.updateIssue)
	// ServeMux rejects {number}/comments next to comments/{id}, so listComments checks the list's name.
	g.mux.HandleFunc("GET "+base+"/issues/{number}/{list}", g.listComments)
	g.mux.HandleFunc("POST "+base+"/issues/{number}/comments", g.createComment)
	g.mux.HandleFunc("GET "+base+"/issues/comments/{id}", g.getComment)
	g.mux.HandleFunc("GET "+base+"/labels/{name}", g.getLabel)
	g.mux.HandleFunc("POST "+base+"/labels", g.createLabel)
	g.mux.HandleFunc("/", g.unknown)
	return g
}

// HTTPClient returns a client whose requests all go to the fake, whatever
// their host.
func (g *GitHub) HTTPClient() *http.Client {
	return &http.Client{Transport: Transport(g)}
}

// AddIssue adds an issue and returns its number. It picks the next number and
// the state open when they aren't set.
func (g *GitHub) AddIssue(issue Issue) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.addIssue(issue).Number
}

// Push points the default branch, main, to a commit with these files and
// directories.
func (g *GitHub) Push(commit string, entries ...TreeEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.commit = commit
	g.trees[commit] = slices.Clone(entries)
}

// Issue returns the issue with this number, and stops the test if there is none.
func (g *GitHub) Issue(number int) Issue {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	issue, ok := g.issues[number]
	if !ok {
		g.t.Fatalf("fake GitHub: %s has no issue #%d", g.repo, number)
	}
	return copyIssue(issue)
}

// Issues returns all issues by number.
func (g *GitHub) Issues() []Issue {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []Issue
	for _, number := range slices.Sorted(maps.Keys(g.issues)) {
		out = append(out, copyIssue(g.issues[number]))
	}
	return out
}

// Comments returns an issue's comments, oldest first.
func (g *GitHub) Comments(number int) []Comment {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.comments[number])
}

// HasLabel reports whether the repository has a label. Case doesn't matter.
func (g *GitHub) HasLabel(name string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.labels[strings.ToLower(name)]
}

// Requests returns the requests that had the right token, oldest first.
func (g *GitHub) Requests() []Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

// Writes returns the Requests that weren't a GET.
func (g *GitHub) Writes() []Request {
	return slices.DeleteFunc(g.Requests(), func(r Request) bool { return r.Method == http.MethodGet })
}

// ServeHTTP answers one request, so that a test can put its own handler in front
// of the fake.
func (g *GitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.token != "" && r.Header.Get("Authorization") != "Bearer "+g.token {
		reply(w, http.StatusUnauthorized, object{"message": "Bad credentials"})
		return
	}
	g.requests = append(g.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query()})
	g.mux.ServeHTTP(w, r)
}

func (g *GitHub) unknown(w http.ResponseWriter, r *http.Request) {
	// Not Fatalf, because requests can come from other goroutines.
	g.t.Errorf("fake GitHub: unknown request %s %s", r.Method, r.URL)
	reply(w, http.StatusNotImplemented, object{"message": "The fake GitHub doesn't know this request"})
}

func (g *GitHub) getRepo(w http.ResponseWriter, _ *http.Request) {
	reply(w, http.StatusOK, object{"full_name": g.repo, "default_branch": defaultBranch})
}

func (g *GitHub) getBranch(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("branch") != defaultBranch || g.commit == "" {
		notFound(w)
		return
	}
	reply(w, http.StatusOK, object{
		"ref":    "refs/heads/" + defaultBranch,
		"object": object{"type": "commit", "sha": g.commit},
	})
}

func (g *GitHub) getTree(w http.ResponseWriter, r *http.Request) {
	if !onlyHas(r, "recursive") || r.URL.Query().Get("recursive") != "1" {
		g.unknown(w, r)
		return
	}
	commit := r.PathValue("commit")
	entries, ok := g.trees[commit]
	if !ok {
		notFound(w)
		return
	}
	tree := []object{}
	for _, e := range entries {
		tree = append(tree, object{"path": e.Path, "type": e.Type, "sha": e.SHA})
	}
	// Like GitHub, the top-level sha is the commit's when asked by commit.
	reply(w, http.StatusOK, object{"sha": commit, "truncated": false, "tree": tree})
}

func (g *GitHub) listPullRequests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	owner, _, _ := strings.Cut(g.repo, "/")
	branch, ownHead := strings.CutPrefix(q.Get("head"), owner+":")
	if !onlyHas(r, "state", "head", "sort", "direction", "page", "per_page") ||
		cmp.Or(q.Get("sort"), "created") != "created" || q.Has("head") && !ownHead {
		g.unknown(w, r)
		return
	}
	g.replyIssues(w, r, func(issue *Issue) bool {
		return issue.IsPullRequest && (branch == "" || issue.Branch == branch)
	}, pullRequestJSON)
}

func (g *GitHub) listIssues(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if !onlyHas(r, "state", "labels", "sort", "direction", "page", "per_page") || cmp.Or(q.Get("sort"), "created") != "created" {
		g.unknown(w, r)
		return
	}
	g.replyIssues(w, r, func(issue *Issue) bool { return hasLabels(issue, q.Get("labels")) }, g.issueJSON)
}

// replyIssues replies with the issues that match, in the state, order and page
// that r asks for.
func (g *GitHub) replyIssues(w http.ResponseWriter, r *http.Request, match func(*Issue) bool, toJSON func(*Issue) object) {
	q := r.URL.Query()
	state := cmp.Or(q.Get("state"), "open")
	var out []object
	for _, number := range slices.Sorted(maps.Keys(g.issues)) {
		issue := g.issues[number]
		if (state == "all" || issue.State == state) && match(issue) {
			out = append(out, toJSON(issue))
		}
	}
	if q.Get("direction") != "asc" {
		slices.Reverse(out)
	}
	replyPage(w, r, out)
}

func (g *GitHub) createIssue(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title  string   `json:"title"`
		Body   string   `json:"body"`
		Labels []string `json:"labels"`
	}
	if !decode(w, r, &in) {
		return
	}
	issue := g.addIssue(Issue{Title: in.Title, Body: in.Body, Labels: in.Labels})
	reply(w, http.StatusCreated, g.issueJSON(issue))
}

func (g *GitHub) getIssue(w http.ResponseWriter, r *http.Request) {
	if issue, ok := g.findIssue(w, r); ok {
		reply(w, http.StatusOK, g.issueJSON(issue))
	}
}

func (g *GitHub) updateIssue(w http.ResponseWriter, r *http.Request) {
	issue, ok := g.findIssue(w, r)
	if !ok {
		return
	}
	var in struct {
		Title       *string  `json:"title"`
		Body        *string  `json:"body"`
		State       *string  `json:"state"`
		StateReason *string  `json:"state_reason"`
		Labels      []string `json:"labels"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Title != nil {
		issue.Title = *in.Title
	}
	if in.Body != nil {
		issue.Body = *in.Body
	}
	if in.State != nil {
		issue.State = *in.State
	}
	if in.StateReason != nil {
		issue.StateReason = *in.StateReason
	}
	if in.Labels != nil {
		issue.Labels = in.Labels
		g.addLabels(in.Labels)
	}
	reply(w, http.StatusOK, g.issueJSON(issue))
}

func (g *GitHub) listComments(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("list") != "comments" || !onlyHas(r, "since", "page", "per_page") {
		g.unknown(w, r)
		return
	}
	issue, ok := g.findIssue(w, r)
	if !ok {
		return
	}
	var since time.Time
	if s := r.URL.Query().Get("since"); s != "" {
		var err error
		if since, err = time.Parse(time.RFC3339, s); err != nil {
			reply(w, http.StatusUnprocessableEntity, object{"message": err.Error()})
			return
		}
	}
	var out []object
	for _, c := range g.comments[issue.Number] {
		if !c.CreatedAt.Before(since) {
			out = append(out, commentJSON(c))
		}
	}
	replyPage(w, r, out)
}

func (g *GitHub) createComment(w http.ResponseWriter, r *http.Request) {
	issue, ok := g.findIssue(w, r)
	if !ok {
		return
	}
	var in struct {
		Body string `json:"body"`
	}
	if !decode(w, r, &in) {
		return
	}
	g.lastCommentID++
	// GitHub's times are in whole seconds.
	c := Comment{ID: g.lastCommentID, Body: in.Body, CreatedAt: time.Now().UTC().Truncate(time.Second)}
	g.comments[issue.Number] = append(g.comments[issue.Number], c)
	reply(w, http.StatusCreated, commentJSON(c))
}

func (g *GitHub) getComment(w http.ResponseWriter, r *http.Request) {
	for _, comments := range g.comments {
		for _, c := range comments {
			if strconv.FormatInt(c.ID, 10) == r.PathValue("id") {
				reply(w, http.StatusOK, commentJSON(c))
				return
			}
		}
	}
	notFound(w)
}

func (g *GitHub) getLabel(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !g.labels[strings.ToLower(name)] {
		notFound(w)
		return
	}
	reply(w, http.StatusOK, object{"name": name})
}

func (g *GitHub) createLabel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	if g.labels[strings.ToLower(in.Name)] {
		reply(w, http.StatusUnprocessableEntity, object{
			"message": "Validation Failed",
			"errors":  []object{{"code": "already_exists"}},
		})
		return
	}
	g.addLabels([]string{in.Name})
	reply(w, http.StatusCreated, object{"name": in.Name})
}

func (g *GitHub) addIssue(issue Issue) *Issue {
	issue = copyIssue(&issue)
	issue.Number = cmp.Or(issue.Number, g.lastIssue+1)
	issue.State = cmp.Or(issue.State, "open")
	g.lastIssue = max(g.lastIssue, issue.Number)
	g.issues[issue.Number] = &issue
	g.addLabels(issue.Labels)
	return &issue
}

// addLabels adds labels to the repository, as GitHub does for an issue's new labels.
func (g *GitHub) addLabels(names []string) {
	for _, name := range names {
		g.labels[strings.ToLower(name)] = true
	}
}

func (g *GitHub) findIssue(w http.ResponseWriter, r *http.Request) (*Issue, bool) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil {
		g.unknown(w, r)
		return nil, false
	}
	issue, ok := g.issues[number]
	if !ok {
		notFound(w)
	}
	return issue, ok
}

type object = map[string]any

func (g *GitHub) issueJSON(issue *Issue) object {
	labels := []object{}
	for _, name := range issue.Labels {
		labels = append(labels, object{"name": name})
	}
	out := object{
		"number":   issue.Number,
		"title":    issue.Title,
		"body":     issue.Body,
		"state":    issue.State,
		"labels":   labels,
		"html_url": fmt.Sprintf("https://github.com/%s/issues/%d", g.repo, issue.Number),
		"user":     object{"login": issue.Author},

		"sub_issues_summary":         object{"total": issue.SubIssues, "completed": issue.CompletedSubIssues},
		"issue_dependencies_summary": object{"blocked_by": issue.OpenBlockers, "total_blocked_by": issue.Blockers},
	}
	if issue.StateReason != "" {
		out["state_reason"] = issue.StateReason
	}
	if issue.IsPullRequest {
		out["html_url"] = fmt.Sprintf("https://github.com/%s/pull/%d", g.repo, issue.Number)
		out["pull_request"] = object{"html_url": out["html_url"]}
	}
	return out
}

func pullRequestJSON(pr *Issue) object {
	out := object{
		"number":    pr.Number,
		"state":     pr.State,
		"head":      object{"ref": pr.Branch},
		"merged_at": nil,
	}
	if !pr.MergedAt.IsZero() {
		out["merged_at"] = pr.MergedAt
	}
	return out
}

func commentJSON(c Comment) object {
	return object{"id": c.ID, "body": c.Body, "created_at": c.CreatedAt}
}

func copyIssue(issue *Issue) Issue {
	out := *issue
	out.Labels = slices.Clone(issue.Labels)
	return out
}

// hasLabels reports whether issue has every label in a comma-separated list.
func hasLabels(issue *Issue, list string) bool {
	if list == "" {
		return true
	}
	for want := range strings.SplitSeq(list, ",") {
		if !slices.ContainsFunc(issue.Labels, func(l string) bool { return strings.EqualFold(l, want) }) {
			return false
		}
	}
	return true
}

func onlyHas(r *http.Request, params ...string) bool {
	for name := range r.URL.Query() {
		if !slices.Contains(params, name) {
			return false
		}
	}
	return true
}

func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		reply(w, http.StatusBadRequest, object{"message": "Problems parsing JSON"})
		return false
	}
	return true
}

func notFound(w http.ResponseWriter) {
	reply(w, http.StatusNotFound, object{"message": "Not Found"})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// replyPage replies with the page of items that r asks for, and links to the next one.
func replyPage(w http.ResponseWriter, r *http.Request, items []object) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	page = max(page, 1)
	size, _ := strconv.Atoi(q.Get("per_page"))
	size = min(cmp.Or(size, 30), 100)

	start := min((page-1)*size, len(items))
	end := min(start+size, len(items))
	if end < len(items) {
		next := *r.URL
		q.Set("page", strconv.Itoa(page+1))
		next.RawQuery = q.Encode()
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, next.String()))
	}
	reply(w, http.StatusOK, append([]object{}, items[start:end]...))
}
