// Package dispatcher decides when agents run, starts and follows their runs, and serves the API of hl-agentd.
package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/discovery"
	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/keylock"
	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubreviews"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/transcript"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
	"github.com/pdeslaur/hl-agents/internal/workqueue"
	"github.com/pdeslaur/hl-agents/internal/worktree"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// maxWork is in bytes.
const maxWork = 200

// DispatchRequest is the JSON payload for POST /runs.
type DispatchRequest struct {
	Agent   string   `json:"agent"`
	Repo    string   `json:"repo,omitempty"`
	Label   string   `json:"label,omitempty"`
	WorkDir string   `json:"workDir,omitempty"`
	Command []string `json:"command,omitempty"`
	Async   bool     `json:"async,omitempty"`

	interactive *interactiveSession
	// prompt goes after the command, for runs that have one.
	prompt string
	// attemptKey counts the run against its work item's dailyAttempts.
	attemptKey string
	// group is the Rex session the run shares, nil when it gets its own.
	group *runner.Group
	work  string
	issue int
	hooks reconcile.Hooks
	// branch is the remote branch to check out when checkoutExisting is set.
	branch           string
	checkoutExisting bool
}

// RunRecord tracks the lifecycle and outcome of a dispatched microVM run.
type RunRecord struct {
	Label      string     `json:"label"`
	Agent      string     `json:"agent"`
	Repo       string     `json:"repo,omitempty"`
	Work       string     `json:"work,omitempty"` // such as #394, PR #401 or internal/runner
	Status     string     `json:"status"`         // running, succeeded, failed
	SessionID  string     `json:"sessionId,omitempty"`
	WindowID   string     `json:"windowId,omitempty"` // empty when the run has the session to itself
	BlockID    string     `json:"blockId,omitempty"`
	ExitCode   int        `json:"exitCode"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`

	// CLI is the program the run uses, empty for a run started before hl-agentd saved it.
	CLI string `json:"cli,omitempty"`
	// Model is the CLI's model when the run started, empty when it had none.
	Model string `json:"model,omitempty"`

	// TranscriptDir is the host folder holding the run's session transcripts.
	TranscriptDir string `json:"transcriptDir,omitempty"`
	// ContainerName also tags the run's terminal logs in the journal.
	ContainerName string `json:"containerName,omitempty"`
}

// AgentStatus is returned by GET /agents.
type AgentStatus struct {
	fleet.Agent
	// RateLimitUse has the use of each of the agent's rateLimits, in the same order.
	RateLimitUse []RateLimitUse `json:"rateLimitUse"`
	Running      bool           `json:"running"`
	// Paused is set while runs that hl-agentd starts on its own wait after a run failed before the agent started.
	Paused *Pause `json:"paused,omitempty"`
}

// RateLimitUse is one of an agent's rateLimits, with the runs that count toward it now.
type RateLimitUse struct {
	fleet.RateLimit
	Used int `json:"used"`
}

// ErrRateLimitReached is returned when one of an agent's rateLimits has no room for a run.
var ErrRateLimitReached = errors.New("rate limit reached")

// ReconcileRequest is the JSON payload for POST /reconcile.
type ReconcileRequest struct {
	Agent string `json:"agent"`
	Async bool   `json:"async,omitempty"`
}

