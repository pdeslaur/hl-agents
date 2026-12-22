package findings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/pdeslaur/hl-agents/internal/github"
)

type fakeIssue struct {
	Number      int
	Title       string
	Body        string
	State       string
	StateReason string
	Labels      []string
	IsPR        bool
}

type fakeRequest struct {
	Method string
	Path   string
	Query  string
}

type fakeGitHub struct {
	mu          sync.Mutex
	repo        string
	token       string
	nextNumber  int
	issues      map[int]*fakeIssue
	issueOrder  []int
	labels      map[string]bool
	comments    map[int][]string
	requests    []fakeRequest
	writeCalls  int
	listPerPage int // if > 0, overrides per_page=100 for pagination tests
}

func newFakeGitHub(t *testing.T, repo, token string) *fakeGitHub {
	t.Helper()
	return &fakeGitHub{
		repo:       repo,
		token:      token,
		nextNumber: 1,
		issues:     make(map[int]*fakeIssue),
		labels:     make(map[string]bool),
		comments:   make(map[int][]string),
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func (f *fakeGitHub) reconciler() *Reconciler {
	return &Reconciler{
		API: &GitHub{
			Client: &github.Client{
				APIURL: "https://api.github.test",
				HTTPClient: &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						rec := httptest.NewRecorder()
						f.handle(rec, r)
						return rec.Result(), nil
					}),
				},
			},
		},
	}
}

func (f *fakeGitHub) seedIssue(iss fakeIssue) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if iss.Number == 0 {
		iss.Number = f.nextNumber
	}
	if iss.Number >= f.nextNumber {
		f.nextNumber = iss.Number + 1
	}
	if iss.State == "" {
		iss.State = "open"
	}
	cp := iss
	cp.Labels = slices.Clone(iss.Labels)
	f.issues[cp.Number] = &cp
	f.issueOrder = append(f.issueOrder, cp.Number)
	for _, l := range cp.Labels {
		f.labels[strings.ToLower(l)] = true
	}
	return cp.Number
}

