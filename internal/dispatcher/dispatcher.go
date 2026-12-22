// Package dispatcher coordinates agent run requests, daily quota enforcement,
// git worktrees, scheduled sweeps, and the local Unix socket API.
package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/question"
	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/reconcile/githubissues"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/transcript"
	"github.com/pdeslaur/hl-agents/internal/usage"
	"github.com/pdeslaur/hl-agents/internal/worktree"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// DispatchRequest is the JSON payload for POST /runs.
type DispatchRequest struct {
	Agent   string   `json:"agent"`
	Repo    string   `json:"repo,omitempty"`
	Label   string   `json:"label,omitempty"`
	WorkDir string   `json:"workDir,omitempty"`
	Command []string `json:"command,omitempty"`
	Async   bool     `json:"async,omitempty"`

	// interactive is the session of an interactive run.
	interactive *interactiveSession
	// prompt goes after the command, for runs that have one.
	prompt string
	// attemptKey counts the run against its work item's dailyAttempts.
	attemptKey string
	// group is the Rex session the run shares, nil when it gets its own.
	group *runner.Group
	// itemURL and pullRequest are those of the run's work item, empty and zero
	// when it has none.
	itemURL     string
	pullRequest int
	// issue is the issue the run was started for, the only one it can ask a
	// question on.
	issue int
	// hooks are what the run's trigger does before and after it, nil for none.
	hooks reconcile.Hooks
	// branch is the existing remote branch to check out when checkoutExisting
	// is set.
	branch           string
	checkoutExisting bool
}

// RunRecord tracks the lifecycle and outcome of a dispatched microVM run.
type RunRecord struct {
	Label      string     `json:"label"`
	Agent      string     `json:"agent"`
	Repo       string     `json:"repo,omitempty"`
	Status     string     `json:"status"` // running, succeeded, failed
	SessionID  string     `json:"sessionId,omitempty"`
	WindowID   string     `json:"windowId,omitempty"` // empty when the run has the session to itself
	BlockID    string     `json:"blockId,omitempty"`
	ExitCode   int        `json:"exitCode"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`

	// CLI is the program the run uses, empty for a run started before
	// hl-agentd saved it.
	CLI string `json:"cli,omitempty"`
	// Model is the CLI's model when the run started, empty when it had none.
	Model string `json:"model,omitempty"`

	// TranscriptDir is the host folder holding the run's session transcripts.
	TranscriptDir string `json:"transcriptDir,omitempty"`
	// ContainerName is the run's Podman container, which its terminal logs
	// in the journal are tagged with.
	ContainerName string `json:"containerName,omitempty"`
}

// AgentStatus is returned by GET /agents.
type AgentStatus struct {
	fleet.Agent
	UsedToday int  `json:"usedToday"`
	Running   bool `json:"running"`
	// Paused is set while scheduled runs wait after a run failed before the
	// agent started.
	Paused *Pause `json:"paused,omitempty"`
}

