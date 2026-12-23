package githubpaths

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
)

func newReconciler(gh *githubtest.GitHub) *FindingsReconciler {
	return &FindingsReconciler{API: &github.Client{APIURL: "https://api.github.test", HTTPClient: gh.HTTPClient()}}
}

func mustRender(t *testing.T, f reportfindings.Finding) (string, string) {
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
	gh := githubtest.New(t, "o/r", "tok-1")
	r := newReconciler(gh)

	managed := ManagedLabel("auditor", "internal/findings")
	latest := []reportfindings.Finding{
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
	if !gh.HasLabel(managed) {
		t.Fatalf("managed label %q was not created", managed)
	}

	// Verify created issues have ONLY config labels + managed label (no default needs-human).
	for _, iss := range gh.Issues() {
		num := iss.Number
		wantLabels := []string{"audit", managed}
		if !slices.Equal(iss.Labels, wantLabels) {
			t.Errorf("issue #%d labels = %v, want %v", num, iss.Labels, wantLabels)
		}
		decoded, ok, err := DecodeFinding(iss.Body)
		if err != nil || !ok {
			t.Errorf("issue #%d body missing finding JSON: ok=%v err=%v", num, ok, err)
		}
		if decoded.ID != "f-one" && decoded.ID != "f-two" {
			t.Errorf("issue #%d decoded unexpected ID %q", num, decoded.ID)
		}
	}
}

func TestReconcileNoDefaultNeedsHuman(t *testing.T) {
	gh := githubtest.New(t, "o/r", "tok-1")
	r := newReconciler(gh)

	managed := ManagedLabel("auditor", "pkg/a")
	_, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:    "tok-1",
		Repo:     "o/r",
		Identity: "auditor",
		Path:     "pkg/a",
		// No config labels set.
	}, []reportfindings.Finding{{ID: "only-managed", Title: "Title", Body: "Body"}})
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	iss := gh.Issue(1)
	wantLabels := []string{managed}
	if !slices.Equal(iss.Labels, wantLabels) {
		t.Fatalf("labels = %v, want %v (must not add default needs-human)", iss.Labels, wantLabels)
	}
}

func TestReconcileUnchangedIsNoOp(t *testing.T) {
	gh := githubtest.New(t, "o/r", "tok-1")
	r := newReconciler(gh)

	managed := ManagedLabel("auditor", "pkg/a")
	f := reportfindings.Finding{ID: "same-id", Title: "Unchanged title", Body: "Line 1\nLine 2"}
	title, body := mustRender(t, f)
	// Seed with CRLF to verify newline normalization does not cause false updates.
	gh.AddIssue(githubtest.Issue{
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
	}, []reportfindings.Finding{f})
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Created != 0 || res.Updated != 0 || res.Closed != 0 {
		t.Fatalf("unexpected actions on unchanged finding: %+v", res)
	}
	if writes := gh.Writes(); len(writes) != 0 {
		t.Fatalf("writes = %+v, want none", writes)
	}
	if len(res.Open) != 1 || res.Open[0].Finding.ID != "same-id" {
		t.Fatalf("res.Open = %+v, want [same-id]", res.Open)
	}
}