func (f *fakeGitHub) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	f.requests = append(f.requests, fakeRequest{
		Method: r.Method,
		Path:   r.URL.EscapedPath(),
		Query:  r.URL.RawQuery,
	})
	if r.Method != http.MethodGet {
		f.writeCalls++
	}

	prefix := "/repos/" + f.repo
	if !strings.HasPrefix(r.URL.EscapedPath(), prefix) {
		http.Error(w, "unknown repo", http.StatusNotFound)
		return
	}
	rest := strings.TrimPrefix(r.URL.EscapedPath(), prefix)

	switch {
	case rest == "/issues" && r.Method == http.MethodGet:
		f.handleListIssues(w, r)
	case rest == "/issues" && r.Method == http.MethodPost:
		f.handleCreateIssue(w, r)
	case strings.HasPrefix(rest, "/issues/") && strings.HasSuffix(rest, "/comments") && r.Method == http.MethodPost:
		numStr := strings.TrimSuffix(strings.TrimPrefix(rest, "/issues/"), "/comments")
		f.handleCreateComment(w, r, numStr)
	case strings.HasPrefix(rest, "/issues/") && r.Method == http.MethodPatch:
		numStr := strings.TrimPrefix(rest, "/issues/")
		f.handlePatchIssue(w, r, numStr)
	case rest == "/labels" && r.Method == http.MethodPost:
		f.handleCreateLabel(w, r)
	case strings.HasPrefix(rest, "/labels/") && r.Method == http.MethodGet:
		name, err := url.PathUnescape(strings.TrimPrefix(rest, "/labels/"))
		if err != nil {
			http.Error(w, "bad label", http.StatusBadRequest)
			return
		}
		if !f.labels[strings.ToLower(name)] {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"name":` + strconv.Quote(name) + `}`))
	default:
		http.Error(w, "not found: "+r.Method+" "+rest, http.StatusNotFound)
	}
}

func (f *fakeGitHub) handleListIssues(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	wantLabel := r.URL.Query().Get("labels")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if perPage < 1 {
		perPage = 100
	}
	if f.listPerPage > 0 {
		perPage = f.listPerPage
	}

	var matched []*fakeIssue
	for _, num := range f.issueOrder {
		iss := f.issues[num]
		if state != "" && iss.State != state {
			continue
		}
		if wantLabel != "" && !hasLabel(iss.Labels, wantLabel) {
			continue
		}
		matched = append(matched, iss)
	}

	start := (page - 1) * perPage
	if start >= len(matched) {
		_ = json.NewEncoder(w).Encode([]any{})
		return
	}
	end := min(start+perPage, len(matched))
	out := make([]map[string]any, 0, end-start)
	for _, iss := range matched[start:end] {
		out = append(out, f.encodeIssue(iss))
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fakeGitHub) handleCreateIssue(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title  string   `json:"title"`
		Body   string   `json:"body"`
		Labels []string `json:"labels"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	num := f.nextNumber
	f.nextNumber++
	iss := &fakeIssue{
		Number: num,
		Title:  in.Title,
		Body:   in.Body,
		State:  "open",
		Labels: slices.Clone(in.Labels),
	}
	f.issues[num] = iss
	f.issueOrder = append(f.issueOrder, num)
	for _, l := range in.Labels {
		f.labels[strings.ToLower(l)] = true
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(f.encodeIssue(iss))
}

func (f *fakeGitHub) handlePatchIssue(w http.ResponseWriter, r *http.Request, numStr string) {
	num, err := strconv.Atoi(numStr)
	if err != nil {
		http.Error(w, "bad issue number", http.StatusBadRequest)
		return
	}
	iss, ok := f.issues[num]
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var in struct {
		Title       *string  `json:"title"`
		Body        *string  `json:"body"`
		State       *string  `json:"state"`
		StateReason *string  `json:"state_reason"`
		Labels      []string `json:"labels"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if in.Title != nil {
		iss.Title = *in.Title
	}
	if in.Body != nil {
		iss.Body = *in.Body
	}
	if in.State != nil {
		iss.State = *in.State
	}
	if in.StateReason != nil {
		iss.StateReason = *in.StateReason
	}
	if in.Labels != nil {
		iss.Labels = slices.Clone(in.Labels)
	}
	_ = json.NewEncoder(w).Encode(f.encodeIssue(iss))
}

func (f *fakeGitHub) handleCreateComment(w http.ResponseWriter, r *http.Request, numStr string) {
	num, err := strconv.Atoi(numStr)
	if err != nil {
		http.Error(w, "bad issue number", http.StatusBadRequest)
		return
	}
	if _, ok := f.issues[num]; !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var in struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.comments[num] = append(f.comments[num], in.Body)
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(`{"id":1}`))
}

func (f *fakeGitHub) handleCreateLabel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string `json:"name"`
		Color       string `json:"color"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	key := strings.ToLower(in.Name)
	if f.labels[key] {
		http.Error(w, `{"message":"Validation Failed","errors":[{"code":"already_exists"}]}`, http.StatusUnprocessableEntity)
		return
	}
	f.labels[key] = true
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(`{"name":` + strconv.Quote(in.Name) + `}`))
}

func (f *fakeGitHub) encodeIssue(iss *fakeIssue) map[string]any {
	labels := make([]map[string]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		labels = append(labels, map[string]string{"name": l})
	}
	m := map[string]any{
		"number":   iss.Number,
		"title":    iss.Title,
		"body":     iss.Body,
		"html_url": fmt.Sprintf("https://github.com/%s/issues/%d", f.repo, iss.Number),
		"labels":   labels,
	}
	if iss.IsPR {
		m["pull_request"] = map[string]any{"url": "https://api.github.com/pulls/1"}
	}
	return m
}

func mustRender(t *testing.T, f Finding) (string, string) {
	t.Helper()
	title, body, err := RenderIssue(f)
	if err != nil {
		t.Fatalf("RenderIssue(%q): %v", f.ID, err)
	}
	return title, body
}

func TestManagedLabel(t *testing.T) {
	t.Run("short paths", func(t *testing.T) {
		cases := []struct {
			identity string
			path     string
			want     string
		}{
			{"auditor", "internal/findings", "hl:auditor:internal/findings"},
			{"auditor", "/internal/findings/", "hl:auditor:internal/findings"},
			{"auditor", "./internal/findings", "hl:auditor:internal/findings"},
			{"auditor", "", "hl:auditor:."},
			{"auditor", ".", "hl:auditor:."},
			{"auditor", "/", "hl:auditor:."},
		}
		for _, tc := range cases {
			if got := ManagedLabel(tc.identity, tc.path); got != tc.want {
				t.Errorf("ManagedLabel(%q, %q) = %q, want %q", tc.identity, tc.path, got, tc.want)
			}
		}
	})

	t.Run("long path is hashed under 50 chars", func(t *testing.T) {
		p1 := "packages/services/billing/internal/reconciliation/v1/handlers"
		p2 := "packages/services/billing/internal/reconciliation/v2/handlers"
		l1 := ManagedLabel("auditor", p1)
		l2 := ManagedLabel("auditor", p2)

		if len(l1) > maxLabelLen || utf8.RuneCountInString(l1) > maxLabelLen {
			t.Fatalf("ManagedLabel(%q) len = %d, want <= %d", l1, len(l1), maxLabelLen)
		}
		if want := "hl:auditor:packages/services/billing/-f802cbd5ef25"; l1 != want {
			t.Fatalf("ManagedLabel(%q) = %q, want %q", p1, l1, want)
		}
		if l1 != ManagedLabel("auditor", p1) {
			t.Fatalf("ManagedLabel is not deterministic: %q", l1)
		}
		if l1 == l2 {
			t.Fatalf("distinct long paths collided: %q", l1)
		}
		if !strings.HasPrefix(l1, "hl:auditor:") {
			t.Fatalf("expected prefix hl:auditor:, got %q", l1)
		}
	})

	t.Run("long path keeps trailing space before hash", func(t *testing.T) {
		p := strings.Repeat("a", 25) + " " + strings.Repeat("b", 30)
		want := "hl:auditor:aaaaaaaaaaaaaaaaaaaaaaaaa -c1fde66b7071"
		if got := ManagedLabel("auditor", p); got != want {
			t.Fatalf("ManagedLabel(%q) = %q, want %q", p, got, want)
		}
	})

	t.Run("long utf8 path stays valid utf8 under 50 chars", func(t *testing.T) {
		p := strings.Repeat("é", 40)
		l := ManagedLabel("auditor", p)
		if !utf8.ValidString(l) {
			t.Fatalf("ManagedLabel produced invalid UTF-8: %q", l)
		}
		if len(l) > maxLabelLen {
			t.Fatalf("ManagedLabel len = %d, want <= %d", len(l), maxLabelLen)
		}
	})
}

func TestReconcileCreateAndLabels(t *testing.T) {
	gh := newFakeGitHub(t, "o/r", "tok-1")
	r := gh.reconciler()

	managed := ManagedLabel("auditor", "internal/findings")
	latest := []Finding{
		{ID: "f-one", Title: "First finding", Body: "Details one.", Path: "internal/findings"},
		{ID: "f-two", Title: "Second finding", Body: "Details two.", Path: "internal/findings"},
	}

	res, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:    "tok-1",
		Repo:     "o/r",
		Identity: "auditor",
		Path:     "internal/findings",
		Labels:   []string{"audit"},
	}, latest)
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Created != 2 || res.Updated != 0 || res.Closed != 0 || res.Skipped != 0 || res.Capped != 0 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if len(res.Open) != 2 {
		t.Fatalf("len(res.Open) = %d, want 2", len(res.Open))
	}
	if !gh.labels[strings.ToLower(managed)] {
		t.Fatalf("managed label %q was not created", managed)
	}

	// Verify created issues have ONLY config labels + managed label (no default needs-human).
	for _, num := range gh.issueOrder {
		iss := gh.issues[num]
		wantLabels := []string{"audit", managed}
		if !slices.Equal(iss.Labels, wantLabels) {
			t.Errorf("issue #%d labels = %v, want %v", num, iss.Labels, wantLabels)
		}
		decoded, ok, err := Decode(iss.Body)
		if err != nil || !ok {
			t.Errorf("issue #%d body missing finding JSON: ok=%v err=%v", num, ok, err)
		}
		if decoded.ID != "f-one" && decoded.ID != "f-two" {
			t.Errorf("issue #%d decoded unexpected ID %q", num, decoded.ID)
		}
	}
}

