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

// BotLogin is the author of the comments that requests create.
const BotLogin = "hl-agents[bot]"

// CheckApp is the slug of the app of the check runs that requests create.
const CheckApp = "octo-sts"

// defaultBranch is the name of the repository's default branch.
const defaultBranch = "main"

// Issue is an issue on the fake GitHub.
type Issue struct {
	Number      int
	Title       string
	Body        string
	State       string
	StateReason string
	// ClosedAt is zero for an open issue. Requests that close or reopen one change it.
	ClosedAt time.Time
	Author   string
	Labels   []string
	// SubIssues counts all sub-issues, and CompletedSubIssues the closed ones.
	SubIssues          int
	CompletedSubIssues int
	// Blockers counts all issues that block this one, and OpenBlockers the open ones.
	Blockers     int
	OpenBlockers int
	// IsPullRequest marks a pull request, which GitHub also lists as an issue.
	IsPullRequest bool
	// Branch is the branch that a pull request comes from.
	Branch string
	// MergedAt is zero for a pull request that isn't merged.
	MergedAt time.Time

	// The fields below are only for pull requests.

	Assignees []string
	UpdatedAt time.Time
	HeadSHA   string
	// HeadRepo is the fork that has Branch. When empty, it's the repository itself.
	HeadRepo string
	// HeadRepoDeleted marks a pull request from a fork that no longer exists.
	HeadRepoDeleted bool
	// Mergeable is nil while GitHub works it out.
	Mergeable      *bool
	MergeableState string
	// Commits are oldest first.
	Commits []Commit
	// CheckSuites and CheckRuns are those of the commit HeadSHA.
	CheckSuites   []CheckSuite
	CheckRuns     []CheckRun
	Files         []File
	ReviewThreads []ReviewThread
}

// Commit is a commit of a pull request.
type Commit struct {
	// Parents counts the parent commits. A merge commit has more than one.
	Parents     int
	CommittedAt time.Time
}

// CheckSuite is the group of check runs that one GitHub App has on a commit.
type CheckSuite struct {
	// App is the slug of the GitHub App.
	App    string
	Status string
	// Conclusion is empty until the suite is completed.
	Conclusion string
	// CheckRuns is the reported number of check runs. Issue.CheckRuns doesn't change it.
	CheckRuns int
	CreatedAt time.Time
}

// File is a file that a pull request changes.
type File struct {
	Path string
	// PreviousPath is empty unless the file was renamed.
	PreviousPath string
	Patch        string
}

// CheckRun is a check run on a commit.
type CheckRun struct {
	// ID is picked for check runs that requests create. Set it to have an added one updated.
	ID   int64
	Name string
	// App is the slug of the GitHub App that published it.
	App    string
	Status string
	// Conclusion is empty until the run is completed.
	Conclusion string
	HTMLURL    string
	Title      string
	Summary    string
	Text       string
	// Annotations counts the annotations that requests added.
	Annotations int
}

// ReviewThread is a thread of review comments on a pull request.
type ReviewThread struct {
	Resolved bool
	Path     string
	// Line is 0 when the thread isn't on a line of the current diff.
	Line int
	// Comments are oldest first.
	Comments []ReviewComment
}

// ReviewComment is a comment in a ReviewThread.
type ReviewComment struct {
	// Author is empty when the account was deleted.
	Author string
	// AuthorType is User or Bot, among others.
	AuthorType        string
	AuthorAssociation string
	Body              string
	URL               string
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
	ID   int64
	Body string
	// Author is empty when the account was deleted.
	Author string
	// AuthorType is User or Bot, among others.
	AuthorType        string
	AuthorAssociation string
	CreatedAt         time.Time
	// UpdatedAt is what a list's since parameter compares with.
	UpdatedAt time.Time
}

// Request is a request that the fake received.
type Request struct {
	Method string
	Path   string
	Query  url.Values
	// Token is empty for a request without one.
	Token string
}