// Server handles agent dispatch requests and scheduled sweeps.
type Server struct {
	Config     fleet.Config
	Runner     runner.Runner
	Quotas     *quota.Store
	Worktrees  *worktree.Manager
	GitHubAuth githubauth.Minter
	SourceFor  func(*fleet.Reconciler) (reconcile.Source, error)
	ProxyHost  string
	ProxyURL   string

	// Questions keeps the questions agents asked on their issues. Agents need it and a questionIdentity to ask.
	Questions *githubissues.QuestionStore
	// ToolBinary is hl-agentd's own binary on the host, a static Linux one. Runs with MCP tools mount it read-only.
	ToolBinary string
	// GitHub is the client that reconcilers use, one for github.com when nil.
	GitHub *github.Client
	// SessionOpen reports whether a Rex session is open. Interactive runs left by a restart can't be found without it.
	SessionOpen func(ctx context.Context, id string) (bool, error)
	// TabOpen reports whether a run's tab is open, and Containers lists the user's containers. None of these fails for
	// what's already gone. Runs left behind aren't cleaned up without them and SessionOpen.
	TabOpen         func(ctx context.Context, tab runner.Tab) (bool, error)
	CloseTab        func(ctx context.Context, tab runner.Tab) error
	RemoveContainer func(ctx context.Context, name string) error
	Containers      func(ctx context.Context) ([]string, error)
	// SessionAlive reports whether a Rex session opened at a given time still runs its agent, and WaitRun waits on such
	// a run. Runs can't be picked up after a restart without them.
	SessionAlive func(ctx context.Context, id string, opened time.Time) (bool, error)
	WaitRun      func(ctx context.Context, tab runner.Tab, req runner.RunRequest) (runner.RunResult, error)
	// OpenGroups returns the keys of the groups whose session is open, and CloseGroup closes a group's session unless
	// idle returns false. Shared sessions stay open without them.
	OpenGroups func(ctx context.Context) ([]string, error)
	CloseGroup func(ctx context.Context, key string, idle func() bool) (closed bool, err error)
	// triggerPoll is how often a reconciler looks at a run that's going, the reconciler's own default when zero.
	triggerPoll time.Duration

	runs      runHistory
	pauses    pauses
	schedules schedules
	pace      pace
	// lookups has a lock per agent.
	lookups keylock.Locks

	mu sync.Mutex
	// schedCtx is done when hl-agentd is stopping, nil before RestoreRuns or StartScheduler.
	schedCtx context.Context
	// queue and router are nil before RunQueue.
	queue  *workqueue.Queue
	router *discovery.Router
	// poller is also nil without an observerIdentity.
	poller *discovery.Poller
	// followUpWake tells followUpAll that a FollowUp is due, or that a run ended. It's nil before RunQueue.
	followUpWake chan struct{}

	// activeTranscripts holds the transcript and conversations folders of runs still going.
	activeTranscripts map[string]bool

	// savedRuns holds the runs saved on disk, by container name: those going, and those whose microVM is still there.
	savedRuns map[string]*savedRun
	// heldRuns holds the container names of interrupted runs still to clean up. No other run can take their label.
	heldRuns map[string]bool
	// groupTabClosed has when a run's tab last closed in each group, by key. A restart forgets it.
	groupTabClosed map[string]time.Time

	triggers triggers
	// restoreHooks, when set, replaces hooksFrom.
	restoreHooks func(agentName string, agent fleet.Agent, repo string, issue int, state json.RawMessage) (reconcile.Hooks, error)
	// now is the clock that pauses and reconcilers use, time.Now when nil.
	now func() time.Time

	// groupsMu is held while a group's list of runs is changed on disk.
	groupsMu sync.Mutex
	// closeWarned has the keys of the groups whose last check failed, to log it once. Only closeGroups uses it.
	closeWarned map[string]bool
	// closerStarted is when StartGroupCloser was called. Groups that aren't in groupTabClosed count from it.
	closerStarted time.Time
}

// StartScheduler starts the agents with a schedule at their intervals. RunQueue starts those with a reconciler.
func (s *Server) StartScheduler(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.schedCtx = ctx
	s.schedules.isBusy, s.schedules.run = s.isBusy, s.runScheduled
	s.schedules.update(s.schedCtx, s.intervalsLocked(ctx))
}