func TestReconcileNoDefaultNeedsHuman(t *testing.T) {
	gh := newFakeGitHub(t, "o/r", "tok-1")
	r := gh.reconciler()

	managed := ManagedLabel("auditor", "pkg/a")
	_, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:    "tok-1",
		Repo:     "o/r",
		Identity: "auditor",
		Path:     "pkg/a",
		// No config labels set.
	}, []Finding{{ID: "only-managed", Title: "Title", Body: "Body"}})
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	iss := gh.issues[1]
	wantLabels := []string{managed}
	if !slices.Equal(iss.Labels, wantLabels) {
		t.Fatalf("labels = %v, want %v (must not add default needs-human)", iss.Labels, wantLabels)
	}
}

func TestReconcileUnchangedIsNoOp(t *testing.T) {
	gh := newFakeGitHub(t, "o/r", "tok-1")
	r := gh.reconciler()

	managed := ManagedLabel("auditor", "pkg/a")
	f := Finding{ID: "same-id", Title: "Unchanged title", Body: "Line 1\nLine 2"}
	title, body := mustRender(t, f)
	// Seed with CRLF to verify newline normalization does not cause false updates.
	gh.seedIssue(fakeIssue{
		Title:  title,
		Body:   strings.ReplaceAll(body, "\n", "\r\n"),
		Labels: []string{managed, "audit", "person-label"},
	})

	res, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:    "tok-1",
		Repo:     "o/r",
		Identity: "auditor",
		Path:     "pkg/a",
		Labels:   []string{"audit"},
	}, []Finding{f})
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Created != 0 || res.Updated != 0 || res.Closed != 0 {
		t.Fatalf("unexpected actions on unchanged finding: %+v", res)
	}
	if gh.writeCalls != 0 {
		t.Fatalf("writeCalls = %d, want 0 (requests: %+v)", gh.writeCalls, gh.requests)
	}
	if len(res.Open) != 1 || res.Open[0].Finding.ID != "same-id" {
		t.Fatalf("res.Open = %+v, want [same-id]", res.Open)
	}
}