func TestReconcileUpdatePreservesPersonLabels(t *testing.T) {
	gh := githubtest.New(t, "o/r", "tok-1")
	r := newReconciler(gh)

	managed := ManagedLabel("auditor", "pkg/a")
	oldFinding := reportfindings.Finding{ID: "upd-id", Title: "Old title", Body: "Old body"}
	oldTitle, oldBody := mustRender(t, oldFinding)

	num := gh.AddIssue(githubtest.Issue{
		Title:  oldTitle,
		Body:   oldBody,
		Labels: []string{managed, "hl:auditor:stale-managed", "priority:p1", "triaged"},
	})

	newFinding := reportfindings.Finding{ID: "upd-id", Title: "New title", Body: "Updated body"}
	res, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:    "tok-1",
		Repo:     "o/r",
		Identity: "auditor",
		Path:     "pkg/a",
		Labels:   []string{"audit"},
	}, []reportfindings.Finding{newFinding})
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Updated != 1 || res.Created != 0 || res.Closed != 0 {
		t.Fatalf("unexpected counts: %+v", res)
	}

	iss := gh.Issue(num)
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
	gh := githubtest.New(t, "o/r", "tok-1")
	r := newReconciler(gh)

	managed := ManagedLabel("auditor", "pkg/a")
	f := reportfindings.Finding{ID: "fixed-id", Title: "Fixed issue", Body: "Was broken."}
	title, body := mustRender(t, f)
	num := gh.AddIssue(githubtest.Issue{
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
	iss := gh.Issue(num)
	if iss.State != "closed" {
		t.Fatalf("issue state = %q, want closed", iss.State)
	}
	if len(gh.Comments(num)) != 1 || gh.Comments(num)[0].Body == "" {
		t.Fatalf("expected closing comment, got %v", gh.Comments(num))
	}
}

func TestReconcileSkipLabel(t *testing.T) {
	gh := githubtest.New(t, "o/r", "tok-1")
	r := newReconciler(gh)

	managed := ManagedLabel("auditor", "pkg/a")
	skip := SkipLabel("auditor")

	// 1. Skipped issue whose finding changed -> must NOT update.
	fChanged := reportfindings.Finding{ID: "skip-changed", Title: "Old", Body: "Old body"}
	t1, b1 := mustRender(t, fChanged)
	num1 := gh.AddIssue(githubtest.Issue{
		Title:  t1,
		Body:   b1,
		Labels: []string{managed, skip},
	})

	// 2. Skipped issue whose finding disappeared -> must NOT close.
	fGone := reportfindings.Finding{ID: "skip-gone", Title: "Gone", Body: "Gone body"}
	t2, b2 := mustRender(t, fGone)
	num2 := gh.AddIssue(githubtest.Issue{
		Title:  t2,
		Body:   b2,
		Labels: []string{managed, skip},
	})

	// 3. Issue with config label "needs-human" (NOT skip:<identity>) -> MUST update.
	fConfigLabel := reportfindings.Finding{ID: "needs-human-ok", Title: "Before", Body: "Before"}
	t3, b3 := mustRender(t, fConfigLabel)
	num3 := gh.AddIssue(githubtest.Issue{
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
	}, []reportfindings.Finding{
		{ID: "skip-changed", Title: "New", Body: "New body"},
		{ID: "needs-human-ok", Title: "After", Body: "After"},
	})
	if err != nil {
		t.Fatalf("Reconcile() err = %v", err)
	}
	if res.Skipped != 2 || res.Updated != 1 || res.Closed != 0 || res.Created != 0 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if gh.Issue(num1).Title != "Old" {
		t.Errorf("skipped issue #%d was updated", num1)
	}
	if gh.Issue(num2).State != "open" || len(gh.Comments(num2)) != 0 {
		t.Errorf("skipped issue #%d was closed or commented", num2)
	}
	if gh.Issue(num3).Title != "After" {
		t.Errorf("issue #%d with config label needs-human was not updated", num3)
	}
	if len(res.Open) != 3 {
		t.Fatalf("len(res.Open) = %d, want 3", len(res.Open))
	}
}

func TestReconcileMaxOpenIssuesClosesBeforeCreates(t *testing.T) {
	gh := githubtest.New(t, "o/r", "tok-1")
	r := newReconciler(gh)

	managed := ManagedLabel("auditor", "pkg/a")
	// Seed 2 open issues: one will be closed, one stays open.
	fKeep := reportfindings.Finding{ID: "keep", Title: "Keep", Body: "Keep body"}
	t1, b1 := mustRender(t, fKeep)
	gh.AddIssue(githubtest.Issue{Title: t1, Body: b1, Labels: []string{managed}})

	fClose := reportfindings.Finding{ID: "close-me", Title: "Close", Body: "Close body"}
	t2, b2 := mustRender(t, fClose)
	closeNum := gh.AddIssue(githubtest.Issue{Title: t2, Body: b2, Labels: []string{managed}})

	// MaxOpenIssues is 2. Closing close-me frees 1 slot, so new-1 is created and new-2 is capped.
	res, err := r.Reconcile(context.Background(), ReconcileOptions{
		Token:         "tok-1",
		Repo:          "o/r",
		Identity:      "auditor",
		Path:          "pkg/a",
		MaxOpenIssues: 2,
	}, []reportfindings.Finding{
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
	if gh.Issue(closeNum).State != "closed" {
		t.Fatalf("expected issue #%d to be closed", closeNum)
	}
	if len(res.Open) != 2 {
		t.Fatalf("len(res.Open) = %d, want 2", len(res.Open))
	}
}

func TestReconcileIgnoresPRsAndNonFindingIssues(t *testing.T) {
	gh := githubtest.New(t, "o/r", "tok-1")
	r := newReconciler(gh)

	managed := ManagedLabel("auditor", "pkg/a")
	f := reportfindings.Finding{ID: "pr-finding", Title: "PR", Body: "PR body"}
	prTitle, prBody := mustRender(t, f)

	// PR carrying the managed label and even a finding comment -> must be dropped.
	prNum := gh.AddIssue(githubtest.Issue{
		Title:         prTitle,
		Body:          prBody,
		Labels:        []string{managed},
		IsPullRequest: true,
	})
	// Regular issue with managed label but no embedded finding -> must be ignored.
	manualNum := gh.AddIssue(githubtest.Issue{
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
	if writes := gh.Writes(); len(writes) != 0 {
		t.Fatalf("writes = %+v, want none", writes)
	}
	if gh.Issue(prNum).State != "open" || gh.Issue(manualNum).State != "open" {
		t.Fatalf("PR or manual issue was closed")
	}
}

func TestReconcilePagination(t *testing.T) {
	gh := githubtest.New(t, "o/r", "tok-1")
	r := newReconciler(gh)

	managed := ManagedLabel("auditor", "pkg/a")
	// Seed 105 items (100 on page 1 including 5 PRs, 5 on page 2) so ListOpenIssues
	// must fetch page 2 even though page 1 yields fewer than 100 non-PR issues.
	var latest []reportfindings.Finding
	for i := range 100 {
		f := reportfindings.Finding{
			ID:    fmt.Sprintf("finding-%03d", i),
			Title: fmt.Sprintf("Finding %d", i),
			Body:  fmt.Sprintf("Body %d", i),
		}
		title, body := mustRender(t, f)
		gh.AddIssue(githubtest.Issue{Title: title, Body: body, Labels: []string{managed}})
		latest = append(latest, f)
	}
	for i := range 5 {
		gh.AddIssue(githubtest.Issue{
			Title:         fmt.Sprintf("PR %d", i),
			Body:          "PR body",
			Labels:        []string{managed},
			IsPullRequest: true,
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
	if writes := gh.Writes(); len(writes) != 0 {
		t.Fatalf("writes = %+v, want none", writes)
	}
}
