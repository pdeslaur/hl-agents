package githubreviews

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportreview"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// retryInterval is how long After waits before it tries again to end a check.
const retryInterval = 5 * time.Second

// Reviews makes the Sources of all agents, and the checks of their runs. Share one, because it holds the only store of
// unpublished results.
type Reviews struct {
	// StateDir is the fleet's state directory. Reviews need one.
	StateDir string
	// Auth mints the tokens that write the checks. They never leave the host.
	Auth   githubauth.Minter
	Client *github.Client
	// ToolBinary serves the review tool in the microVM.
	ToolBinary string
	// CheckApp is as in Source.
	CheckApp string
	// Now is time.Now when nil.
	Now func() time.Time

	mu    sync.Mutex
	store *unpublishedStore
	// publishing keeps two agents from publishing the same result, which would add its annotations twice.
	publishing sync.Mutex
}

// ReviewsRoot returns the folder that holds each run's review folder.
func ReviewsRoot(stateDir string) string {
	return filepath.Join(stateDir, "reviews")
}

// Source returns the Source for an agent with a githubReviews reconciler. It fails when the agent's reviews could not be
// reported or published.
func (rs *Reviews) Source(agentName string, agent fleet.Agent) (*Source, error) {
	if err := agent.CheckChecksIdentity(); err != nil {
		return nil, fmt.Errorf("agent %q: %w", agentName, err)
	}
	if rs.Auth == nil {
		return nil, fmt.Errorf("agent %q sets checksIdentity %q but SPIRE GitHub auth is not configured", agentName, agent.ChecksIdentity)
	}
	if rs.StateDir == "" {
		return nil, fmt.Errorf("agent %q sets checksIdentity %q but the fleet has no state directory", agentName, agent.ChecksIdentity)
	}
	if rs.ToolBinary == "" {
		return nil, fmt.Errorf("agent %q has a githubReviews reconciler but hl-agentd can't find its own binary, which serves the %s tool", agentName, reportreview.Name)
	}
	store, err := rs.unpublished()
	if err != nil {
		return nil, err
	}
	t := agent.Reconciler.GitHubReviews
	checkName := cmp.Or(t.CheckName, "hl-agents/"+agentName)
	return &Source{
		Selector: reconcile.PRSelector{
			BranchPrefix:  t.BranchPrefix,
			Label:         t.Label,
			ExcludeLabels: t.ExcludeLabels,
			Authors:       t.Authors,
			SkipAssigned:  t.SkipAssigned == nil || *t.SkipAssigned,
		},
		Paths:     t.Paths,
		CheckName: checkName,
		CheckApp:  rs.CheckApp,
		Client:    rs.Client,
		hooks: func(repo string, pr *reconcile.PullRequest) reconcile.Hooks {
			return &review{reviews: rs, repo: repo, saved: savedReview{
				Identity:  agent.ChecksIdentity,
				CheckName: checkName,
				Commit:    pr.HeadSHA,
				PR:        pr.Number,
			}}
		},
		unpublished: func(repo, commit string) bool { return store.has(repo, commit, checkName) },
		publish:     func(ctx context.Context) { rs.publishAll(ctx, store) },
		publishSkipped: func(ctx context.Context, repo, commit string, output github.CheckOutput) error {
			r := &review{reviews: rs, repo: repo, saved: savedReview{Identity: agent.ChecksIdentity}}
			token, err := r.token(ctx)
			if err != nil {
				return err
			}
			_, err = Publish(ctx, rs.Client, PublishOptions{
				Token:   token,
				Repo:    repo,
				Name:    checkName,
				HeadSHA: commit,
				Check:   Check{Conclusion: ConclusionSkipped, Output: output},
				Now:     rs.Now,
			})
			return err
		},
	}, nil
}

// unpublished returns the store of unpublished results, and opens it on first use.
func (rs *Reviews) unpublished() (*unpublishedStore, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.store == nil {
		store, err := openUnpublished(unpublishedFile(rs.StateDir))
		if err != nil {
			return nil, err
		}
		rs.store = store
	}
	return rs.store, nil
}