// Failure makes requests fail with a 502.
type Failure struct {
	// Method and Path are those of the Request.
	Method string
	Path   string
	// Times is how many requests fail.
	Times int
	// AfterEffect has a request do its work before it fails, as after a timeout.
	AfterEffect bool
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
	failures      []*Failure
	waiters       []waiter
	lastIssue     int
	lastCommentID int64
	lastCheckID   int64
}

type waiter struct {
	method, path string
	done         chan struct{}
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
	g.mux.HandleFunc("GET "+base+"/pulls/{number}", g.getPullRequest)
	g.mux.HandleFunc("GET "+base+"/pulls/{number}/commits", g.listCommits)
	g.mux.HandleFunc("GET "+base+"/pulls/{number}/files", g.listFiles)
	g.mux.HandleFunc("GET "+base+"/commits/{sha}/check-suites", g.listCheckSuites)
	g.mux.HandleFunc("GET "+base+"/commits/{sha}/check-runs", g.listCheckRuns)
	g.mux.HandleFunc("POST "+base+"/check-runs", g.createCheckRun)
	g.mux.HandleFunc("PATCH "+base+"/check-runs/{id}", g.updateCheckRun)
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
	g.mux.HandleFunc("POST /graphql", g.graphQL)
	g.mux.HandleFunc("/", g.unknown)
	return g
}

// HTTPClient returns a client whose requests all go to the fake, whatever
// their host.
func (g *GitHub) HTTPClient() *http.Client {
	return &http.Client{Transport: Transport(g)}
}

// AddIssue adds an issue and returns its number. It picks the next number and
// the state open when they aren't set. It replaces an issue that has
// the same number.
func (g *GitHub) AddIssue(issue Issue) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.addIssue(issue).Number
}

// AddComment adds a comment to an issue or pull request. It picks the next ID,
// and uses CreatedAt for UpdatedAt, when they aren't set.
func (g *GitHub) AddComment(number int, c Comment) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.addComment(number, c)
}

// EditComment replaces the body of a comment, and stops the test if there is none with this ID.
func (g *GitHub) EditComment(id int64, body string) {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	number, i := g.findComment(id)
	c := &g.comments[number][i]
	c.Body, c.UpdatedAt = body, now()
}

// DeleteComment deletes a comment, and stops the test if there is none with this ID.
func (g *GitHub) DeleteComment(id int64) {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	number, i := g.findComment(id)
	g.comments[number] = slices.Delete(g.comments[number], i, i+1)
}

// Fail makes the next requests that match f fail.
func (g *GitHub) Fail(f Failure) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failures = append(g.failures, &f)
}

// Handled returns a channel that closes after the next request with this
// method and path that doesn't fail because of Fail.
func (g *GitHub) Handled(method, path string) <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	done := make(chan struct{})
	g.waiters = append(g.waiters, waiter{method, path, done})
	return done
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
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if g.token != "" && token != g.token {
		reply(w, http.StatusUnauthorized, object{"message": "Bad credentials"})
		return
	}
	g.requests = append(g.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Token: token})
	if f := g.nextFailure(r); f != nil {
		if f.AfterEffect {
			g.mux.ServeHTTP(httptest.NewRecorder(), r)
		}
		reply(w, http.StatusBadGateway, object{"message": "Bad Gateway"})
		return
	}
	g.mux.ServeHTTP(w, r)
	g.waiters = slices.DeleteFunc(g.waiters, func(wait waiter) bool {
		if wait.method != r.Method || wait.path != r.URL.Path {
			return false
		}
		close(wait.done)
		return true
	})
}

// nextFailure returns the failure for r and counts it, or nil when r doesn't fail.
func (g *GitHub) nextFailure(r *http.Request) *Failure {
	for _, f := range g.failures {
		if f.Times > 0 && f.Method == r.Method && f.Path == r.URL.Path {
			f.Times--
			return f
		}
	}
	return nil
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
		return issue.IsPullRequest && (branch == "" || issue.Branch == branch && g.headRepo(issue) == g.repo)
	}, g.pullRequestJSON)
}

