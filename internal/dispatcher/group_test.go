package dispatcher

import (
	"context"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

type oneItem reconcile.WorkItem

func (i oneItem) Next(context.Context, []string, reconcile.TokenFunc, reconcile.SkipFunc) (*reconcile.WorkItem, error) {
	item := reconcile.WorkItem(i)
	return &item, nil
}

func TestReconcileGroupsRuns(t *testing.T) {
	pr := func(branch string) oneItem {
		return oneItem{Label: "pr-156", Branch: branch, PR: &reconcile.PullRequest{Number: 156, Title: "Retry", HeadRef: branch}}
	}
	other := runner.Group{Key: "example/app PR #156", Name: "app PR #156", Title: "Retry", Tab: "dev"}
	for _, tt := range []struct {
		name string
		item oneItem
		want runner.Group
	}{
		{"issue", oneItem{Label: "issue-118", Issue: &reconcile.Issue{Number: 118, Title: "Fix login"}},
			runner.Group{Key: "example/app #118", Name: "app #118", Title: "Fix login", Tab: "dev"}},
		{"pull request of an issue", pr("agent/issue-118"),
			runner.Group{Key: "example/app #118", Name: "app #118", Title: "Retry", TitleIsFallback: true, Tab: "dev"}},
		{"other pull request", pr("fix-login"), other},
		{"pull request from a branch like an issue's", pr("agent/issue-118-retry-2"), other},
		{"path audit", oneItem{Label: "path-internal", Data: &githubpaths.Work{Path: "internal"}},
			runner.Group{Key: "example/app audits", Name: "app audits", Tab: "dev"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			agent := testAgent()
			agent.Prompt = "Work"
			agent.Trigger = &fleet.Trigger{}
			s := newTestServer(t, t.TempDir(), "dev", agent)
			tt.item.Repo = "example/app"
			s.SourceFor = func(*fleet.Trigger) (reconcile.Source, error) { return tt.item, nil }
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