// publishAll publishes the results in store of every agent, because an agent can be gone from the config. It keeps
// those that it can't publish yet.
func (rs *Reviews) publishAll(ctx context.Context, store *unpublishedStore) {
	rs.publishing.Lock()
	defer rs.publishing.Unlock()
	for _, res := range store.list() {
		r := &review{reviews: rs, repo: res.Repo, saved: res.Review}
		log := r.log(ctx)
		err := r.endCheck(ctx, func(string) Check { return res.Check })
		switch {
		case errors.Is(err, github.ErrNotFound):
			log.Warn("review check is gone, dropping its result", "err", err)
		case err != nil:
			log.Warn("review still can't be published, trying again later", "err", err)
			continue
		default:
			log.Info("ended review check after its run")
		}
		if err := store.remove(res); err != nil {
			log.Warn("forget published review failed", "err", err)
		}
	}
}

// Restore returns the Hooks of the review in state, which its State was saved to, or nil when state has none.
func (rs *Reviews) Restore(repo string, state json.RawMessage) (reconcile.Hooks, error) {
	var saved reviewState
	if err := json.Unmarshal(state, &saved); err != nil {
		return nil, err
	}
	if saved.Review == nil {
		return nil, nil
	}
	return &review{reviews: rs, repo: repo, saved: *saved.Review, mayHaveCheck: true}, nil
}

// review is the reconcile.Hooks of one run.
type review struct {
	reviews *Reviews
	repo    string
	saved   savedReview
	// mayHaveCheck is set when the run can have a check even if CheckID is zero.
	mayHaveCheck bool
}

type reviewState struct {
	Review *savedReview `json:"review,omitempty"`
}

// savedReview has all it takes to end the check, because the agent can be gone from the config after a restart.
type savedReview struct {
	Identity  string `json:"identity"`
	CheckName string `json:"checkName"`
	// CheckID is zero until the check is started.
	CheckID int64  `json:"checkId,omitempty"`
	Commit  string `json:"commit"`
	PR      int    `json:"pr"`
	// Dir is the run's review folder, empty until Before.
	Dir string `json:"dir,omitempty"`
}

func (r *review) State() any {
	saved := r.saved
	return reviewState{Review: &saved}
}

// Before creates the review folder, then starts the check.
func (r *review) Before(ctx context.Context) (reconcile.Extras, error) {
	dir, err := r.openDir()
	if err != nil {
		return reconcile.Extras{}, fmt.Errorf("create review folder: %w", err)
	}
	if err := r.startCheck(ctx); err != nil {
		_ = os.RemoveAll(dir)
		return reconcile.Extras{}, fmt.Errorf("start review check: %w", err)
	}
	r.saved.Dir = dir
	return reconcile.Extras{
		Folders: []reconcile.Folder{{Name: "review folder", HostPath: dir, GuestPath: reportreview.GuestDir}},
		Tools:   []tool.Tool{reportreview.Tool},
	}, nil
}

func (r *review) openDir() (string, error) {
	root := ReviewsRoot(r.reviews.StateDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, runLabel(r.saved.PR, r.saved.Commit)+"-")
}

// startCheck takes over the check that an earlier run left in progress, or creates one.
func (r *review) startCheck(ctx context.Context) error {
	token, err := r.token(ctx)
	if err != nil {
		return err
	}
	check, err := r.findCheck(ctx, token)
	if err != nil {
		return err
	}
	if check == nil {
		// GitHub can create the check and still answer with an error.
		r.mayHaveCheck = true
		created, err := r.reviews.Client.CreateCheckRun(ctx, token, r.repo, r.saved.Commit, github.CheckRunRequest{
			Name:   r.saved.CheckName,
			Status: StatusInProgress,
		})
		if err != nil {
			return err
		}
		check = &created
	}
	r.saved.CheckID = check.ID
	// Source takes another app's check for CI, so it would review the commit again and again. After ends this one.
	if app := cmp.Or(r.reviews.CheckApp, DefaultCheckApp); check.App != app {
		return fmt.Errorf("the token of %q writes checks as the GitHub App %q, but reviews need %q", r.saved.Identity, check.App, app)
	}
	return nil
}

func (r *review) token(ctx context.Context) (string, error) {
	if r.reviews.Auth == nil {
		return "", errors.New("SPIRE GitHub auth is not configured")
	}
	token, err := r.reviews.Auth.Token(ctx, githubauth.TokenRequest{Repo: r.repo, Identity: r.saved.Identity})
	if err != nil {
		return "", fmt.Errorf("mint token of %q: %w", r.saved.Identity, err)
	}
	return token, nil
}

