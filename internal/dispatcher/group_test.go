package dispatcher

import (
	"context"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type oneItem reconcile.WorkItem

func (i oneItem) Next(context.Context, []string, reconcile.TokenFunc, reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	item := reconcile.WorkItem(i)
	return &item, nil
}

func TestReconcileGroupsRunsByRepository(t *testing.T) {
	group := func(repo, tab string) runner.Group { return runner.Group{Key: repo, Name: "app", Tab: tab} }
	issue := &reconcile.Issue{Number: 118, Title: "Fix login"}
	for _, tt := range []struct {
		name string
		item oneItem
		want runner.Group
	}{
		{"issue", oneItem{Repo: "example/app", Label: "issue-118", Issue: issue}, group("example/app", "dev #118")},
		{"pull request of an issue", oneItem{Repo: "example/app", Label: "pr-156", PR: &reconcile.PullRequest{Number: 156, HeadRef: "agent/issue-118"}},
			group("example/app", "dev PR #156")},
		{"path audit", oneItem{Repo: "example/app", Label: "path-internal", Work: "internal/runner"}, group("example/app", "dev internal/runner")},
		{"repository of the same name", oneItem{Repo: "other/app", Label: "issue-118", Issue: issue}, group("other/app", "dev #118")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			agent := testAgent()
			agent.Prompt = "Work"
			agent.Repos = []string{tt.item.Repo}
			agent.Reconciler = &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{}}
			s := newTestServer(t, t.TempDir(), "dev", agent)
			s.SourceFor = func(*fleet.Reconciler) (reconcile.Source, error) { return tt.item, nil }
			if _, err := s.Reconcile(t.Context(), "dev", false); err != nil {
				t.Fatal(err)
			}
			req := s.Runner.(*fakeRunner).lastReq
			if req.Group == nil || *req.Group != tt.want {
				t.Errorf("group = %+v, want %+v", req.Group, tt.want)
			}
			if req.Label != tt.item.Label {
				t.Errorf("label = %q, want %q", req.Label, tt.item.Label)
			}
		})
	}
}

func TestRunStartedByHandIsNotGrouped(t *testing.T) {
	s := newTestServer(t, t.TempDir(), "dev", testAgent())
	if _, err := s.Dispatch(t.Context(), DispatchRequest{Agent: "dev", Label: "issue-118"}); err != nil {
		t.Fatal(err)
	}
	if g := s.Runner.(*fakeRunner).lastReq.Group; g != nil {
		t.Errorf("group = %+v, want none", g)
	}
}