// ErrQuotaExceeded is returned when an agent has reached its dailyCap.
var ErrQuotaExceeded = errors.New("daily quota exceeded")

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
	SourceFor  func(*fleet.Trigger) (reconcile.Source, error)
	ProxyHost  string
	ProxyURL   string

	// Questions keeps the questions agents asked on their issues. Agents can
	// only ask with it and a questionIdentity.
	Questions *question.Store
	// ToolBinary is hl-agentd's own binary on the host, a static Linux one.
	// It's mounted read-only in the guest of a run with MCP tools, to serve
	// them there. Questions are off without it.
	ToolBinary string
	// IssueAPI posts questions and reads answers. It defaults to GitHub.
	IssueAPI question.API
	// GitHub is the client that triggers use, one for github.com when nil.
	GitHub *github.Client
	// SessionOpen reports whether a Rex session is open. Interactive runs left
	// by an earlier hl-agentd can't be found without it.
	SessionOpen func(ctx context.Context, id string) (bool, error)
	// TabOpen reports whether a run's tab is open, CloseTab closes it,
	// RemoveContainer removes a run's container and Containers lists the
	// user's. None fails for one that's already gone. Runs left behind aren't
	// cleaned up without them and SessionOpen.
	TabOpen         func(ctx context.Context, tab runner.Tab) (bool, error)
	CloseTab        func(ctx context.Context, tab runner.Tab) error
	RemoveContainer func(ctx context.Context, name string) error
	Containers      func(ctx context.Context) ([]string, error)
	// SessionAlive reports whether a Rex session opened at a given time still
	// runs its agent, and WaitRun waits on such a run. Runs can't be picked up
	// after a restart without them.
	SessionAlive func(ctx context.Context, id string, opened time.Time) (bool, error)
	WaitRun      func(ctx context.Context, tab runner.Tab, req runner.RunRequest) (runner.RunResult, error)
	// questionPoll is how often a run's question file is read while it's
	// going, defaultQuestionPoll when zero.
	questionPoll time.Duration

	mu         sync.Mutex
	runs       []*RunRecord
	running    map[string]int
	sweeping   map[string]bool
	schedCtx   context.Context
	schedulers map[string]schedulerEntry

	// activeTranscripts holds the transcript folders of runs still going.
	activeTranscripts map[string]bool

	// savedRuns holds the runs saved on disk, by container name: those going,
	// and those whose microVM is still to be removed.
	savedRuns map[string]*savedRun
	// heldRuns holds the container names of interrupted runs that aren't
	// cleaned up yet. No other run can take their label.
	heldRuns map[string]bool

	// pauses holds the agents whose last run failed before they started.
	pauses map[string]Pause
	// triggers is what the triggers of all agents share.
	triggers triggers
	// restoreHooks, when set, replaces hooksFrom.
	restoreHooks func(agentName string, agent fleet.Agent, repo string, state json.RawMessage) (reconcile.Hooks, error)
	// now is the clock that pauses and triggers use, time.Now when nil.
	now func() time.Time

	// groupsMu is held while a group's list of runs is changed on disk.
	groupsMu sync.Mutex
}

type schedulerEntry struct {
	interval time.Duration
	cancel   context.CancelFunc
}

const maxRunHistory = 100

// Handler returns the HTTP handler for the dispatcher API.
func (s *Server) Handler(baseCtx context.Context) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /agents", s.handleListAgents)
	mux.HandleFunc("GET /runs", s.handleListRuns)
	mux.HandleFunc("GET /groups/{key}", s.handleGroupRuns)
	mux.HandleFunc("POST /runs", func(w http.ResponseWriter, r *http.Request) {
		s.handleDispatch(baseCtx, w, r)
	})
	mux.HandleFunc("POST /interactive", func(w http.ResponseWriter, r *http.Request) {
		s.handleInteractive(baseCtx, w, r)
	})
	mux.HandleFunc("POST /reconcile", func(w http.ResponseWriter, r *http.Request) {
		s.handleReconcile(baseCtx, w, r)
	})
	return mux
}

// StartScheduler starts background tickers for agents with a duration Schedule.
func (s *Server) StartScheduler(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.schedCtx = ctx
	s.reconcileSchedulersLocked(ctx)
}

