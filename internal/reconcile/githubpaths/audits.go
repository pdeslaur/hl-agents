package githubpaths

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// defaultMaxOpenIssues is the cap on open managed issues per audited path when an agent omits issues.maxOpenIssues.
const defaultMaxOpenIssues = 5

// Audits makes the Sources of all agents, and what their runs do with the findings. Share one, because it holds the
// only Store of each agent.
type Audits struct {
	// StateDir is the fleet's state directory. Without it, audits aren't remembered.
	StateDir string
	// Auth mints the issuesIdentity tokens. They never leave the host.
	Auth   githubauth.Minter
	Client *github.Client
	// ToolBinary serves the findings tool in the microVM.
	ToolBinary string
	// Now is time.Now when nil.
	Now func() time.Time

	mu     sync.Mutex
	stores map[string]*Store
}

// PathsFile returns the state file keeping agent's last completed path audits.
func PathsFile(stateDir, agent string) string {
	return filepath.Join(stateDir, "paths", agent+".json")
}

// FindingsRoot returns the folder that holds each run's findings folder.
func FindingsRoot(stateDir string) string {
	return filepath.Join(stateDir, "findings")
}

// Source returns the Source for an agent with a githubPaths trigger.
func (a *Audits) Source(agentName string, agent fleet.Agent) (*Source, error) {
	st, err := a.store(agentName)
	if err != nil {
		return nil, fmt.Errorf("open path state: %w", err)
	}
	src := &Source{Paths: agent.Trigger.GitHubPaths.Paths, Client: a.Client}
	if st != nil {
		src.Lookup = st.Get
	}
	src.hooks = func(ctx context.Context, repo string, work *Work) (reconcile.Hooks, error) {
		run := &audit{audits: a, agentName: agentName, agent: agent, repo: repo, work: *work}
		if agent.IssuesIdentity != "" {
			prior, err := run.listPrior(ctx)
			if err != nil {
				return nil, fmt.Errorf("list open findings: %w", err)
			}
			work.Prior, run.work.Prior = prior, prior
		}
		return run, nil
	}
	return src, nil
}

// Restore returns the Hooks of the audit in state, which its State was saved to, or nil when state has none.
func (a *Audits) Restore(agentName string, agent fleet.Agent, repo string, state json.RawMessage) (reconcile.Hooks, error) {
	var saved auditState
	if err := json.Unmarshal(state, &saved); err != nil {
		return nil, err
	}
	if saved.Work == nil {
		return nil, nil
	}
	return &audit{audits: a, agentName: agentName, agent: agent, repo: repo, work: *saved.Work, dir: saved.FindingsDir}, nil
}