func TestReconcileUpdatePreservesPersonLabels(t *testing.T) {
	gh := newFakeGitHub(t, "o/r", "tok-1")
	r := gh.reconciler()

	managed := ManagedLabel("auditor", "pkg/a")
	oldFinding := Finding{ID: "upd-id", Title: "Old title", Body: "Old body"}
	oldTitle, oldBody := mustRender(t, oldFinding)

	num := gh.seedIssue(fakeIssue{
		Title:  oldTitle,
		Body:   oldBody,
		Labels: []string{managed, "hl:auditor:stale-managed", "priority:p1", "triaged"},
	})

	newFinding := Finding{ID: "upd-id", Title: "New title", Body: "Updated body"}
	res, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:    "tok-1",
		Repo:     "o/r",
		Identity: "auditor",
		Path:     "pkg/a",
		Labels:   []string{"audit"},
	}, []Finding{newFinding})
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Updated != 1 || res.Created != 0 || res.Closed != 0 {
		t.Fatalf("unexpected counts: %+v", res)
	}

	iss := gh.issues[num]
	wantTitle, wantBody := mustRender(t, newFinding)
	if iss.Title != wantTitle || iss.Body != wantBody {
		t.Fatalf("issue not updated:\ntitle=%q want %q\nbody=%q want %q", iss.Title, wantTitle, iss.Body, wantBody)
	}
	// Person labels survived; stale managed label replaced; removed config label stays absent.
	for _, want := range []string{"priority:p1", "triaged", managed} {
		if !hasLabel(iss.Labels, want) {
			t.Errorf("updated issue missing label %q; got %v", want, iss.Labels)
		}
	}
	if hasLabel(iss.Labels, "audit") {
		t.Errorf("removed configured label %q was re-added; got %v", "audit", iss.Labels)
	}
	if hasLabel(iss.Labels, "hl:auditor:stale-managed") {
		t.Errorf("stale managed label was not replaced; got %v", iss.Labels)
	}
}

func TestReconcileCloseWithComment(t *testing.T) {
	gh := newFakeGitHub(t, "o/r", "tok-1")
	r := gh.reconciler()

	managed := ManagedLabel("auditor", "pkg/a")
	f := Finding{ID: "fixed-id", Title: "Fixed issue", Body: "Was broken."}
	title, body := mustRender(t, f)
	num := gh.seedIssue(fakeIssue{
		Title:  title,
		Body:   body,
		Labels: []string{managed, "needs-human"},
	})

	res, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:    "tok-1",
		Repo:     "o/r",
		Identity: "auditor",
		Path:     "pkg/a",
		Labels:   []string{"needs-human"},
	}, nil)
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Closed != 1 || len(res.Open) != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	iss := gh.issues[num]
	if iss.State != "closed" {
		t.Fatalf("issue state = %q, want closed", iss.State)
	}
	if len(gh.comments[num]) != 1 || gh.comments[num][0] == "" {
		t.Fatalf("expected closing comment, got %v", gh.comments[num])
	}
}