// UpdateAgents atomically replaces the active agent definitions and reconciles
// scheduled loops without interrupting in-flight microVM runs.
func (s *Server) UpdateAgents(ctx context.Context, agents map[string]fleet.Agent) {
	copied := make(map[string]fleet.Agent, len(agents))
	for k, v := range agents {
		copied[k] = v
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Config.Agents = copied
	if s.schedCtx != nil {
		s.reconcileSchedulersLocked(s.schedCtx)
	}
	clog.FromContext(ctx).Info("reloaded agent config", "agents", len(copied))
}

func (s *Server) reconcileSchedulersLocked(baseCtx context.Context) {
	log := clog.FromContext(baseCtx)
	if s.schedulers == nil {
		s.schedulers = map[string]schedulerEntry{}
	}

	desired := map[string]time.Duration{}
	for name, agent := range s.Config.Agents {
		if agent.Schedule == "" {
			continue
		}
		interval, err := time.ParseDuration(agent.Schedule)
		if err != nil || interval <= 0 {
			log.Warn("ignoring invalid agent schedule", "agent", name, "schedule", agent.Schedule)
			continue
		}
		desired[name] = interval
	}

	for name, entry := range s.schedulers {
		if want, ok := desired[name]; !ok || want != entry.interval {
			entry.cancel()
			delete(s.schedulers, name)
			log.Info("scheduled agent stopped", "agent", name)
		}
	}

	for name, interval := range desired {
		if _, ok := s.schedulers[name]; ok {
			continue
		}
		childCtx, cancel := context.WithCancel(baseCtx)
		s.schedulers[name] = schedulerEntry{interval: interval, cancel: cancel}
		go s.runScheduleLoop(childCtx, baseCtx, name, interval)
	}
}

func (s *Server) agentConfig(name string) (fleet.Agent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.Config.Agents[name]
	return a, ok
}

func (s *Server) runScheduleLoop(loopCtx, runCtx context.Context, agentName string, interval time.Duration) {
	log := clog.FromContext(loopCtx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	log.Info("scheduled agent enabled", "agent", agentName, "interval", interval.String())
	for {
		select {
		case <-loopCtx.Done():
			return
		case <-ticker.C:
			if loopCtx.Err() != nil {
				return
			}
			if !s.beginSweep(agentName) {
				log.Info("skipping scheduled run: agent already running", "agent", agentName)
				continue
			}
			func() {
				defer s.endSweep(agentName)
				s.runScheduled(runCtx, agentName)
			}()
			if loopCtx.Err() != nil {
				return
			}
			// The ticker keeps one tick pending while the run is in progress, so a
			// run longer than the interval would otherwise start another sweep
			// right away. Reset drops that tick and waits a full interval.
			ticker.Reset(interval)
		}
	}
}

// runScheduled performs one scheduled sweep for agentName and logs the outcome.
func (s *Server) runScheduled(ctx context.Context, agentName string) {
	log := clog.FromContext(ctx)
	if pause, ok := s.paused(agentName); ok {
		log.Info("skipping scheduled run: agent paused", "agent", agentName,
			"until", pause.Until.Format(time.RFC3339), "reason", pause.Reason)
		return
	}
	rec, err := s.Reconcile(ctx, agentName, false)
	switch {
	case errors.Is(err, ErrQuotaExceeded):
		log.Info("skipping scheduled run: daily quota reached", "agent", agentName)
	case errors.Is(err, ErrUsageLimitReached):
		log.Info("skipping scheduled run", "agent", agentName, "reason", err)
	case err != nil:
		log.Error("scheduled run failed", "agent", agentName, "err", err)
	case rec == nil:
		log.Info("scheduled sweep found no actionable work", "agent", agentName)
	case ctx.Err() != nil:
		// hl-agentd is stopping: the run isn't over.
	default:
		attrs := []any{"agent", agentName, "label", rec.Label, "repo", rec.Repo, "status", rec.Status, "exit", rec.ExitCode}
		if rec.Error != "" {
			attrs = append(attrs, "err", rec.Error)
		}
		log.Info("scheduled run completed", append(attrs, "cli", rec.CLI)...)
	}
}

func (s *Server) handleListAgents(w http.ResponseWriter, _ *http.Request) {
	counts := map[string]int{}
	if s.Quotas != nil {
		counts = s.Quotas.Counts()
	}
	s.mu.Lock()
	out := make(map[string]AgentStatus, len(s.Config.Agents))
	for name, a := range s.Config.Agents {
		st := AgentStatus{
			Agent:     a,
			UsedToday: counts[name],
			Running:   s.running[name] > 0,
		}
		if pause, ok := s.pausedLocked(name); ok {
			st.Paused = &pause
		}
		out[name] = st
	}
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) handleListRuns(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	out := make([]RunRecord, 0, len(s.runs))
	for i := len(s.runs) - 1; i >= 0; i-- {
		out = append(out, *s.runs[i])
	}
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) handleDispatch(baseCtx context.Context, w http.ResponseWriter, r *http.Request) {
	var req DispatchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if req.Async {
		rec, err := s.DispatchAsync(baseCtx, req)
		if err != nil {
			writeDispatchError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(rec)
		return
	}

	rec, err := s.Dispatch(r.Context(), req)
	if err != nil {
		writeDispatchError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rec)
}

func (s *Server) handleReconcile(baseCtx context.Context, w http.ResponseWriter, r *http.Request) {
	var req ReconcileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	if req.Async {
		ctx = baseCtx
	}
	rec, err := s.Reconcile(ctx, req.Agent, req.Async)
	if err != nil {
		writeDispatchError(w, err)
		return
	}
	if rec == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if req.Async {
		w.WriteHeader(http.StatusAccepted)
	}
	_ = json.NewEncoder(w).Encode(rec)
}

// Reconcile polls an agent's configured work source (such as labeled GitHub
// issues) and dispatches a microVM run only when actionable work is found.
// It returns (nil, nil) when no work is pending or the agent is already running.
func (s *Server) Reconcile(ctx context.Context, agentName string, async bool) (*RunRecord, error) {
	agent, ok := s.agentConfig(agentName)
	if !ok {
		return nil, fmt.Errorf("%w %q", errUnknownAgent, agentName)
	}
	if s.isRunning(agentName) {
		return nil, nil
	}

	dispatch := func(req DispatchRequest) (*RunRecord, error) {
		if async {
			rec, err := s.DispatchAsync(ctx, req)
			if err != nil {
				return nil, err
			}
			return &rec, nil
		}
		rec, err := s.Dispatch(ctx, req)
		if err != nil {
			return nil, err
		}
		return &rec, nil
	}

	if agent.Trigger == nil {
		req := DispatchRequest{Agent: agentName, Async: async}
		if agent.Prompt != "" {
			label := fmt.Sprintf("%s-%d", agentName, time.Now().Unix())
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
		return dispatch(req)
	}

	if agent.Prompt == "" {
		return nil, fmt.Errorf("agent %q sets a trigger but has no prompt template", agentName)
	}

	resolve := s.SourceFor
	if resolve == nil {
		resolve = func(*fleet.Trigger) (reconcile.Source, error) {
			return s.sourceFor(agentName, agent)
		}
	}
	src, err := resolve(agent.Trigger)
	if err != nil {
		return nil, fmt.Errorf("resolve trigger for %q: %w", agentName, err)
	}

	var tokenFor reconcile.TokenFunc
	if agent.STSIdentity != "" && s.GitHubAuth != nil {
		tokenFor = func(ctx context.Context, repo string) (string, error) {
			return s.GitHubAuth.Token(ctx, repo, agent.STSIdentity)
		}
	}

	questions := s.questionsOn(agent)
	var answered map[string]bool
	if questions {
		answered = s.sweepQuestions(ctx, agentName, agent)
	}
	skip := func(repo, label string) bool {
		if s.held(agentName, label) {
			clog.FromContext(ctx).Warn("skipping work item: an interrupted run may still be working on it", "agent", agentName, "repo", repo, "label", label)
			return true
		}
		if questions && s.questionOpen(ctx, agentName, repo, label) {
			return true
		}
		return s.attemptsUsed(ctx, agentName, agent, repo, label)
	}
	var item *reconcile.WorkItem
	if len(answered) > 0 {
		// An issue that was just answered goes first, if it still matches.
		item, err = src.Next(ctx, agent.Repos, tokenFor, func(repo, label string) bool {
			return !answered[repo+" "+label] || skip(repo, label)
		})
		if err != nil {
			return nil, fmt.Errorf("poll trigger for %q: %w", agentName, err)
		}
	}
	if item == nil {
		item, err = src.Next(ctx, agent.Repos, tokenFor, skip)
		if err != nil {
			return nil, fmt.Errorf("poll trigger for %q: %w", agentName, err)
		}
	}
	if item == nil {
		return nil, nil
	}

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
		return nil, fmt.Errorf("render prompt for %q: %w", agentName, err)
	}
	var itemURL string
	var pullRequest int
	if item.Issue != nil {
		itemURL = item.Issue.HTMLURL
	}
	if item.PR != nil {
		itemURL, pullRequest = item.PR.HTMLURL, item.PR.Number
	}
	return dispatch(DispatchRequest{
		Agent:  agentName,
		Repo:   item.Repo,
		Label:  item.Label,
		Async:  async,
		prompt: prompt,

		branch:           item.Branch,
		checkoutExisting: item.CheckoutExisting,

		attemptKey: attemptKey(agentName, item.Repo, item.Label),
		issue:      issueNumber(item),
		group:      sessionGroup(agentName, item),
		hooks:      item.Hooks,

		itemURL:     itemURL,
		pullRequest: pullRequest,
	})
}

func issueNumber(item *reconcile.WorkItem) int {
	if item.Issue == nil {
		return 0
	}
	return item.Issue.Number
}

// sessionGroup returns the Rex session that item's run shares, nil for none.
func sessionGroup(agentName string, item *reconcile.WorkItem) *runner.Group {
	g := &runner.Group{Tab: agentName}
	issue := issueNumber(item)
	if item.Issue != nil {
		g.Title = item.Issue.Title
	}
	var suffix string
	if item.PR != nil {
		g.Title = item.PR.Title
		issue = githubissues.IssueOfBranch(item.PR.HeadRef)
		g.TitleIsFallback = issue > 0
		suffix = fmt.Sprintf(" PR #%d", item.PR.Number)
	}
	if issue > 0 {
		suffix = fmt.Sprintf(" #%d", issue)
	}
	if item.Session != "" {
		suffix = " " + item.Session
	}
	if suffix == "" {
		return nil
	}
	g.Key, g.Name = item.Repo+suffix, path.Base(item.Repo)+suffix
	return g
}

func writeDispatchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrQuotaExceeded), errors.Is(err, ErrUsageLimitReached):
		http.Error(w, err.Error(), http.StatusTooManyRequests)
	case errors.Is(err, errUnknownAgent):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, errInvalidRequest):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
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
	// opts are what the agent's settings ask of its CLI.
	opts    harness.Options
	command []string
	// prompt goes after command, empty for runs without one.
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
	// guestToken is the GitHub token the microVM gets. It's empty when there's
	// none and for a picked-up run.
	guestToken string
	// attemptKey counted the run on attemptDay, empty when it counts no
	// attempt.
	attemptKey string
	attemptDay string
	record     *RunRecord
	// saved is the run as saved on disk, nil when the fleet has no state
	// directory.
	saved *savedRun
	// transcripts is the run's transcript folder, nil when the fleet has no
	// state directory.
	transcripts *transcript.Run
	// interactive is the session of an interactive run, nil for others.
	interactive *interactiveSession
	// resumes is set when interactive had a run before.
	resumes bool
	// opened, when set, is closed once the run's Rex tab is open.
	opened chan struct{}
}