// store returns agent's Store, opening it lazily under StateDir, or (nil, nil) without a StateDir.
func (a *Audits) store(agent string) (*Store, error) {
	if a.StateDir == "" {
		return nil, nil
	}
	if agent == "" || agent == "." || agent == ".." || strings.ContainsAny(agent, "/\\") {
		return nil, fmt.Errorf("invalid agent name %q for path state", agent)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if st, ok := a.stores[agent]; ok {
		return st, nil
	}
	st, err := OpenStore(PathsFile(a.StateDir, agent))
	if err != nil {
		return nil, err
	}
	if a.stores == nil {
		a.stores = map[string]*Store{}
	}
	a.stores[agent] = st
	return st, nil
}

// audit is the reconcile.Hooks of one run.
type audit struct {
	audits    *Audits
	agentName string
	agent     fleet.Agent
	repo      string
	work      Work
	// dir is the run's findings folder, empty until Before and without an issuesIdentity.
	dir string
}

type auditState struct {
	Work        *Work  `json:"pathWork,omitempty"`
	FindingsDir string `json:"findingsDir,omitempty"`
}

func (a *audit) State() any {
	work := a.work
	work.Prior = nil
	return auditState{Work: &work, FindingsDir: a.dir}
}

// Before gives the run the findings tool and its folder, with prior.json in it, when the agent has an issuesIdentity.
func (a *audit) Before(context.Context) (reconcile.Extras, error) {
	if a.agent.IssuesIdentity == "" {
		return reconcile.Extras{}, nil
	}
	dir, err := a.openFindings()
	if err != nil {
		return reconcile.Extras{}, fmt.Errorf("create findings folder: %w", err)
	}
	a.dir = dir
	return reconcile.Extras{
		Folders: []reconcile.Folder{{Name: "findings folder", HostPath: dir, GuestPath: reportfindings.GuestDir}},
		Tools:   []tool.Tool{reportfindings.Tool},
	}, nil
}

func (a *audit) openFindings() (string, error) {
	if err := a.checkReady(); err != nil {
		return "", err
	}
	root := FindingsRoot(a.audits.StateDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(root, RunLabel(a.work.Path)+"-")
	if err != nil {
		return "", err
	}
	if err := WritePriorFindings(dir, a.work.Prior); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// After files the findings of a run that succeeded, then records the audit. A path whose findings weren't filed is
// audited again.
func (a *audit) After(ctx context.Context, end reconcile.End) {
	if end.Result != reconcile.Succeeded {
		return
	}
	log := clog.FromContext(ctx).With("agent", a.agentName, "repo", a.repo, "path", a.work.Path)
	if a.dir != "" {
		if err := a.fileFindings(ctx, end.GuestToken); err != nil {
			log.Warn("reconcile audit findings failed; not recording tree SHA", "err", err)
			return
		}
	}
	st, err := a.audits.store(a.agentName)
	if err != nil {
		log.Warn("open path audit state failed", "err", err)
		return
	}
	if st == nil {
		return
	}
	now := time.Now
	if a.audits.Now != nil {
		now = a.audits.Now
	}
	if err := st.Record(a.repo, a.work.Path, a.work.TreeSHA, a.work.Commit, now().UTC()); err != nil {
		log.Warn("record path audit failed", "err", err)
	}
}

func (a *audit) checkReady() error {
	if err := a.agent.CheckIssuesIdentity(); err != nil {
		return fmt.Errorf("agent %q: %w", a.agentName, err)
	}
	if a.audits.Auth == nil {
		return fmt.Errorf("agent %q sets issuesIdentity %q but SPIRE GitHub auth is not configured", a.agentName, a.agent.IssuesIdentity)
	}
	if a.audits.StateDir == "" {
		return fmt.Errorf("agent %q sets issuesIdentity %q but the fleet has no state directory", a.agentName, a.agent.IssuesIdentity)
	}
	if a.audits.ToolBinary == "" {
		return fmt.Errorf("agent %q sets issuesIdentity %q but hl-agentd can't find its own binary, which serves the %s tool", a.agentName, a.agent.IssuesIdentity, reportfindings.Name)
	}
	return nil
}

func (a *audit) issuesToken(ctx context.Context) (string, error) {
	tok, err := a.audits.Auth.Token(ctx, a.repo, a.agent.IssuesIdentity)
	if err != nil {
		return "", fmt.Errorf("mint issuesIdentity token: %w", err)
	}
	return tok, nil
}

func (a *audit) listPrior(ctx context.Context) ([]reportfindings.Finding, error) {
	if err := a.checkReady(); err != nil {
		return nil, err
	}
	tok, err := a.issuesToken(ctx)
	if err != nil {
		return nil, err
	}
	open, err := (&FindingsReconciler{API: a.audits.Client}).ListOpen(ctx, tok, a.repo, a.agentName, a.work.Path)
	if err != nil {
		return nil, err
	}
	prior := make([]reportfindings.Finding, 0, len(open))
	for _, of := range open {
		prior = append(prior, of.Finding)
	}
	return prior, nil
}

func (a *audit) fileFindings(ctx context.Context, guestToken string) error {
	latest, err := reportfindings.ReadJSON(a.dir)
	if err != nil {
		return err
	}
	if latest == nil {
		return errors.New("the agent reported no list of findings, not even an empty one")
	}
	for _, f := range latest {
		for _, text := range []string{f.Title, f.Body, f.Path} {
			if untrusted.HasGuestToken(text, guestToken) {
				return errors.New("findings contain the run's GitHub token")
			}
		}
	}

	tok, err := a.issuesToken(ctx)
	if err != nil {
		return err
	}
	opts := ReconcileOptions{
		Token:         tok,
		Repo:          a.repo,
		Identity:      a.agentName,
		Path:          a.work.Path,
		MaxOpenIssues: defaultMaxOpenIssues,
	}
	if issues := a.agent.Issues; issues != nil {
		opts.Labels = issues.Labels
		if issues.MaxOpenIssues > 0 {
			opts.MaxOpenIssues = issues.MaxOpenIssues
		}
	}
	res, err := (&FindingsReconciler{API: a.audits.Client}).Reconcile(ctx, opts, latest)
	if err != nil {
		return err
	}
	clog.FromContext(ctx).Info("reconciled audit findings",
		"agent", a.agentName, "repo", a.repo, "path", a.work.Path,
		"created", res.Created, "updated", res.Updated, "closed", res.Closed,
		"skipped", res.Skipped, "capped", res.Capped)
	return nil
}