func TestReconcileSkipLabel(t *testing.T) {
	gh := newFakeGitHub(t, "o/r", "tok-1")
	r := gh.reconciler()

	managed := ManagedLabel("auditor", "pkg/a")
	skip := SkipLabel("auditor")

	// 1. Skipped issue whose finding changed -> must NOT update.
	fChanged := Finding{ID: "skip-changed", Title: "Old", Body: "Old body"}
	t1, b1 := mustRender(t, fChanged)
	num1 := gh.seedIssue(fakeIssue{
		Title:  t1,
		Body:   b1,
		Labels: []string{managed, skip},
	})

	// 2. Skipped issue whose finding disappeared -> must NOT close.
	fGone := Finding{ID: "skip-gone", Title: "Gone", Body: "Gone body"}
	t2, b2 := mustRender(t, fGone)
	num2 := gh.seedIssue(fakeIssue{
		Title:  t2,
		Body:   b2,
		Labels: []string{managed, skip},
	})

	// 3. Issue with config label "needs-human" (NOT skip:<identity>) -> MUST update.
	fConfigLabel := Finding{ID: "needs-human-ok", Title: "Before", Body: "Before"}
	t3, b3 := mustRender(t, fConfigLabel)
	num3 := gh.seedIssue(fakeIssue{
		Title:  t3,
		Body:   b3,
		Labels: []string{managed, "needs-human"},
	})

	res, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:    "tok-1",
		Repo:     "o/r",
		Identity: "auditor",
		Path:     "pkg/a",
		Labels:   []string{"needs-human"},
	}, []Finding{
		{ID: "skip-changed", Title: "New", Body: "New body"},
		{ID: "needs-human-ok", Title: "After", Body: "After"},
	})
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Skipped != 2 || res.Updated != 1 || res.Closed != 0 || res.Created != 0 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if gh.issues[num1].Title != "Old" {
		t.Errorf("skipped issue #%d was updated", num1)
	}
	if gh.issues[num2].State != "open" || len(gh.comments[num2]) != 0 {
		t.Errorf("skipped issue #%d was closed or commented", num2)
	}
	if gh.issues[num3].Title != "After" {
		t.Errorf("issue #%d with config label needs-human was not updated", num3)
	}
	if len(res.Open) != 3 {
		t.Fatalf("len(res.Open) = %d, want 3", len(res.Open))
	}
}

func TestReconcileMaxOpenIssuesClosesBeforeCreates(t *testing.T) {
	gh := newFakeGitHub(t, "o/r", "tok-1")
	r := gh.reconciler()

	managed := ManagedLabel("auditor", "pkg/a")
	// Seed 2 open issues: one will be closed, one stays open.
	fKeep := Finding{ID: "keep", Title: "Keep", Body: "Keep body"}
	t1, b1 := mustRender(t, fKeep)
	gh.seedIssue(fakeIssue{Title: t1, Body: b1, Labels: []string{managed}})

	fClose := Finding{ID: "close-me", Title: "Close", Body: "Close body"}
	t2, b2 := mustRender(t, fClose)
	closeNum := gh.seedIssue(fakeIssue{Title: t2, Body: b2, Labels: []string{managed}})

	// MaxOpenIssues is 2. Closing close-me frees 1 slot, so new-1 is created and new-2 is capped.
	res, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:         "tok-1",
		Repo:          "o/r",
		Identity:      "auditor",
		Path:          "pkg/a",
		MaxOpenIssues: 2,
	}, []Finding{
		fKeep,
		{ID: "new-1", Title: "New 1", Body: "Body 1"},
		{ID: "new-2", Title: "New 2", Body: "Body 2"},
	})
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Closed != 1 || res.Created != 1 || res.Capped != 1 || res.Updated != 0 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if gh.issues[closeNum].State != "closed" {
		t.Fatalf("expected issue #%d to be closed", closeNum)
	}
	if len(res.Open) != 2 {
		t.Fatalf("len(res.Open) = %d, want 2", len(res.Open))
	}
}

func TestReconcileIgnoresPRsAndNonFindingIssues(t *testing.T) {
	gh := newFakeGitHub(t, "o/r", "tok-1")
	r := gh.reconciler()

	managed := ManagedLabel("auditor", "pkg/a")
	f := Finding{ID: "pr-finding", Title: "PR", Body: "PR body"}
	prTitle, prBody := mustRender(t, f)

	// PR carrying the managed label and even a finding comment -> must be dropped.
	prNum := gh.seedIssue(fakeIssue{
		Title:  prTitle,
		Body:   prBody,
		Labels: []string{managed},
		IsPR:   true,
	})
	// Regular issue with managed label but no embedded finding -> must be ignored.
	manualNum := gh.seedIssue(fakeIssue{
		Title:  "Manual issue",
		Body:   "Created by a human, no finding comment.",
		Labels: []string{managed},
	})

	res, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:    "tok-1",
		Repo:     "o/r",
		Identity: "auditor",
		Path:     "pkg/a",
	}, nil)
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Closed != 0 || len(res.Open) != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if gh.writeCalls != 0 {
		t.Fatalf("writeCalls = %d, want 0", gh.writeCalls)
	}
	if gh.issues[prNum].State != "open" || gh.issues[manualNum].State != "open" {
		t.Fatalf("PR or manual issue was closed")
	}
}

