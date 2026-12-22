package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/statefile"
	"github.com/pdeslaur/hl-agents/internal/transcript"
	"github.com/pdeslaur/hl-agents/internal/usage"
)

// runCheckInterval is how often the runs whose microVM is still there are
// looked at.
const runCheckInterval = time.Minute

// cleanupTimeout bounds closing one run's tab and removing its container.
const cleanupTimeout = 30 * time.Second

// savedRun is what it takes to pick a run up or clean up after it. It's on disk from before
// the run has any file until its microVM and tab are gone. It never has a secret.
type savedRun struct {
	Agent string `json:"agent"`
	Repo  string `json:"repo,omitempty"`
	Label string `json:"label"`
	// Issue is the issue the run works on, zero when it isn't on one.
	Issue int `json:"issue,omitempty"`
	// Group is the key of the run's group, empty when it has none.
	Group         string `json:"group,omitempty"`
	ContainerName string `json:"containerName"`
	// SessionID is empty until the run's Rex tab is open.
	SessionID string `json:"sessionId,omitempty"`
	// WindowID is the run's tab, empty when the run has the session to itself.
	WindowID  string    `json:"windowId,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	// EndsAt is when the run reaches its ttl, zero until its Rex tab is open.
	EndsAt time.Time `json:"endsAt,omitzero"`
	// KeepOpen is how long the tab stays open once the agent exits.
	KeepOpen time.Duration `json:"keepOpen,omitempty"`
	// Ended is set once the agent is done or the run reached its ttl, so its
	// microVM has to go. Its tab goes too, at CloseAt if that's set.
	Ended   bool      `json:"ended,omitempty"`
	CloseAt time.Time `json:"closeAt,omitzero"`
	// Interactive runs outlive hl-agentd, and keep their clone.
	Interactive bool `json:"interactive,omitempty"`
	// Clone is set while the run has a clone to delete.
	Clone bool `json:"clone,omitempty"`
	// Folders are the run's temporary folders.
	Folders []string `json:"folders,omitempty"`
	// Wait is nil once the run is over, and for a run that's never picked up.
	// Until the run's folders are ready, it only has Steps.
	Wait *savedWait `json:"wait,omitempty"`

	// going is set until this process is done with the run. Server.mu guards
	// it.
	going bool
	// interrupted is set for a run that an earlier hl-agentd left, unless it's
	// interactive.
	interrupted bool
	// started is set once the microVM was seen. One that's missing before then
	// may still be pulling its image.
	started bool
	// warned is set once a failed cleanup was logged.
	warned bool
	// steps are the trigger's steps of a run that an earlier hl-agentd left,
	// nil once it's picked up.
	steps reconcile.Steps
}

// savedWait is what it takes to wait on a run again and record its result.
type savedWait struct {
	// BlockID and OpenedAt, which the TTL counts from, are empty until the
	// run's Rex tab is open.
	BlockID       string        `json:"blockId,omitempty"`
	OpenedAt      time.Time     `json:"openedAt,omitzero"`
	TTL           time.Duration `json:"ttl"`
	CLI           string        `json:"cli,omitempty"`
	Model         string        `json:"model,omitempty"`
	TranscriptDir string        `json:"transcriptDir,omitempty"`
	QuestionDir   string        `json:"questionDir,omitempty"`
	FinishDir     string        `json:"finishDir,omitempty"`
	AttemptKey    string        `json:"attemptKey,omitempty"`
	AttemptDay    string        `json:"attemptDay,omitempty"`
	// CloseAfter is what an hl-agentd that didn't save KeepOpen saved instead.
	CloseAfter time.Duration `json:"closeAfter,omitempty"`
	// Steps is the JSON object with the trigger's own keys, saved next to the
	// keys above. Once read, it has those too.
	Steps json.RawMessage `json:"-"`
}

func (w savedWait) MarshalJSON() ([]byte, error) {
	type plain savedWait
	raw, err := json.Marshal(plain(w))
	if err != nil || w.Steps == nil {
		return raw, err
	}
	var all map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(w.Steps, &all), json.Unmarshal(raw, &all)); err != nil {
		return nil, err
	}
	return json.Marshal(all)
}

func (w *savedWait) UnmarshalJSON(raw []byte) error {
	type plain savedWait
	if err := json.Unmarshal(raw, (*plain)(w)); err != nil {
		return err
	}
	w.Steps = slices.Clone(raw)
	return nil
}

func (r *savedRun) tab() runner.Tab {
	tab := runner.Tab{SessionID: r.SessionID, WindowID: r.WindowID}
	if r.Wait != nil {
		tab.BlockID = r.Wait.BlockID
	}
	return tab
}

// logAttrs names the run in the log.
func (r *savedRun) logAttrs(more ...any) []any {
	attrs := []any{"agent", r.Agent, "label", r.Label}
	if r.Repo != "" {
		attrs = append(attrs, "repo", r.Repo)
	}
	if r.Issue > 0 {
		attrs = append(attrs, "issue", r.Issue)
	}
	return append(attrs, more...)
}

// setEnded records how the run ended, if res tells. A run that asked has
// nothing left to do. A nil run is ignored.
func (r *savedRun) setEnded(res runner.RunResult, asked bool) {
	if r == nil {
		return
	}
	r.Ended = res.Closed || res.Exited || res.TimedOut || asked
	if res.Exited && !asked {
		r.setExited()
	}
}

func (r *savedRun) setExited() {
	r.Ended = true
	if r.KeepOpen > 0 {
		r.CloseAt = time.Now().Add(r.KeepOpen).UTC()
	}
}

func (s *Server) savedRunsRoot() string {
	return filepath.Join(s.Config.StateDir, "runs")
}

func (s *Server) savedRunFile(container string) string {
	return filepath.Join(s.savedRunsRoot(), container+".json")
}

// EnvDir returns the folder for the files that hand runs their environment,
// GitHub token included.
func EnvDir(stateDir string) string {
	return filepath.Join(stateDir, "env")
}

// tempRoots returns the folders that hold each run's temporary folders.
func tempRoots(stateDir string) []string {
	return append(triggerRoots(stateDir),
		filepath.Join(stateDir, "finish"),
		filepath.Join(stateDir, "skills"),
		filepath.Join(stateDir, "files"),
		filepath.Join(questionsRoot(stateDir), "runs"),
		usage.Dir(stateDir, usage.PlanGoogle),
	)
}

// runFolders lists the temporary folders of a run, without those it doesn't
// have.
func runFolders(questionDir, finishDir string, extra []reconcile.Folder, skills *runSkills, files *runFiles) []string {
	dirs := []string{questionDir, finishDir}
	for _, folder := range extra {
		dirs = append(dirs, folder.HostPath)
	}
	if skills != nil {
		dirs = append(dirs, skills.dir)
	}
	if files != nil {
		dirs = append(dirs, files.dir)
	}
	return slices.DeleteFunc(dirs, func(d string) bool { return d == "" })
}

// saveNewRun saves run as going, or returns nil when the fleet has no state
// directory. Call runOver once it's over.
func (s *Server) saveNewRun(run savedRun) (*savedRun, error) {
	if s.Config.StateDir == "" {
		return nil, nil
	}
	run.going = true
	if err := s.saveRun(&run); err != nil {
		return nil, err
	}
	s.keepRun(&run)
	return &run, nil
}

func (s *Server) saveRun(run *savedRun) error {
	if err := statefile.WriteJSON(s.savedRunFile(run.ContainerName), run, 0o700, 0o600); err != nil {
		return fmt.Errorf("save run: %w", err)
	}
	return nil
}

func (s *Server) keepRun(run *savedRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.savedRuns == nil {
		s.savedRuns = map[string]*savedRun{}
	}
	s.savedRuns[run.ContainerName] = run
}

// stopping reports whether hl-agentd is stopping. Runs then leave their files:
// their agents may still be working, and the next start picks them up.
func (s *Server) stopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Config.StateDir != "" && s.schedCtx != nil && s.schedCtx.Err() != nil
}

// removeRunFolder deletes a temporary folder of a run that's over, unless
// hl-agentd is stopping. os.RemoveAll doesn't follow symlinks.
func (s *Server) removeRunFolder(ctx context.Context, dir string) {
	if s.stopping() {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		clog.FromContext(ctx).Warn("remove run folder failed", "dir", dir, "err", err)
	}
}

// runOver forgets run, whose files are deleted, if its microVM is gone too.
// Otherwise, such as for a run whose starter stopped waiting, checkRuns removes
// the microVM later. A nil run is ignored.
func (s *Server) runOver(ctx context.Context, run *savedRun) {
	if run == nil || s.stopping() {
		return
	}
	run.Clone, run.Folders, run.Wait = false, nil, nil
	if err := s.removeEnvFiles(run); err != nil {
		clog.FromContext(ctx).Warn("delete run's environment failed", run.logAttrs("err", err)...)
	}
	// The run's context can be done, such as when the person who started it
	// stopped waiting.
	if s.endRun(context.WithoutCancel(ctx), run) {
		return
	}
	if err := s.saveRun(run); err != nil {
		clog.FromContext(ctx).Warn("save run failed", run.logAttrs("err", err)...)
	}
	s.mu.Lock()
	// ctx can be that of a request.
	serverCtx := s.schedCtx
	run.going = !run.CloseAt.IsZero()
	s.mu.Unlock()
	if !run.CloseAt.IsZero() {
		s.closeOnTime(serverCtx, run)
	}
}

// closeOnTime ends run, whose agent has exited, at its CloseAt. It takes the
// run over from checkRuns, which would be up to a minute late.
func (s *Server) closeOnTime(ctx context.Context, run *savedRun) {
	s.mu.Lock()
	run.going = true
	s.mu.Unlock()
	go func() {
		for {
			wait := runCheckInterval
			if left := time.Until(run.CloseAt); left > 0 {
				wait = min(wait, left)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if s.endRun(ctx, run) {
				clog.FromContext(ctx).Info("closed tab of agent that exited", run.logAttrs("session", run.SessionID, "after", run.KeepOpen.String())...)
				return
			}
		}
	}()
}

// canCleanUp reports whether s can close tabs and remove containers.
func (s *Server) canCleanUp() bool {
	return s.SessionOpen != nil && s.TabOpen != nil && s.CloseTab != nil && s.RemoveContainer != nil && s.Containers != nil
}

// endRun removes run's microVM and files and forgets it, and reports whether
// it did. It leaves everything as it is while the agent may still work.
func (s *Server) endRun(ctx context.Context, run *savedRun) bool {
	if s.canCleanUp() {
		ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
		defer cancel()
		gone, err := s.endMicroVM(ctx, run)
		if err != nil {
			if !run.warned {
				clog.FromContext(ctx).Error("clean up after run failed, trying again every "+runCheckInterval.String(),
					run.logAttrs("session", run.SessionID, "container", run.ContainerName, "err", err)...)
			}
			run.warned = true
			return false
		}
		if !gone {
			return false
		}
	}
	s.forgetRun(ctx, run)
	return true
}

// endMicroVM reports whether run's microVM is gone, removing it if it should
// be.
func (s *Server) endMicroVM(ctx context.Context, run *savedRun) (gone bool, _ error) {
	switch {
	case run.SessionID == "":
		// hl-agentd stopped waiting before it knew the session.
	case time.Now().Before(run.CloseAt):
		return false, s.RemoveContainer(ctx, run.ContainerName)
	case run.Ended, run.interrupted:
		if err := s.CloseTab(ctx, run.tab()); err != nil {
			return false, err
		}
	default:
		open, err := s.TabOpen(ctx, run.tab())
		if err != nil {
			return false, err
		}
		if !open {
			break
		}
		names, err := s.Containers(ctx)
		if err != nil {
			return false, err
		}
		exists := slices.Contains(names, run.ContainerName)
		run.started = run.started || exists
		timeUp := !run.EndsAt.IsZero() && !time.Now().Before(run.EndsAt)
		if run.started && !exists && !run.Interactive {
			run.setExited()
			if !run.CloseAt.IsZero() {
				return false, nil
			}
		} else if !timeUp {
			return false, nil
		}
		if err := s.CloseTab(ctx, run.tab()); err != nil {
			return false, err
		}
	}
	if err := s.RemoveContainer(ctx, run.ContainerName); err != nil {
		return false, err
	}
	return true, nil
}

// forgetRun deletes what's left of run's files, then the saved run. A run that
// was never picked up has failed.
func (s *Server) forgetRun(ctx context.Context, run *savedRun) {
	callAfter(ctx, run.steps, reconcile.End{Result: reconcile.Failed})
	log := clog.FromContext(ctx)
	var errs []error
	for _, dir := range run.Folders {
		errs = append(errs, os.RemoveAll(dir))
	}
	if run.Clone && s.Worktrees != nil {
		errs = append(errs, s.Worktrees.Remove(run.Agent, run.Label))
	}
	errs = append(errs, s.removeEnvFiles(run))
	if err := errors.Join(errs...); err != nil {
		log.Warn("delete run's files failed", run.logAttrs("err", err)...)
	}
	if err := os.Remove(s.savedRunFile(run.ContainerName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("delete saved run failed", run.logAttrs("err", err)...)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.savedRuns, run.ContainerName)
	delete(s.heldRuns, run.ContainerName)
}

func (s *Server) removeEnvFiles(run *savedRun) error {
	return removeEntries(EnvDir(s.Config.StateDir), func(name string) bool {
		return !strings.HasPrefix(name, run.ContainerName+"-")
	})
}

// removeEntries deletes what's in dir, except the names that keep returns true
// for. A missing dir is empty.
func removeEntries(dir string, keep func(name string) bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !keep(e.Name()) {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// held reports whether an interrupted run of agent on label isn't cleaned up
// yet, so its agent may still be working.
func (s *Server) held(agent, label string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name := range s.heldRuns {
		if transcript.ContainerOf(name, agent, label) {
			return true
		}
	}
	return false
}

func (s *Server) hold(container string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.heldRuns == nil {
		s.heldRuns = map[string]bool{}
	}
	s.heldRuns[container] = true
}

// readRuns returns the saved runs it can read. unreadable has the container
// names of the others, and err says why.
func (s *Server) readRuns() (runs []*savedRun, unreadable []string, err error) {
	entries, err := os.ReadDir(s.savedRunsRoot())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read saved runs: %w", err)
	}
	var errs []error
	for _, e := range entries {
		// Others are temporary files that a crash left half-written.
		container, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		run, err := readRun(s.savedRunFile(container), container)
		if err == nil {
			err = s.readSteps(run)
		}
		if err != nil {
			unreadable = append(unreadable, container)
			errs = append(errs, err)
			continue
		}
		runs = append(runs, run)
	}
	return runs, unreadable, errors.Join(errs...)
}

func readRun(file, container string) (*savedRun, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read saved run: %w", err)
	}
	var run savedRun
	if err := json.Unmarshal(raw, &run); err != nil {
		return nil, fmt.Errorf("parse saved run %s: %w", file, err)
	}
	if run.ContainerName != container || !transcript.ContainerOf(container, run.Agent, run.Label) {
		return nil, fmt.Errorf("saved run %s doesn't match its file name", file)
	}
	return &run, nil
}

// readSteps restores the trigger's steps of run, if it has any.
func (s *Server) readSteps(run *savedRun) error {
	if run.Wait == nil {
		return nil
	}
	// The run ends without a config when its agent is gone.
	agent, ok := s.agentConfig(run.Agent)
	if !ok {
		agent = s.Config.Outdated[run.Agent]
	}
	restore := s.restoreSteps
	if restore == nil {
		restore = s.stepsFrom
	}
	var err error
	if run.steps, err = restore(run.Agent, agent, run.Repo, run.Wait.Steps); err != nil {
		return fmt.Errorf("parse saved run %s: %w", s.savedRunFile(run.ContainerName), err)
	}
	return nil
}

// RestoreRuns picks up the runs that an earlier hl-agentd left, and cleans up
// after those that it can't: it closes their tabs, removes their microVMs
// and deletes their files. Interactive runs that are still open are only closed
// at their ttl. Call it before anything can start a run.
//
// It deletes nothing when a saved run can't be read, since that run's agent
// may still be using any of the files.
func (s *Server) RestoreRuns(ctx context.Context) {
	if s.Config.StateDir == "" || !s.canCleanUp() {
		return
	}
	// Picked-up runs already need it to tell that hl-agentd is stopping.
	s.mu.Lock()
	s.schedCtx = ctx
	s.mu.Unlock()

	log := clog.FromContext(ctx)
	saved, unreadable, err := s.readRuns()
	var runs, unsure []*savedRun
	going := map[string]bool{}
	for _, run := range saved {
		if !run.CloseAt.IsZero() {
			s.keepRun(run)
			if !s.endRun(ctx, run) {
				s.closeOnTime(ctx, run)
			}
			continue
		}
		follow, err := s.pickUp(ctx, run)
		if err == nil {
			// Last, so that a run that ends doesn't race with the cleanup.
			defer func() { go follow() }()
			going[run.ContainerName] = true
			continue
		}
		if !run.Interactive {
			run.interrupted = true
			s.hold(run.ContainerName)
		}
		if errors.Is(err, errRexUnavailable) {
			log.Error("can't tell if run is still going, trying again every "+runCheckInterval.String(), run.logAttrs("session", run.SessionID, "err", err)...)
			unsure = append(unsure, run)
			going[run.ContainerName] = true
			continue
		}
		if run.interrupted {
			log.Warn("run interrupted by a restart", run.logAttrs("session", run.SessionID, "startedAt", run.StartedAt.Format(time.RFC3339), "reason", err)...)
		}
		runs = append(runs, run)
	}
	s.interruptGroupRuns(ctx, going)
	if err != nil {
		for _, container := range unreadable {
			s.hold(container)
		}
		log.Error("not cleaning up interrupted runs: fix or delete the saved runs that can't be read, then restart hl-agentd", "err", err)
		return
	}
	for _, run := range unsure {
		s.keepRun(run)
	}
	for _, run := range runs {
		s.keepRun(run)
		s.endRun(ctx, run)
	}
	if err := s.removeStrays(ctx); err != nil {
		log.Error("not deleting files that no saved run accounts for", "err", err)
	}
}

var errRexUnavailable = errors.New("can't reach Rex")

// pickUp takes over a run that an earlier hl-agentd left, and returns the
// function that follows it to its end. Its error says why it can't, and is
// errRexUnavailable when trying again later can help.
func (s *Server) pickUp(ctx context.Context, run *savedRun) (follow func(), _ error) {
	if run.SessionID == "" || run.Wait == nil || s.SessionAlive == nil || s.WaitRun == nil {
		return nil, errors.New("there's nothing to wait on")
	}
	run.EndsAt = run.Wait.OpenedAt.Add(run.Wait.TTL)
	if run.Wait.CloseAfter > 0 {
		run.KeepOpen = run.Wait.CloseAfter
	}
	checkCtx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	alive, err := s.SessionAlive(checkCtx, run.SessionID, run.Wait.OpenedAt)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRexUnavailable, err)
	}
	if !alive {
		return nil, errors.New("its session is gone")
	}
	agent, ok := s.agentConfig(run.Agent)
	if !ok {
		// Its microVM already has its CLI, so it can go on.
		agent, ok = s.Config.Outdated[run.Agent]
	}
	if !ok {
		return nil, fmt.Errorf("%w %q", errUnknownAgent, run.Agent)
	}
	var is *interactiveSession
	if run.Interactive {
		if is, err = s.loadInteractive(run.Agent, run.Label); err != nil {
			return nil, err
		}
		if is == nil {
			return nil, errors.New("its interactive session isn't saved")
		}
	}
	var clone string
	if run.Clone || run.Interactive {
		if clone, err = s.Worktrees.Reuse(run.Agent, run.Label); err != nil {
			return nil, err
		}
	}

	p := &preparedRun{
		agent:       agent,
		repo:        run.Repo,
		label:       run.Label,
		keepOpen:    run.KeepOpen,
		issue:       run.Issue,
		steps:       run.steps,
		attemptKey:  run.Wait.AttemptKey,
		attemptDay:  run.Wait.AttemptDay,
		saved:       run,
		interactive: is,
		record: &RunRecord{
			Label:         run.Label,
			Agent:         run.Agent,
			Repo:          run.Repo,
			Status:        "running",
			SessionID:     run.SessionID,
			WindowID:      run.WindowID,
			BlockID:       run.Wait.BlockID,
			StartedAt:     run.StartedAt,
			CLI:           run.Wait.CLI,
			Model:         run.Wait.Model,
			TranscriptDir: run.Wait.TranscriptDir,
			ContainerName: run.ContainerName,
		},
	}
	if run.Group != "" {
		p.group = &runner.Group{Key: run.Group}
	}
	run.interrupted, run.steps = false, nil
	s.mu.Lock()
	run.going = true
	delete(s.heldRuns, run.ContainerName)
	s.mu.Unlock()
	s.keepRun(run)
	s.recordStart(p.record)
	s.saveGroupRun(ctx, p)
	s.holdTranscripts(p.record.TranscriptDir)
	clog.FromContext(ctx).Info("picked up run after a restart", run.logAttrs("session", run.SessionID, "startedAt", run.StartedAt.Format(time.RFC3339), "cli", p.record.CLI)...)
	return func() { s.followPickedUp(ctx, p, clone) }, nil
}

// followPickedUp is what execute does once a run has started. clone is the
// run's clone, empty when it has none.
func (s *Server) followPickedUp(ctx context.Context, p *preparedRun, clone string) {
	defer s.recordEnd(p.record)
	defer s.closeTranscripts(ctx, p.label, p.record.TranscriptDir)
	run, wait, folders := p.saved, p.saved.Wait, p.saved.Folders
	defer s.runOver(ctx, run)
	if clone != "" {
		defer s.closeClone(ctx, p, clone)
	}
	defer func() {
		for _, dir := range folders {
			s.removeRunFolder(ctx, dir)
		}
	}()

	tab := run.tab()
	q := s.reopenQuestions(ctx, p, wait.QuestionDir)
	s.follow(ctx, p, q, func(asked <-chan struct{}) (runner.RunResult, error) {
		return s.WaitRun(ctx, tab, runner.RunRequest{
			// Rex refuses a wait that isn't positive. This still gets the
			// result of an agent that ended before its time limit.
			TTL:           max(time.Until(run.EndsAt), time.Second),
			KeepOpen:      run.KeepOpen,
			FinishDir:     wait.FinishDir,
			Close:         asked,
			ContainerName: run.ContainerName,
		})
	})

	s.mu.Lock()
	rec := *p.record
	s.mu.Unlock()
	if rec.Status != "running" {
		attrs := run.logAttrs("status", rec.Status, "exit", rec.ExitCode)
		if rec.Error != "" {
			attrs = append(attrs, "err", rec.Error)
		}
		clog.FromContext(ctx).Info("picked-up run completed", append(attrs, "cli", rec.CLI)...)
	}
}

// closeClone lets go of the clone of a picked-up run, and deletes it unless
// the run is interactive.
func (s *Server) closeClone(ctx context.Context, p *preparedRun, clone string) {
	if s.stopping() {
		return
	}
	s.Worktrees.Release(clone)
	var err error
	if p.interactive != nil {
		err = s.saveInteractive(p.interactive)
	} else {
		err = s.Worktrees.Remove(p.record.Agent, p.label)
	}
	if err != nil {
		clog.FromContext(ctx).Warn("close clone failed", "label", p.label, "err", err)
	}
}

// removeStrays removes the microVMs and temporary files that no saved run
// accounts for, such as those of an hl-agentd that didn't save its runs. It
// deletes no file unless it's sure that no microVM uses it.
func (s *Server) removeStrays(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	sessions, err := s.readInteractives()
	if err != nil {
		return err
	}
	var open []*interactiveSession
	for _, is := range sessions {
		if is.SessionID == "" {
			continue
		}
		isOpen, err := s.SessionOpen(ctx, is.SessionID)
		if err != nil {
			return err
		}
		if isOpen {
			open = append(open, is)
		}
	}
	names, err := s.Containers(ctx)
	if err != nil {
		return err
	}

	s.mu.Lock()
	var kept []*savedRun
	for _, run := range s.savedRuns {
		kept = append(kept, run)
	}
	s.mu.Unlock()

	var errs []error
	for _, name := range names {
		if !transcript.IsContainerName(name) ||
			slices.ContainsFunc(kept, func(r *savedRun) bool { return r.ContainerName == name }) ||
			slices.ContainsFunc(open, func(is *interactiveSession) bool { return transcript.ContainerOf(name, is.Agent, is.Label) }) {
			continue
		}
		if err := s.RemoveContainer(ctx, name); err != nil {
			errs = append(errs, fmt.Errorf("remove container %s: %w", name, err))
			continue
		}
		clog.FromContext(ctx).Info("removed the microVM of an earlier run", "container", name)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	for _, root := range tempRoots(s.Config.StateDir) {
		errs = append(errs, removeEntries(root, func(name string) bool {
			return slices.ContainsFunc(kept, func(r *savedRun) bool { return slices.Contains(r.Folders, filepath.Join(root, name)) }) ||
				slices.ContainsFunc(open, func(is *interactiveSession) bool { return strings.HasPrefix(name, is.Label+"-") })
		}))
	}
	errs = append(errs, removeEntries(EnvDir(s.Config.StateDir), func(name string) bool {
		return slices.ContainsFunc(kept, func(r *savedRun) bool { return strings.HasPrefix(name, r.ContainerName+"-") })
	}))
	return errors.Join(errs...)
}

// StartRunCheck calls checkRuns every runCheckInterval, until ctx is done.
func (s *Server) StartRunCheck(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(runCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.checkRuns(ctx)
			}
		}
	}()
}

// checkRuns ends the runs that this process no longer waits on once their
// tab has closed or they reach their ttl, and tries again to pick up or
// clean up after the runs that an earlier hl-agentd left.
func (s *Server) checkRuns(ctx context.Context) {
	s.mu.Lock()
	var runs []*savedRun
	for _, run := range s.savedRuns {
		if !run.going {
			runs = append(runs, run)
		}
	}
	s.mu.Unlock()
	for _, run := range runs {
		if run.Wait != nil {
			follow, err := s.pickUp(ctx, run)
			if err == nil {
				go follow()
				continue
			}
			if errors.Is(err, errRexUnavailable) {
				continue
			}
			s.interruptGroupRun(ctx, run)
		}
		if s.endRun(ctx, run) {
			clog.FromContext(ctx).Info("cleaned up after run", run.logAttrs("container", run.ContainerName)...)
		} else if !run.CloseAt.IsZero() {
			if err := s.saveRun(run); err != nil {
				clog.FromContext(ctx).Warn("save run failed", run.logAttrs("err", err)...)
			}
			s.closeOnTime(ctx, run)
		}
	}
}