// findCheck returns the run's check. While its ID isn't known, that's the one in progress with its name, or nil.
func (r *review) findCheck(ctx context.Context, token string) (*github.CheckRun, error) {
	checks, err := r.reviews.Client.ListCheckRuns(ctx, token, r.repo, r.saved.Commit)
	if err != nil {
		return nil, err
	}
	app := cmp.Or(r.reviews.CheckApp, DefaultCheckApp)
	for _, check := range checks {
		if r.saved.CheckID != 0 {
			if check.ID == r.saved.CheckID {
				return &check, nil
			}
		} else if check.App == app && check.Name == r.saved.CheckName && check.Status == StatusInProgress {
			return &check, nil
		}
	}
	if r.saved.CheckID != 0 {
		return nil, fmt.Errorf("commit %s has no check run %d: %w", r.saved.Commit, r.saved.CheckID, github.ErrNotFound)
	}
	return nil, nil
}

func (r *review) log(ctx context.Context) *clog.Logger {
	return clog.FromContext(ctx).With("repo", r.repo, "pr", r.saved.PR, "commit", r.saved.Commit, "check", r.saved.CheckName)
}

// After ends the check that Before started, and tries again until ctx is done. Then it saves the result for a later
// poll.
func (r *review) After(ctx context.Context, end reconcile.End) {
	if r.saved.CheckID == 0 && !r.mayHaveCheck {
		return
	}
	log := r.log(ctx)
	store, err := r.reviews.unpublished()
	if err != nil {
		log.Error("open unpublished reviews failed", "err", err)
	} else if store.has(r.repo, r.saved.Commit, r.saved.CheckName) {
		// An earlier call saved the result. This one can have less to go by.
		return
	}
	var check *Check
	result := func(token string) Check {
		if check == nil {
			check = new(r.result(ctx, token, end))
		}
		return *check
	}
	for {
		err := r.endCheck(ctx, result)
		if err == nil {
			return
		}
		log.Warn("end review check failed", "err", err)
		select {
		case <-ctx.Done():
			if store == nil {
				log.Error("review check is still in progress, giving up")
				return
			}
			saved := r.saved
			saved.Dir = ""
			if err := store.add(unpublishedResult{Repo: r.repo, Review: saved, Check: result("")}); err != nil {
				log.Error("review check is still in progress, giving up", "err", err)
				return
			}
			log.Warn("review check is still in progress, trying again later")
			return
		case <-time.After(retryInterval):
		}
	}
}

// endCheck leaves a completed check alone: it has the result of an earlier call. It calls result with its token.
func (r *review) endCheck(ctx context.Context, result func(token string) Check) error {
	token, err := r.token(ctx)
	if err != nil {
		return err
	}
	check, err := r.findCheck(ctx, token)
	if err != nil || check == nil || check.Status == StatusCompleted {
		return err
	}
	_, err = Publish(ctx, r.reviews.Client, PublishOptions{
		Token:      token,
		Repo:       r.repo,
		Name:       r.saved.CheckName,
		CheckRunID: check.ID,
		Check:      result(token),
		Now:        r.reviews.Now,
	})
	return err
}

func (r *review) result(ctx context.Context, token string, end reconcile.End) Check {
	if end.Result != reconcile.Succeeded {
		return unfinishedCheck(end)
	}
	res, readErr := reportreview.ReadFile(r.saved.Dir, end.GuestToken)
	var changed ChangedLines
	if res != nil && len(res.Findings) > 0 {
		var err error
		if changed, err = ListChangedLines(ctx, r.reviews.Client, token, r.repo, r.saved.PR); err != nil {
			clog.FromContext(ctx).Warn("publishing review without annotations", "repo", r.repo, "pr", r.saved.PR, "err", err)
		}
	}
	return BuildCheck(res, readErr, changed)
}

// unfinishedCheck returns the check of a run that didn't succeed.
func unfinishedCheck(end reconcile.End) Check {
	var reason string
	switch {
	case end.Result == reconcile.NotStarted:
		reason = "The review agent never started."
	case end.TimedOut:
		reason = "The review agent ran out of time."
	case end.ExitCode != 0:
		reason = fmt.Sprintf("The review agent failed with exit code %d.", end.ExitCode)
	default:
		reason = "The review was interrupted."
	}
	return Check{
		Conclusion: ConclusionNeutral,
		Output:     github.CheckOutput{Title: "Review did not finish", Summary: reason},
	}
}