// UpdateAgents replaces the agents, and updates their schedules and what is polled and queued. Runs in progress go on.
func (s *Server) UpdateAgents(ctx context.Context, agents map[string]fleet.Agent) {
	copied := make(map[string]fleet.Agent, len(agents))
	for k, v := range agents {
		copied[k] = v
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Config.Agents = copied
	if s.schedCtx != nil {
		s.schedules.update(s.schedCtx, s.intervalsLocked(ctx))
	}
	if s.queue != nil {
		s.updateQueueLocked(ctx)
	}
	clog.FromContext(ctx).Info("reloaded agent config", "agents", len(copied))
}

func (s *Server) intervalsLocked(ctx context.Context) map[string]time.Duration {
	intervals := map[string]time.Duration{}
	for name, agent := range s.Config.Agents {
		if agent.Schedule == "" {
			continue
		}
		interval, err := time.ParseDuration(agent.Schedule)
		if err != nil || interval <= 0 {
			clog.FromContext(ctx).Warn("ignoring invalid agent schedule", "agent", name, "schedule", agent.Schedule)
			continue
		}
		intervals[name] = interval
	}
	return intervals
}

func (s *Server) agentConfig(name string) (fleet.Agent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.Config.Agents[name]
	return a, ok
}

func (s *Server) runScheduled(ctx context.Context, agentName string) {
	log := clog.FromContext(ctx)
	if pause, ok := s.paused(agentName); ok {
		log.Info("skipping scheduled run: agent paused", "agent", agentName,
			"until", pause.Until.Format(time.RFC3339), "reason", pause.Reason)
		return
	}
	rec, err := s.Reconcile(ctx, agentName, false)
	switch {
	case errors.Is(err, ErrRateLimitReached), errors.Is(err, ErrUsageLimitReached):
		log.Info("skipping scheduled run", "agent", agentName, "reason", err)
	case err != nil:
		log.Error("scheduled run failed", "agent", agentName, "err", err)
	case rec == nil:
		log.Info("scheduled sweep found no actionable work", "agent", agentName)
	case ctx.Err() != nil:
		// hl-agentd is stopping: the run isn't over.
	default:
		logCompleted(ctx, "scheduled run completed", *rec)
	}
}

func logCompleted(ctx context.Context, msg string, rec RunRecord) {
	attrs := []any{"agent", rec.Agent, "label", rec.Label, "repo", rec.Repo, "status", rec.Status, "exit", rec.ExitCode}
	if rec.Error != "" {
		attrs = append(attrs, "err", rec.Error)
	}
	clog.FromContext(ctx).Info(msg, append(attrs, "cli", rec.CLI)...)
}

// Reconcile starts a run on an agent's next work. It returns nil when there's none or the agent is busy.
func (s *Server) Reconcile(ctx context.Context, agentName string, async bool) (*RunRecord, error) {
	p, err := s.prepareNext(ctx, agentName)
	if p == nil || err != nil {
		return nil, err
	}
	if async {
		initial := s.runs.copyOf(p.record)
		go s.execute(ctx, p)
		return &initial, nil
	}
	s.execute(ctx, p)
	rec := s.runs.copyOf(p.record)
	return &rec, nil
}

// prepareNext returns nil when there's no work or the agent is busy.
func (s *Server) prepareNext(ctx context.Context, agentName string) (*preparedRun, error) {
	unlock, err := s.lookups.Lock(ctx, agentName)
	if err != nil {
		return nil, err
	}
	defer unlock()
	agent, ok := s.agentConfig(agentName)
	if !ok {
		return nil, fmt.Errorf("%w %q", errUnknownAgent, agentName)
	}
	if s.isBusy(agentName) {
		return nil, nil
	}

	if agent.Reconciler == nil {
		req := DispatchRequest{Agent: agentName}
		if agent.Prompt != "" {
			label := s.newLabel(agentName)
			var repo string
			if len(agent.Repos) == 1 {
				repo = agent.Repos[0]
			}
			rendered, err := reconcile.RenderPrompt(agent.Prompt, reconcile.PromptData{
				Agent:  agentName,
				Repo:   repo,
				Label:  label,
				Branch: "agent/" + label,
			})
			if err != nil {
				return nil, fmt.Errorf("render prompt for %q: %w", agentName, err)
			}
			req.Repo = repo
			req.Label = label
			req.prompt = rendered
		}
		return s.prepare(ctx, req)
	}

	src, err := s.triggerSource(agentName, agent)
	if err != nil {
		return nil, err
	}

	skip := func(repo, label string) bool {
		if s.held(agentName, label) {
			clog.FromContext(ctx).Warn("skipping work item: an interrupted run may still be working on it", "agent", agentName, "repo", repo, "label", label)
			return true
		}
		if s.isWorkedOn(agentName, agent, repo, label) {
			clog.FromContext(ctx).Info("skipping work item: another run is working on it", "agent", agentName, "repo", repo, "label", label)
			return true
		}
		return s.attemptsUsed(ctx, agentName, agent, repo, label)
	}
	item, err := src.Next(ctx, agent.Repos, s.tokenFor(agentName, agent), skip)
	if err != nil {
		return nil, fmt.Errorf("poll reconciler for %q: %w", agentName, err)
	}
	if item == nil {
		return nil, nil
	}
	req, err := itemRequest(agentName, agent, item)
	if err != nil {
		return nil, err
	}
	return s.prepare(ctx, req)
}

// isBusy reports whether the agent has all the runs going that it can have at once.
func (s *Server) isBusy(name string) bool {
	agent, _ := s.agentConfig(name)
	return s.runs.count(name) >= agent.MaxRuns()
}

// isWorkedOn reports whether a run of the agent is going that a run on repo's item with label would clash with. Call it
// after held: a picked-up run counts as going before it's no longer held.
func (s *Server) isWorkedOn(name string, agent fleet.Agent, repo, label string) bool {
	reviews := agent.Reconciler != nil && agent.Reconciler.GitHubReviews != nil
	return s.runs.countFunc(name, func(runRepo, runLabel string) bool {
		// Labels name the clone, whatever the repository.
		return runLabel == label || reviews && runRepo == repo && githubreviews.Overlap(runLabel, label)
	}) > 0
}

// newLabel returns a label with the time, for a run that has none. No run of the agent that's going has it.
func (s *Server) newLabel(agent string) string {
	for at := time.Now().Unix(); ; at++ {
		label := fmt.Sprintf("%s-%d", agent, at)
		if s.runs.countFunc(agent, func(_, runLabel string) bool { return runLabel == label }) == 0 {
			return label
		}
	}
}

func (s *Server) triggerSource(agentName string, agent fleet.Agent) (reconcile.Source, error) {
	if agent.Prompt == "" {
		return nil, fmt.Errorf("agent %q sets a reconciler but has no prompt template", agentName)
	}
	resolve := s.SourceFor
	if resolve == nil {
		resolve = func(*fleet.Reconciler) (reconcile.Source, error) {
			return s.sourceFor(agentName, agent)
		}
	}
	src, err := resolve(agent.Reconciler)
	if err != nil {
		return nil, fmt.Errorf("resolve reconciler for %q: %w", agentName, err)
	}
	return src, nil
}

func (s *Server) tokenFor(agentName string, agent fleet.Agent) reconcile.TokenFunc {
	if agent.STSIdentity == "" || s.GitHubAuth == nil {
		return nil
	}
	return func(ctx context.Context, repo string) (string, error) {
		return s.GitHubAuth.Token(ctx, githubauth.TokenRequest{Agent: agentName, Repo: repo, Identity: agent.STSIdentity})
	}
}

func itemRequest(agentName string, agent fleet.Agent, item *reconcile.WorkItem) (DispatchRequest, error) {
	prompt, err := reconcile.RenderPrompt(agent.Prompt, reconcile.PromptData{
		Agent:    agentName,
		Repo:     item.Repo,
		Label:    item.Label,
		Branch:   item.Branch,
		Issue:    item.Issue,
		PR:       item.PR,
		Findings: item.Findings,
		Data:     item.Data,
	})
	if err != nil {
		return DispatchRequest{}, fmt.Errorf("render prompt for %q: %w", agentName, err)
	}
	work := workName(item)
	return DispatchRequest{
		Agent:  agentName,
		Repo:   item.Repo,
		Label:  item.Label,
		prompt: prompt,

		branch:           item.Branch,
		checkoutExisting: item.CheckoutExisting,

		attemptKey: attemptKey(agentName, item.Repo, item.Label),
		issue:      issueNumber(item),
		group:      &runner.Group{Key: item.Repo, Name: path.Base(item.Repo), Tab: agentName + " " + work},
		work:       work,
		hooks:      item.Hooks,
	}, nil
}

func workName(item *reconcile.WorkItem) string {
	switch {
	case item.Work != "":
		// hl-agentctl prints run records as they are, and a folder's name can have terminal escape sequences.
		return untrusted.Line(item.Work, maxWork)
	case item.PR != nil:
		return fmt.Sprintf("PR #%d", item.PR.Number)
	case item.Issue != nil:
		return fmt.Sprintf("#%d", item.Issue.Number)
	}
	return ""
}

func issueNumber(item *reconcile.WorkItem) int {
	if item.Issue == nil {
		return 0
	}
	return item.Issue.Number
}

var (
	errUnknownAgent   = errors.New("unknown agent")
	errInvalidRequest = errors.New("invalid request")
)

type preparedRun struct {
	agent fleet.Agent
	// cliConfig is the entry of the agent's clis that the run uses.
	cliConfig fleet.CLI
	repo      string
	label     string
	cli       harness.CLI
	opts      harness.Options
	command   []string
	// prompt goes after command.
	prompt    string
	workDir   string
	memoryMiB int
	ttl       time.Duration
	// keepOpen is how long the tab stays open after the agent finishes.
	keepOpen         time.Duration
	issue            int
	group            *runner.Group
	hooks            reconcile.Hooks
	branch           string
	checkoutExisting bool
	// guestToken is the GitHub token the microVM gets, unknown for a picked-up run.
	guestToken string
	// attemptKey counted the run on attemptDay, empty when it counts no attempt.
	attemptKey string
	attemptDay string
	// record is shared with Server.runs, which guards what changes in it.
	record *RunRecord
	// saved is nil when the fleet has no state directory.
	saved *savedRun
	// transcripts is nil when the fleet has no state directory.
	transcripts *transcript.Run
	interactive *interactiveSession
	// resumes is set when interactive had a run before.
	resumes bool
	// failuresBefore is how many failures in a row the agent had when the run was prepared.
	failuresBefore int
	// neverStarted is set once the run failed before the agent started.
	neverStarted bool
	// opened, when set, is closed once the run's Rex tab is open.
	opened chan struct{}
}

func (s *Server) prepare(ctx context.Context, req DispatchRequest) (*preparedRun, error) {
	s.mu.Lock()
	config := s.Config
	s.mu.Unlock()
	agent, ok := config.Agents[req.Agent]
	if !ok {
		return nil, fmt.Errorf("%w %q", errUnknownAgent, req.Agent)
	}

	repo := req.Repo
	if repo == "" && len(agent.Repos) == 1 {
		repo = agent.Repos[0]
	}
	if repo != "" && !slices.Contains(agent.Repos, repo) {
		return nil, fmt.Errorf("%w: repo %q not allowed for agent %q", errInvalidRequest, repo, req.Agent)
	}

	if err := agent.Check(req.Agent); err != nil {
		return nil, fmt.Errorf("%w: %w", errInvalidRequest, err)
	}
	if err := config.CheckAgent(req.Agent, agent); err != nil {
		return nil, fmt.Errorf("%w: %w", errInvalidRequest, err)
	}
	memoryMiB, err := agent.MemoryMiB()
	if err != nil {
		return nil, fmt.Errorf("%w: agent %q: %w", errInvalidRequest, req.Agent, err)
	}
	keepOpen, err := agent.KeepOpenTime()
	if err != nil {
		return nil, fmt.Errorf("%w: agent %q: %w", errInvalidRequest, req.Agent, err)
	}
	windows, err := agent.RateWindows()
	if err != nil {
		return nil, fmt.Errorf("%w: agent %q: %w", errInvalidRequest, req.Agent, err)
	}

	resumes := req.interactive != nil && req.interactive.TranscriptDir != ""
	if !resumes {
		if req.Label != "" && s.held(req.Agent, req.Label) {
			return nil, fmt.Errorf("%w: an interrupted run of agent %q on %q isn't cleaned up yet: try again later, or use another label", errInvalidRequest, req.Agent, req.Label)
		}
		// Its clone would be deleted to make room for the run's.
		saved, err := s.loadInteractive(req.Agent, req.Label)
		if err != nil {
			return nil, err
		}
		if saved != nil {
			return nil, fmt.Errorf("%w: agent %q has an interactive session %q: resume it, or use another label", errInvalidRequest, req.Agent, req.Label)
		}
	}
	if req.interactive != nil {
		// The person ends the run, and can resume it.
		keepOpen = 0
	}

	chosen, err := s.chooseCLI(ctx, req, agent)
	if err != nil {
		return nil, err
	}
	if req.interactive != nil {
		req.interactive.CLI = chosen.config.Name()
	}

	var attemptDay string
	if s.Quotas != nil {
		next, err := s.Quotas.StartRun(req.Agent, windows)
		if err != nil {
			return nil, fmt.Errorf("check quota: %w", err)
		}
		if !next.IsZero() {
			return nil, fmt.Errorf("%w: agent %q can start its next run at %s", ErrRateLimitReached, req.Agent, next.UTC().Format(time.RFC3339))
		}
		if req.attemptKey != "" {
			// Before the attempt is counted, so if the day changes in between, it isn't given back rather than taken
			// off the wrong day.
			attemptDay = s.Quotas.Day()
			if err := s.Quotas.AddAttempt(req.attemptKey); err != nil {
				return nil, fmt.Errorf("count attempt: %w", err)
			}
		}
	}

	ttl, err := time.ParseDuration(agent.TTL)
	if err != nil || ttl <= 0 {
		ttl = 30 * time.Minute
	}
	label := req.Label
	if label == "" {
		label = s.newLabel(req.Agent)
	}

	rec := &RunRecord{
		Label:     label,
		Agent:     req.Agent,
		Repo:      repo,
		Work:      req.work,
		Status:    "running",
		StartedAt: time.Now().UTC(),
		CLI:       chosen.config.Name(),
		Model:     chosen.config.Model,
	}
	var tr *transcript.Run
	if s.Config.StateDir != "" {
		r := transcript.NewRun(transcript.Root(s.Config.StateDir), req.Agent, label, rec.StartedAt)
		tr = &r
		rec.TranscriptDir = r.Dir
		rec.ContainerName = transcript.ContainerName(req.Agent, r)
		if resumes {
			r.Dir = req.interactive.TranscriptDir
			rec.TranscriptDir = r.Dir
		} else if req.interactive != nil {
			req.interactive.TranscriptDir = r.Dir
		}
	}
	s.runs.start(rec)

	p := &preparedRun{
		agent:            agent,
		cliConfig:        chosen.config,
		repo:             repo,
		label:            label,
		cli:              chosen.cli,
		opts:             chosen.opts,
		command:          chosen.command,
		prompt:           req.prompt,
		workDir:          req.WorkDir,
		memoryMiB:        memoryMiB,
		ttl:              ttl,
		issue:            req.issue,
		group:            req.group,
		hooks:            req.hooks,
		branch:           req.branch,
		checkoutExisting: req.checkoutExisting,

		attemptKey: req.attemptKey,
		attemptDay: attemptDay,

		keepOpen: keepOpen,
		record:   rec,

		transcripts: tr,
		interactive: req.interactive,
		resumes:     resumes,

		failuresBefore: s.pauses.failures(req.Agent),
	}
	s.saveGroupRun(ctx, p)
	return p, nil
}

func (s *Server) proxyURL(agent string) string {
	if s.ProxyURL != "" {
		return s.ProxyURL
	}
	host := s.ProxyHost
	if host == "" {
		host = "hl-agents-proxy"
	}
	return fmt.Sprintf("http://%s:x@%s:%d", agent, host, s.Config.ProxyPort)
}

func oauthMount(c fleet.CLI) *runner.Mount {
	if c.OAuth == nil || c.OAuth.HostPath == "" || c.OAuth.GuestPath == "" {
		return nil
	}
	// Shared label: other microVMs of the agent mount the file at the same time, and a private one would break them.
	return &runner.Mount{
		Name:      "sign-in file",
		HostPath:  path.Clean(c.OAuth.HostPath),
		GuestPath: path.Clean(c.OAuth.GuestPath),
		ReadOnly:  true,
		Relabel:   runner.RelabelShared,
	}
}

// attemptKey is the quota key counting agent's runs on one work item.
func attemptKey(agent, repo, label string) string {
	return agent + " " + repo + " " + label
}

func (s *Server) resetAttempts(agent, repo, label string) error {
	if s.Quotas == nil {
		return nil
	}
	return s.Quotas.Reset(attemptKey(agent, repo, label))
}

func (s *Server) attemptsUsed(ctx context.Context, name string, agent fleet.Agent, repo, label string) bool {
	if s.Quotas == nil || agent.DailyAttempts <= 0 {
		return false
	}
	if s.Quotas.Counts()[attemptKey(name, repo, label)] < agent.DailyAttempts {
		return false
	}
	clog.FromContext(ctx).Info("skipping work item: daily attempts used", "agent", name, "repo", repo, "label", label)
	return true
}

// Dispatch validates, consumes quota, and runs an agent synchronously.
func (s *Server) Dispatch(ctx context.Context, req DispatchRequest) (RunRecord, error) {
	p, err := s.prepare(ctx, req)
	if err != nil {
		return RunRecord{}, err
	}
	s.execute(ctx, p)
	return s.runs.copyOf(p.record), nil
}

// DispatchAsync validates, consumes quota, and runs an agent in the background.
func (s *Server) DispatchAsync(ctx context.Context, req DispatchRequest) (RunRecord, error) {
	p, err := s.prepare(ctx, req)
	if err != nil {
		return RunRecord{}, err
	}
	initial := s.runs.copyOf(p.record)
	go s.execute(ctx, p)
	return initial, nil
}

func (s *Server) execute(ctx context.Context, p *preparedRun) {
	// Last, so the run doesn't count as over before the cleanup is done.
	defer s.runEnded(p.record)
	r := newRunSetup(s, p)
	defer r.cleanUp()

	if err := r.steps(ctx); err != nil {
		s.setupFailed(ctx, p, 1, err)
		return
	}
	s.follow(ctx, p, func(done <-chan struct{}) (runner.RunResult, error) {
		return r.run(ctx, done)
	})
}

// follow records the result of p's run, which wait waits for while its reconciler watches it. wait closes the run's tab
// once done is closed. A run that's still going when hl-agentd stops is left for the next start to pick up.
func (s *Server) follow(ctx context.Context, p *preparedRun, wait func(done <-chan struct{}) (runner.RunResult, error)) {
	log := clog.FromContext(ctx)
	var done <-chan struct{}
	stopWatch := func(bool) bool { return false }
	if w, ok := p.hooks.(reconcile.Watcher); ok {
		done, stopWatch = w.Watch(ctx, p.guestToken)
	}
	res, err := wait(done)
	left := ctx.Err() != nil && s.stopping()
	worked := stopWatch(!left)
	if left {
		log.Info("hl-agentd is stopping, leaving run to its next start", "agent", p.record.Agent, "label", p.label)
		return
	}

	p.saved.setEnded(res, worked)
	s.runs.update(p.record, func(rec *RunRecord) {
		rec.SessionID = res.SessionID
		rec.WindowID = res.WindowID
		rec.BlockID = res.BlockID
	})

	if errors.Is(err, runner.ErrNotStarted) {
		s.setupFailed(ctx, p, res.ExitCode, err)
		return
	}
	// The agent may have done some work, so the attempt counts.
	if s.pauses.clear(p.record.Agent) {
		s.retryQueued()
	}

	if worked {
		// Whatever its exit code or the tab being closed.
		s.afterRun(ctx, p, reconcile.End{Result: reconcile.Succeeded, ExitCode: res.ExitCode})
		s.finish(ctx, p, "succeeded", 0, nil)
		return
	}
	if res.Closed {
		// Closing ends the process with an error of its own, but the agent was done.
		log.Info("closed tab of finished agent", "agent", p.record.Agent, "label", p.label, "after", p.keepOpen.String())
		s.afterRun(ctx, p, reconcile.End{Result: reconcile.Succeeded, ExitCode: res.ExitCode})
		s.finish(ctx, p, "succeeded", 0, nil)
		return
	}
	if err != nil || res.ExitCode != 0 {
		s.afterRun(ctx, p, reconcile.End{Result: reconcile.Failed, ExitCode: res.ExitCode, TimedOut: res.TimedOut})
		s.finish(ctx, p, "failed", res.ExitCode, err)
		return
	}
	s.afterRun(ctx, p, reconcile.End{Result: reconcile.Succeeded, ExitCode: res.ExitCode})
	s.finish(ctx, p, "succeeded", 0, nil)
}

// openFinish creates p's finish folder, private to its run, or returns "" when p doesn't use one.
func (s *Server) openFinish(p *preparedRun) (string, error) {
	if p.interactive != nil || s.Config.StateDir == "" {
		return "", nil
	}
	root := filepath.Join(s.Config.StateDir, "finish")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, p.label+"-")
}

func (s *Server) finish(ctx context.Context, p *preparedRun, status string, exitCode int, err error) {
	now := time.Now().UTC()
	s.runs.update(p.record, func(rec *RunRecord) {
		rec.Status = status
		rec.ExitCode = exitCode
		rec.FinishedAt = &now
		if err != nil {
			rec.Error = err.Error()
		}
	})
	s.saveGroupRun(ctx, p)
}