func (g *GitHub) getPullRequest(w http.ResponseWriter, r *http.Request) {
	pr, ok := g.findPullRequest(w, r)
	if !ok {
		return
	}
	out := g.pullRequestJSON(pr)
	// Lists don't have these.
	out["mergeable"] = pr.Mergeable
	out["mergeable_state"] = pr.MergeableState
	out["commits"] = len(pr.Commits)
	reply(w, http.StatusOK, out)
}

func (g *GitHub) listCommits(w http.ResponseWriter, r *http.Request) {
	if !onlyHas(r, "page", "per_page") {
		g.unknown(w, r)
		return
	}
	pr, ok := g.findPullRequest(w, r)
	if !ok {
		return
	}
	var out []object
	for _, c := range pr.Commits {
		parents := []object{}
		for i := range c.Parents {
			parents = append(parents, object{"sha": fmt.Sprintf("parent-%d", i+1)})
		}
		out = append(out, object{
			"commit":  object{"committer": object{"date": c.CommittedAt}},
			"parents": parents,
		})
	}
	replyPage(w, r, out)
}

func (g *GitHub) listFiles(w http.ResponseWriter, r *http.Request) {
	if !onlyHas(r, "page", "per_page") {
		g.unknown(w, r)
		return
	}
	pr, ok := g.findPullRequest(w, r)
	if !ok {
		return
	}
	var out []object
	for _, f := range pr.Files {
		out = append(out, object{"filename": f.Path, "previous_filename": f.PreviousPath, "patch": f.Patch})
	}
	replyPage(w, r, out)
}

func (g *GitHub) listCheckSuites(w http.ResponseWriter, r *http.Request) {
	if !onlyHas(r, "page", "per_page") {
		g.unknown(w, r)
		return
	}
	g.replyChecks(w, r, "check_suites", func(pr *Issue) (out []object) {
		for _, suite := range pr.CheckSuites {
			out = append(out, checkSuiteJSON(suite))
		}
		return out
	})
}

func (g *GitHub) listCheckRuns(w http.ResponseWriter, r *http.Request) {
	if !onlyHas(r, "filter", "page", "per_page") || cmp.Or(r.URL.Query().Get("filter"), "latest") != "latest" {
		g.unknown(w, r)
		return
	}
	g.replyChecks(w, r, "check_runs", func(pr *Issue) (out []object) {
		for _, run := range pr.CheckRuns {
			out = append(out, checkRunJSON(run))
		}
		return out
	})
}

func (g *GitHub) createCheckRun(w http.ResponseWriter, r *http.Request) {
	var in checkRunRequest
	if !decode(w, r, &in) {
		return
	}
	for _, pr := range g.issues {
		if pr.HeadSHA != in.HeadSHA {
			continue
		}
		g.lastCheckID++
		run := CheckRun{ID: g.lastCheckID, App: CheckApp, Status: "queued"}
		in.apply(&run)
		pr.CheckRuns = append(pr.CheckRuns, run)
		reply(w, http.StatusCreated, checkRunJSON(run))
		return
	}
	reply(w, http.StatusUnprocessableEntity, object{"message": "No commit found for SHA: " + in.HeadSHA})
}

func (g *GitHub) updateCheckRun(w http.ResponseWriter, r *http.Request) {
	var in checkRunRequest
	if !decode(w, r, &in) {
		return
	}
	for _, pr := range g.issues {
		for i := range pr.CheckRuns {
			run := &pr.CheckRuns[i]
			if strconv.FormatInt(run.ID, 10) == r.PathValue("id") {
				in.apply(run)
				reply(w, http.StatusOK, checkRunJSON(*run))
				return
			}
		}
	}
	notFound(w)
}

type checkRunRequest struct {
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Output     *struct {
		Title       string            `json:"title"`
		Summary     string            `json:"summary"`
		Text        string            `json:"text"`
		Annotations []json.RawMessage `json:"annotations"`
	} `json:"output"`
}