func TestReconcilePagination(t *testing.T) {
	gh := newFakeGitHub(t, "o/r", "tok-1")
	r := gh.reconciler()

	managed := ManagedLabel("auditor", "pkg/a")
	// Seed 105 items (100 on page 1 including 5 PRs, 5 on page 2) so ListOpenIssues
	// must fetch page 2 even though page 1 yields fewer than 100 non-PR issues.
	var latest []Finding
	for i := range 100 {
		f := Finding{
			ID:    fmt.Sprintf("finding-%03d", i),
			Title: fmt.Sprintf("Finding %d", i),
			Body:  fmt.Sprintf("Body %d", i),
		}
		title, body := mustRender(t, f)
		gh.seedIssue(fakeIssue{Title: title, Body: body, Labels: []string{managed}})
		latest = append(latest, f)
	}
	for i := range 5 {
		gh.seedIssue(fakeIssue{
			Title:  fmt.Sprintf("PR %d", i),
			Body:   "PR body",
			Labels: []string{managed},
			IsPR:   true,
		})
	}

	// ListOpen should see all 100 findings across 2 pages.
	open, err := r.ListOpen(context.Background(), "tok-1", "o/r", "auditor", "pkg/a")
	if err != nil {
		t.Fatalf("ListOpen() err = %v", err)
	}
	if len(open) != 100 {
		t.Fatalf("len(open) = %d, want 100", len(open))
	}

	// Reconcile with the same 100 findings should be a complete no-op (no writes).
	res, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:    "tok-1",
		Repo:     "o/r",
		Identity: "auditor",
		Path:     "pkg/a",
	}, latest)
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Created != 0 || res.Updated != 0 || res.Closed != 0 || len(res.Open) != 100 {
		t.Fatalf("unexpected result: created=%d updated=%d closed=%d open=%d",
			res.Created, res.Updated, res.Closed, len(res.Open))
	}
	if gh.writeCalls != 0 {
		t.Fatalf("writeCalls = %d, want 0", gh.writeCalls)
	}
}

func TestEnsureLabel422(t *testing.T) {
	newClient := func(postBody string) *GitHub {
		return &GitHub{
			Client: &github.Client{
				APIURL: "https://api.github.test",
				HTTPClient: &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						rec := httptest.NewRecorder()
						switch {
						case r.Method == http.MethodGet && strings.HasPrefix(r.URL.EscapedPath(), "/repos/o/r/labels/"):
							http.Error(rec, `{"message":"Not Found"}`, http.StatusNotFound)
						case r.Method == http.MethodPost && r.URL.EscapedPath() == "/repos/o/r/labels":
							http.Error(rec, postBody, http.StatusUnprocessableEntity)
						default:
							http.Error(rec, "unexpected request", http.StatusInternalServerError)
						}
						return rec.Result(), nil
					}),
				},
			},
		}
	}

	t.Run("already_exists is not an error", func(t *testing.T) {
		gh := newClient(`{"message":"Validation Failed","errors":[{"resource":"Label","code":"already_exists","field":"name"}]}`)
		if err := gh.EnsureLabel(context.Background(), "tok", "o/r", "hl:auditor:pkg/a", managedLabelColor, managedLabelDesc); err != nil {
			t.Fatalf("EnsureLabel() err = %v, want nil", err)
		}
	})

	t.Run("other 422 returns error", func(t *testing.T) {
		gh := newClient(`{"message":"Validation Failed","errors":[{"resource":"Label","code":"invalid","field":"color"}]}`)
		err := gh.EnsureLabel(context.Background(), "tok", "o/r", "hl:auditor:pkg/a", "not-a-color", managedLabelDesc)
		if err == nil {
			t.Fatal("EnsureLabel() err = nil, want error")
		}
		var statusErr *github.StatusError
		if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("EnsureLabel() err = %v, want *github.StatusError with status 422", err)
		}
	})
}