func (s *Server) prepare(ctx context.Context, req DispatchRequest) (*preparedRun, error) {
	agent, ok := s.agentConfig(req.Agent)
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

	err := agent.CheckSkills()
	if err == nil {
		err = agent.CheckIssuesIdentity()
	}
	var memoryMiB int
	if err == nil {
		memoryMiB, err = agent.MemoryMiB()
	}
	var keepOpen time.Duration
	if err == nil {
		keepOpen, err = agent.KeepOpenTime()
	}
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
		_, allowed, err := s.Quotas.TryConsume(req.Agent, agent.DailyCap)
		if err != nil {
			return nil, fmt.Errorf("check quota: %w", err)
		}
		if !allowed {
			return nil, fmt.Errorf("%w: agent %q reached dailyCap %d", ErrQuotaExceeded, req.Agent, agent.DailyCap)
		}
		if req.attemptKey != "" {
			// Taken before the attempt is counted, so if the day changes in
			// between, it isn't given back rather than taken off the wrong day.
			attemptDay = s.Quotas.Day()
			if _, _, err := s.Quotas.TryConsume(req.attemptKey, 0); err != nil {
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
		label = fmt.Sprintf("%s-%d", req.Agent, time.Now().Unix())
	}

	rec := &RunRecord{
		Label:     label,
		Agent:     req.Agent,
		Repo:      repo,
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
	s.recordStart(rec)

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
	}
	s.startGroupRun(ctx, p, req.itemURL, req.pullRequest)
	return p, nil
}

// proxyURL is the egress proxy that agent's microVMs go through.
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

// oauthMount is c's sign-in token mount, nil when it has none.
func oauthMount(c fleet.CLI) *runner.Mount {
	if c.OAuth == nil || c.OAuth.HostPath == "" || c.OAuth.GuestPath == "" {
		return nil
	}
	// Shared label: microVMs of the same agent mount the file at the same
	// time, so a private one would be taken from under the others.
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

// attemptsUsed reports whether agent already used its dailyAttempts on a work item.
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
	s.mu.Lock()
	out := *p.record
	s.mu.Unlock()
	return out, nil
}

// DispatchAsync validates, consumes quota, and runs an agent in the background.
func (s *Server) DispatchAsync(ctx context.Context, req DispatchRequest) (RunRecord, error) {
	p, err := s.prepare(ctx, req)
	if err != nil {
		return RunRecord{}, err
	}
	s.mu.Lock()
	initial := *p.record
	s.mu.Unlock()

	go s.execute(ctx, p)
	return initial, nil
}

func (s *Server) execute(ctx context.Context, p *preparedRun) {
	defer s.recordEnd(p.record)
	log := clog.FromContext(ctx)

	// The folder comes first, so even a run that fails before it boots has
	// the folder its record names.
	transcripts, done, err := s.openTranscripts(ctx, p)
	if err != nil {
		s.setupFailed(ctx, p, 1, err)
		return
	}
	defer done()

	// Saved before the run has any file, so a crash never leaves one that
	// can't be found.
	wait, err := saveHooks(p.hooks)
	if err != nil {
		s.setupFailed(ctx, p, 1, err)
		return
	}
	p.saved, err = s.saveNewRun(savedRun{
		Agent:         p.record.Agent,
		Repo:          p.repo,
		Label:         p.label,
		Issue:         p.issue,
		Group:         groupKey(p.group),
		ContainerName: p.record.ContainerName,
		StartedAt:     p.record.StartedAt,
		KeepOpen:      p.keepOpen,
		Interactive:   p.interactive != nil,
		Clone:         p.interactive == nil && p.workDir == "" && p.repo != "" && s.Worktrees != nil,
		Wait:          wait,
	})
	if err != nil {
		s.setupFailed(ctx, p, 1, err)
		return
	}
	defer s.runOver(ctx, p.saved)

	var ghToken string
	var extraEnv map[string]string
	if p.agent.STSIdentity != "" && p.repo != "" {
		if s.GitHubAuth == nil {
			s.setupFailed(ctx, p, 1, fmt.Errorf("agent %q sets stsIdentity %q but SPIRE GitHub auth is not configured", p.record.Agent, p.agent.STSIdentity))
			return
		}
		var err error
		ghToken, err = s.GitHubAuth.Token(ctx, p.repo, p.agent.STSIdentity)
		if err != nil {
			s.setupFailed(ctx, p, 1, fmt.Errorf("mint github token: %w", err))
			return
		}
		p.guestToken = ghToken
		extraEnv = map[string]string{
			"GH_TOKEN":            ghToken,
			"GIT_CONFIG_COUNT":    "1",
			"GIT_CONFIG_KEY_0":    "credential.https://github.com.helper",
			"GIT_CONFIG_VALUE_0":  "!gh auth git-credential",
			"GIT_AUTHOR_NAME":     "hl-agents[bot]",
			"GIT_AUTHOR_EMAIL":    "hl-agents[bot]@users.noreply.github.com",
			"GIT_COMMITTER_NAME":  "hl-agents[bot]",
			"GIT_COMMITTER_EMAIL": "hl-agents[bot]@users.noreply.github.com",
		}
	}

	workDir := p.workDir
	var cleanup func() error
	if p.interactive != nil {
		dir, done, err := s.openClone(ctx, p, ghToken)
		if err != nil {
			s.setupFailed(ctx, p, 1, err)
			return
		}
		workDir = dir
		defer func() {
			s.mu.Lock()
			started := p.record.SessionID != ""
			s.mu.Unlock()
			done(started)
		}()
	} else if workDir == "" {
		if p.repo != "" && s.Worktrees != nil {
			var err error
			if p.checkoutExisting {
				workDir, cleanup, err = s.Worktrees.PrepareBranch(ctx, p.repo, p.record.Agent, p.label, p.branch, ghToken)
			} else {
				workDir, cleanup, err = s.Worktrees.Prepare(ctx, p.repo, p.record.Agent, p.label, ghToken)
			}
			if err != nil {
				s.setupFailed(ctx, p, 1, err)
				return
			}
		} else {
			workDir = filepath.Join(s.Config.WorkDir, p.label)
			if err := os.MkdirAll(workDir, 0o750); err != nil {
				s.setupFailed(ctx, p, 1, err)
				return
			}
		}
	}
	if cleanup != nil {
		defer func() {
			if s.stopping() {
				return
			}
			if err := cleanup(); err != nil {
				log.Warn("cleanup worktree failed", "label", p.label, "err", err)
			}
		}()
	}

	oauth := oauthMount(p.cliConfig)

	opts := p.opts
	// p.opts has every tool the agent can get, but a run only gets those it needs.
	opts.MCPServers = nil
	var tools []tool.Tool
	var usageDir string
	if p.opts.UsagePlan != "" {
		usageDir = usage.Dir(s.Config.StateDir, p.opts.UsagePlan)
		if err := os.MkdirAll(usageDir, 0o750); err != nil {
			s.setupFailed(ctx, p, 1, err)
			return
		}
	}

	proxyURL := s.proxyURL(p.record.Agent)

	var questionDir string
	q := s.openQuestions(ctx, p, ghToken)
	if q != nil {
		defer q.close(ctx)
		questionDir = q.dir
		tools = append(tools, askquestion.Tool)
	}
	if len(tools) > 0 {
		opts.MCPServers = []harness.MCPServer{tool.Server(tools...)}
	}

	finishDir, err := s.openFinish(p)
	if err != nil {
		log.Warn("closing finished sessions is off for this run", "label", p.label, "err", err)
	}
	if finishDir != "" {
		defer s.removeRunFolder(ctx, finishDir)
		opts.FinishFile = runner.FinishGuestFile
	}

	skills, err := s.openSkills(p)
	if err != nil {
		s.setupFailed(ctx, p, 1, fmt.Errorf("write skills: %w", err))
		return
	}
	if skills != nil {
		defer s.removeRunFolder(ctx, skills.dir)
	}

	base := p.command
	if p.resumes && hasConversation(p.interactive.TranscriptDir) {
		base = append(slices.Clone(base), "--continue")
	}
	command, err := p.cli.Command(base, p.prompt, opts)
	if err != nil {
		s.setupFailed(ctx, p, 1, err)
		return
	}

	guestFiles, err := s.openGuestFiles(p, opts)
	if err != nil {
		s.setupFailed(ctx, p, 1, fmt.Errorf("write guest files: %w", err))
		return
	}
	if guestFiles != nil {
		defer s.removeRunFolder(ctx, guestFiles.dir)
	}

	var extras reconcile.Extras
	if p.hooks != nil {
		if extras, err = p.hooks.Before(ctx); err != nil {
			s.setupFailed(ctx, p, 1, err)
			return
		}
	}
	for _, folder := range extras.Folders {
		defer s.removeRunFolder(ctx, folder.HostPath)
	}

	var mounts []runner.Mount
	if oauth != nil {
		mounts = append(mounts, *oauth)
	}
	if usageDir != "" {
		mounts = append(mounts, runner.Mount{
			Name:      "usage folder",
			HostPath:  usageDir,
			GuestPath: usage.GuestDir,
			Relabel:   runner.RelabelShared,
		})
	}
	if questionDir != "" {
		mounts = append(mounts, runner.Mount{
			Name:      "question folder",
			HostPath:  questionDir,
			GuestPath: askquestion.GuestDir,
			Relabel:   runner.RelabelPrivate,
		})
	}
	for _, folder := range extras.Folders {
		mounts = append(mounts, runner.Mount{
			Name:      folder.Name,
			HostPath:  folder.HostPath,
			GuestPath: folder.GuestPath,
			Relabel:   runner.RelabelPrivate,
		})
	}
	if extraEnv == nil {
		extraEnv = extras.Env
	} else {
		maps.Copy(extraEnv, extras.Env)
	}
	if len(tools) > 0 {
		// Not relabeled: it's hl-agentd's own binary, and other runs mount it
		// at the same time.
		mounts = append(mounts, runner.Mount{
			Name:      "MCP tools",
			HostPath:  s.ToolBinary,
			GuestPath: tool.Binary,
			ReadOnly:  true,
			Relabel:   runner.RelabelNone,
		})
	}
	if finishDir != "" {
		mounts = append(mounts, runner.Mount{
			Name:      "finish folder",
			HostPath:  finishDir,
			GuestPath: runner.FinishGuestDir,
			Relabel:   runner.RelabelPrivate,
		})
	}
	if transcripts != nil {
		mounts = append(mounts, *transcripts)
	}
	mounts = append(mounts, skills.mounts()...)
	mounts = append(mounts, guestFiles.fileMounts()...)

	if p.saved != nil {
		// Again, since Before can change it.
		wait, err := saveHooks(p.hooks)
		if err != nil {
			s.setupFailed(ctx, p, 1, err)
			return
		}
		if wait == nil {
			wait = &savedWait{}
		}
		wait.TTL = p.ttl
		wait.CLI = p.record.CLI
		wait.Model = p.record.Model
		wait.TranscriptDir = p.record.TranscriptDir
		wait.QuestionDir = questionDir
		wait.FinishDir = finishDir
		wait.AttemptKey = p.attemptKey
		wait.AttemptDay = p.attemptDay
		p.saved.Folders = runFolders(questionDir, finishDir, extras.Folders, skills, guestFiles)
		p.saved.Wait = wait
		if err := s.saveRun(p.saved); err != nil {
			s.setupFailed(ctx, p, 1, err)
			return
		}
	}

	s.follow(ctx, p, q, func(asked <-chan struct{}) (runner.RunResult, error) {
		return s.Runner.Run(ctx, runner.RunRequest{
			Label:         p.label,
			Group:         p.group,
			Image:         p.cliConfig.Image,
			Command:       command,
			WorkDir:       workDir,
			MemoryMiB:     p.memoryMiB,
			Network:       s.Config.Network,
			ProxyURL:      proxyURL,
			TTL:           p.ttl,
			KeepOpen:      p.keepOpen,
			Mounts:        mounts,
			ExtraEnv:      extraEnv,
			FinishDir:     finishDir,
			Close:         asked,
			ContainerName: p.record.ContainerName,
			OnStart:       func(tab runner.Tab) { s.tabOpened(ctx, p, tab) },
		})
	})
}

// follow has wait wait for p's run, posts its question and records its result.
// wait closes the run's tab once its channel is closed. A run that's still
// going when hl-agentd stops is left for the next start to pick up.
func (s *Server) follow(ctx context.Context, p *preparedRun, q *questionRun, wait func(asked <-chan struct{}) (runner.RunResult, error)) {
	log := clog.FromContext(ctx)
	var asked <-chan struct{}
	stopWatch := func(bool) {}
	if q != nil {
		// Once the question is posted, the tab closes without waiting
		// for the agent to be seen finished: it has nothing left to do.
		asked = q.asked
		stopWatch = q.start(ctx, s.questionPoll)
	}
	res, err := wait(asked)
	left := ctx.Err() != nil && s.stopping()
	stopWatch(!left)
	if left {
		log.Info("hl-agentd is stopping, leaving run to its next start", "agent", p.record.Agent, "label", p.label)
		return
	}

	p.saved.setEnded(res, q != nil && q.posted())
	s.mu.Lock()
	p.record.SessionID = res.SessionID
	p.record.WindowID = res.WindowID
	p.record.BlockID = res.BlockID
	s.mu.Unlock()

	if errors.Is(err, runner.ErrNotStarted) {
		s.setupFailed(ctx, p, res.ExitCode, err)
		return
	}
	// The agent may have done some work, so the attempt counts.
	s.started(p.record.Agent)
	defer s.findPullRequest(ctx, p)

	if q != nil && q.posted() {
		// The agent asked its question and stopped, which is how a run that
		// needs an answer ends, whatever its exit code or the tab being
		// closed.
		log.Info("run ended after its question", "agent", p.record.Agent, "label", p.label, "exitCode", res.ExitCode)
		s.afterRun(ctx, p, reconcile.Succeeded)
		s.finish(ctx, p, "succeeded", 0, nil)
		return
	}
	if res.Closed {
		// Closing ends the process with an error of its own, but the agent
		// was done.
		log.Info("closed tab of finished agent", "agent", p.record.Agent, "label", p.label, "after", p.keepOpen.String())
		s.afterRun(ctx, p, reconcile.Succeeded)
		s.finish(ctx, p, "succeeded", 0, nil)
		return
	}
	if err != nil || res.ExitCode != 0 {
		s.afterRun(ctx, p, reconcile.Failed)
		s.finish(ctx, p, "failed", res.ExitCode, err)
		return
	}
	s.afterRun(ctx, p, reconcile.Succeeded)
	s.finish(ctx, p, "succeeded", 0, nil)
}

// openFinish creates p's finish folder, private to its run, or returns ""
// when p is interactive. It needs the fleet's state directory.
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

func (s *Server) recordStart(rec *RunRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running == nil {
		s.running = map[string]int{}
	}
	s.running[rec.Agent]++
	s.runs = append(s.runs, rec)
	if len(s.runs) > maxRunHistory {
		s.runs = s.runs[len(s.runs)-maxRunHistory:]
	}
}

func (s *Server) recordEnd(rec *RunRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[rec.Agent] > 0 {
		s.running[rec.Agent]--
	}
}

func (s *Server) finish(ctx context.Context, p *preparedRun, status string, exitCode int, err error) {
	now := time.Now().UTC()
	rec := p.record
	s.mu.Lock()
	rec.Status = status
	rec.ExitCode = exitCode
	rec.FinishedAt = &now
	if err != nil {
		rec.Error = err.Error()
	}
	s.mu.Unlock()
	s.saveGroupRun(ctx, p)
}

func (s *Server) isRunning(agent string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[agent] > 0
}

func (s *Server) beginSweep(agent string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[agent] > 0 || s.sweeping[agent] {
		return false
	}
	if s.sweeping == nil {
		s.sweeping = map[string]bool{}
	}
	s.sweeping[agent] = true
	return true
}

func (s *Server) endSweep(agent string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sweeping, agent)
}