// apply changes run like GitHub does: fields that aren't sent stay, and a conclusion completes it.
func (in checkRunRequest) apply(run *CheckRun) {
	run.Name = cmp.Or(in.Name, run.Name)
	run.Status = cmp.Or(in.Status, run.Status)
	if in.Conclusion != "" {
		run.Status, run.Conclusion = "completed", in.Conclusion
	}
	if in.Output != nil {
		run.Title, run.Summary, run.Text = in.Output.Title, in.Output.Summary, in.Output.Text
		run.Annotations += len(in.Output.Annotations)
	}
}

// replyChecks replies with the page that r asks for of the checks on its commit, in the field key.
func (g *GitHub) replyChecks(w http.ResponseWriter, r *http.Request, key string, checks func(*Issue) []object) {
	sha := r.PathValue("sha")
	found := false
	var out []object
	for _, issue := range g.issues {
		if issue.HeadSHA != sha {
			continue
		}
		found = true
		out = append(out, checks(issue)...)
	}
	if !found {
		reply(w, http.StatusUnprocessableEntity, object{"message": "No commit found for SHA: " + sha})
		return
	}
	reply(w, http.StatusOK, object{"total_count": len(out), key: pageItems(w, r, out)})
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
		if *in.State != "closed" {
			issue.ClosedAt = time.Time{}
		} else if issue.State != "closed" {
			issue.ClosedAt = now()
		}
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
		if !c.UpdatedAt.Before(since) {
			out = append(out, g.commentJSON(issue, c))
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
	c := g.addComment(issue.Number, Comment{
		Body:              in.Body,
		Author:            BotLogin,
		AuthorType:        "Bot",
		AuthorAssociation: "NONE",
		CreatedAt:         now(),
	})
	reply(w, http.StatusCreated, g.commentJSON(issue, c))
}

func (g *GitHub) getComment(w http.ResponseWriter, r *http.Request) {
	for number, comments := range g.comments {
		for _, c := range comments {
			if strconv.FormatInt(c.ID, 10) == r.PathValue("id") {
				reply(w, http.StatusOK, g.commentJSON(g.issues[number], c))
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
	for _, run := range issue.CheckRuns {
		g.lastCheckID = max(g.lastCheckID, run.ID)
	}
	g.issues[issue.Number] = &issue
	g.addLabels(issue.Labels)
	return &issue
}

func (g *GitHub) addComment(number int, c Comment) Comment {
	c.ID = cmp.Or(c.ID, g.lastCommentID+1)
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = c.CreatedAt
	}
	g.lastCommentID = max(g.lastCommentID, c.ID)
	g.comments[number] = append(g.comments[number], c)
	return c
}

func (g *GitHub) findComment(id int64) (number, index int) {
	g.t.Helper()
	for number, comments := range g.comments {
		if i := slices.IndexFunc(comments, func(c Comment) bool { return c.ID == id }); i >= 0 {
			return number, i
		}
	}
	g.t.Fatalf("fake GitHub: %s has no comment %d", g.repo, id)
	return 0, 0
}

// now is the current time in whole seconds, as GitHub's times are.
func now() time.Time { return time.Now().UTC().Truncate(time.Second) }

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

func (g *GitHub) findPullRequest(w http.ResponseWriter, r *http.Request) (*Issue, bool) {
	pr, ok := g.findIssue(w, r)
	if ok && !pr.IsPullRequest {
		notFound(w)
		return nil, false
	}
	return pr, ok
}

// headRepo returns the repository that has a pull request's branch, and
// nothing when it was deleted.
func (g *GitHub) headRepo(pr *Issue) string {
	if pr.HeadRepoDeleted {
		return ""
	}
	return cmp.Or(pr.HeadRepo, g.repo)
}

type object = map[string]any

func (g *GitHub) issueJSON(issue *Issue) object {
	out := object{
		"number":   issue.Number,
		"title":    issue.Title,
		"body":     issue.Body,
		"state":    issue.State,
		"labels":   labelsJSON(issue.Labels),
		"html_url": g.htmlURL(issue),
		"user":     object{"login": issue.Author},

		"sub_issues_summary":         object{"total": issue.SubIssues, "completed": issue.CompletedSubIssues},
		"issue_dependencies_summary": object{"blocked_by": issue.OpenBlockers, "total_blocked_by": issue.Blockers},
	}
	if !issue.ClosedAt.IsZero() {
		out["closed_at"] = issue.ClosedAt
	}
	if issue.StateReason != "" {
		out["state_reason"] = issue.StateReason
	}
	if issue.IsPullRequest {
		out["pull_request"] = object{"html_url": out["html_url"]}
	}
	return out
}

func (g *GitHub) htmlURL(issue *Issue) string {
	kind := "issues"
	if issue.IsPullRequest {
		kind = "pull"
	}
	return fmt.Sprintf("https://github.com/%s/%s/%d", g.repo, kind, issue.Number)
}

func (g *GitHub) pullRequestJSON(pr *Issue) object {
	assignees := []object{}
	for _, login := range pr.Assignees {
		assignees = append(assignees, object{"login": login})
	}
	head := object{"ref": pr.Branch, "sha": pr.HeadSHA, "repo": nil}
	if repo := g.headRepo(pr); repo != "" {
		head["repo"] = object{"full_name": repo}
	}
	out := object{
		"number":     pr.Number,
		"title":      pr.Title,
		"body":       pr.Body,
		"state":      pr.State,
		"labels":     labelsJSON(pr.Labels),
		"assignees":  assignees,
		"html_url":   g.htmlURL(pr),
		"user":       object{"login": pr.Author},
		"head":       head,
		"base":       object{"ref": defaultBranch, "repo": object{"full_name": g.repo}},
		"updated_at": pr.UpdatedAt,
		"merged_at":  nil,
	}
	if !pr.ClosedAt.IsZero() {
		out["closed_at"] = pr.ClosedAt
	}
	if !pr.MergedAt.IsZero() {
		out["merged_at"] = pr.MergedAt
	}
	return out
}

func labelsJSON(names []string) []object {
	labels := []object{}
	for _, name := range names {
		labels = append(labels, object{"name": name})
	}
	return labels
}

func checkSuiteJSON(suite CheckSuite) object {
	out := object{
		"app":                     object{"slug": suite.App},
		"status":                  suite.Status,
		"conclusion":              nil,
		"latest_check_runs_count": suite.CheckRuns,
		"created_at":              suite.CreatedAt,
	}
	if suite.Conclusion != "" {
		out["conclusion"] = suite.Conclusion
	}
	return out
}

func checkRunJSON(run CheckRun) object {
	out := object{
		"id":         run.ID,
		"app":        object{"slug": run.App},
		"name":       run.Name,
		"status":     run.Status,
		"conclusion": nil,
		"html_url":   run.HTMLURL,
		"output":     object{"title": run.Title, "summary": run.Summary, "text": run.Text},
	}
	if run.Conclusion != "" {
		out["conclusion"] = run.Conclusion
	}
	return out
}

func (g *GitHub) commentJSON(issue *Issue, c Comment) object {
	out := object{
		"id":                 c.ID,
		"body":               c.Body,
		"html_url":           fmt.Sprintf("%s#issuecomment-%d", g.htmlURL(issue), c.ID),
		"user":               nil,
		"author_association": c.AuthorAssociation,
		"created_at":         c.CreatedAt,
		"updated_at":         c.UpdatedAt,
	}
	if c.Author != "" {
		out["user"] = object{"login": c.Author, "type": c.AuthorType}
	}
	return out
}

func copyIssue(issue *Issue) Issue {
	out := *issue
	out.Labels = slices.Clone(issue.Labels)
	out.Assignees = slices.Clone(issue.Assignees)
	out.Commits = slices.Clone(issue.Commits)
	out.CheckSuites = slices.Clone(issue.CheckSuites)
	out.CheckRuns = slices.Clone(issue.CheckRuns)
	out.Files = slices.Clone(issue.Files)
	out.ReviewThreads = slices.Clone(issue.ReviewThreads)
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
	reply(w, http.StatusOK, pageItems(w, r, items))
}

// pageItems returns the page of items that r asks for, and adds the link to the next one to w.
func pageItems(w http.ResponseWriter, r *http.Request, items []object) []object {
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
	return append([]object{}, items[start:end]...)
}
