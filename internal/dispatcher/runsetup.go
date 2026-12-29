package dispatcher

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/githubauth"
	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/usage"
)

// runSetup is what the steps before a run get ready for its microVM.
type runSetup struct {
	s *Server
	p *preparedRun

	workDir     string
	opts        harness.Options
	command     []string
	env         map[string]string
	transcripts *runner.Mount
	// conversations is nil when the CLI needs no folder but the transcripts' to resume.
	conversations *runner.Mount
	finishDir     string
	mounts        []runner.Mount
	// folders are the temporary folders, saved so that a restart can delete them.
	folders  []string
	cleanups []func()
}

func newRunSetup(s *Server, p *preparedRun) *runSetup {
	r := &runSetup{s: s, p: p, opts: p.opts}
	// p.opts has every tool the agent can get, but a run only gets those it needs.
	r.opts.MCPServers = nil
	return r
}

// steps stops at the first step that fails. A step registers its cleanup as soon as there's something to clean up.
func (r *runSetup) steps(ctx context.Context) error {
	for _, step := range []func(context.Context) error{
		// First, so even a run that fails before it boots has the folder its record names.
		r.openTranscripts,
		// Before the interactive session is saved, since it names the folder.
		r.openConversations,
		// Before the run has any file, so a crash never leaves one that can't be found.
		r.save,
		r.mintToken,
		r.openWorkDir,
		r.mountSignIn,
		r.openUsage,
		r.askTrigger,
		r.openFinish,
		r.mountTranscripts,
		r.openSkills,
		r.buildCommand,
		r.openGuestFiles,
		r.saveReady,
	} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

// onCleanUp has cleanUp call f, before what was registered earlier.
func (r *runSetup) onCleanUp(f func()) {
	r.cleanups = append(r.cleanups, f)
}

// cleanUp undoes the steps, last one first. Call it once the outcome is recorded: that needs the reconcilers' folders.
func (r *runSetup) cleanUp() {
	for _, f := range r.cleanups {
		defer f()
	}
}

// addFolder has the run's temporary folder dir deleted once the run is over.
func (r *runSetup) addFolder(ctx context.Context, dir string) {
	r.folders = append(r.folders, dir)
	r.onCleanUp(func() { r.s.removeRunFolder(ctx, dir) })
}

func (r *runSetup) openTranscripts(ctx context.Context) error {
	mount, done, err := r.s.openTranscripts(ctx, r.p)
	if err != nil {
		return err
	}
	r.transcripts = mount
	r.onCleanUp(done)
	return nil
}

func (r *runSetup) openConversations(ctx context.Context) error {
	mount, done, err := r.s.openConversations(ctx, r.p, r.transcripts)
	if err != nil {
		return err
	}
	r.conversations = mount
	r.onCleanUp(done)
	return nil
}

func (r *runSetup) save(ctx context.Context) error {
	s, p := r.s, r.p
	wait, err := saveHooks(p.hooks)
	if err != nil {
		return err
	}
	p.saved, err = s.saveNewRun(savedRun{
		Agent:         p.record.Agent,
		Repo:          p.repo,
		Label:         p.label,
		Issue:         p.issue,
		Work:          p.record.Work,
		Group:         groupKey(p.group),
		ContainerName: p.record.ContainerName,
		StartedAt:     p.record.StartedAt,
		KeepOpen:      p.keepOpen,
		Interactive:   p.interactive != nil,
		Clone:         p.interactive == nil && p.workDir == "" && p.repo != "" && s.Worktrees != nil,
		Wait:          wait,
	})
	if err != nil {
		return err
	}
	r.onCleanUp(func() { s.runOver(ctx, p.saved) })
	return nil
}

func (r *runSetup) mintToken(ctx context.Context) error {
	s, p := r.s, r.p
	if p.agent.STSIdentity == "" || p.repo == "" {
		return nil
	}
	if s.GitHubAuth == nil {
		return fmt.Errorf("agent %q sets stsIdentity %q but SPIRE GitHub auth is not configured", p.record.Agent, p.agent.STSIdentity)
	}
	token, err := s.GitHubAuth.Token(ctx, githubauth.TokenRequest{Agent: p.record.Agent, Repo: p.repo, Identity: p.agent.STSIdentity})
	if err != nil {
		return fmt.Errorf("mint github token: %w", err)
	}
	p.guestToken = token
	r.env = map[string]string{
		"GH_TOKEN":            token,
		"GIT_CONFIG_COUNT":    "1",
		"GIT_CONFIG_KEY_0":    "credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_0":  "!gh auth git-credential",
		"GIT_AUTHOR_NAME":     "hl-agents[bot]",
		"GIT_AUTHOR_EMAIL":    "hl-agents[bot]@users.noreply.github.com",
		"GIT_COMMITTER_NAME":  "hl-agents[bot]",
		"GIT_COMMITTER_EMAIL": "hl-agents[bot]@users.noreply.github.com",
	}
	return nil
}

func (r *runSetup) openWorkDir(ctx context.Context) error {
	s, p := r.s, r.p
	switch {
	case p.interactive != nil:
		return r.openInteractiveClone(ctx)
	case p.workDir != "":
		r.workDir = p.workDir
		return nil
	case p.repo != "" && s.Worktrees != nil:
		return r.openClone(ctx)
	default:
		r.workDir = filepath.Join(s.Config.WorkDir, p.label)
		return os.MkdirAll(r.workDir, 0o750)
	}
}

func (r *runSetup) openInteractiveClone(ctx context.Context) error {
	s, p := r.s, r.p
	dir, done, err := s.openClone(ctx, p, p.guestToken)
	if err != nil {
		return err
	}
	r.workDir = dir
	r.onCleanUp(func() {
		done(s.runs.copyOf(p.record).SessionID != "")
	})
	return nil
}

func (r *runSetup) openClone(ctx context.Context) error {
	s, p := r.s, r.p
	var remove func() error
	var err error
	if p.checkoutExisting {
		r.workDir, remove, err = s.Worktrees.PrepareBranch(ctx, p.repo, p.record.Agent, p.label, p.branch, p.guestToken)
	} else {
		r.workDir, remove, err = s.Worktrees.Prepare(ctx, p.repo, p.record.Agent, p.label, p.guestToken)
	}
	if err != nil {
		return err
	}
	r.onCleanUp(func() {
		if s.stopping() {
			return
		}
		if err := remove(); err != nil {
			clog.FromContext(ctx).Warn("cleanup worktree failed", "label", p.label, "err", err)
		}
	})
	return nil
}

func (r *runSetup) mountSignIn(context.Context) error {
	if oauth := oauthMount(r.p.cliConfig); oauth != nil {
		r.mounts = append(r.mounts, *oauth)
	}
	return nil
}

// openUsage mounts the folder that runs on the same plan share, so it stays after the run.
func (r *runSetup) openUsage(context.Context) error {
	if r.p.opts.UsagePlan == "" {
		return nil
	}
	dir := usage.Dir(r.s.Config.StateDir, r.p.opts.UsagePlan)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	r.mounts = append(r.mounts, runner.Mount{
		Name:      "usage folder",
		HostPath:  dir,
		GuestPath: usage.GuestDir,
		Relabel:   runner.RelabelShared,
	})
	return nil
}

// askTrigger adds what the run's reconciler needs in its microVM.
func (r *runSetup) askTrigger(ctx context.Context) error {
	if r.p.hooks == nil {
		return nil
	}
	extras, err := r.p.hooks.Before(ctx)
	if err != nil {
		return err
	}
	for _, folder := range extras.Folders {
		r.addFolder(ctx, folder.HostPath)
		r.mounts = append(r.mounts, runner.Mount{
			Name:      folder.Name,
			HostPath:  folder.HostPath,
			GuestPath: folder.GuestPath,
			Relabel:   runner.RelabelPrivate,
		})
	}
	if r.env == nil {
		r.env = extras.Env
	} else {
		maps.Copy(r.env, extras.Env)
	}
	if len(extras.Tools) > 0 {
		r.opts.MCPServers = []harness.MCPServer{tool.Server(extras.Tools...)}
		// Shared, not private: other runs mount hl-agentd's own binary at the same time.
		r.mounts = append(r.mounts, runner.Mount{
			Name:      "MCP tools",
			HostPath:  r.s.ToolBinary,
			GuestPath: tool.Binary,
			ReadOnly:  true,
			Relabel:   runner.RelabelShared,
		})
	}
	return nil
}

func (r *runSetup) openFinish(ctx context.Context) error {
	dir, err := r.s.openFinish(r.p)
	if err != nil {
		clog.FromContext(ctx).Warn("closing finished sessions is off for this run", "label", r.p.label, "err", err)
	}
	if dir == "" {
		return nil
	}
	// Not addFolder: the saved run lists the finish folder first.
	r.folders = slices.Insert(r.folders, 0, dir)
	r.onCleanUp(func() { r.s.removeRunFolder(ctx, dir) })
	r.finishDir = dir
	r.opts.FinishFile = runner.FinishGuestFile
	r.mounts = append(r.mounts, runner.Mount{
		Name:      "finish folder",
		HostPath:  dir,
		GuestPath: runner.FinishGuestDir,
		Relabel:   runner.RelabelPrivate,
	})
	return nil
}

func (r *runSetup) mountTranscripts(context.Context) error {
	if r.transcripts != nil {
		r.mounts = append(r.mounts, *r.transcripts)
	}
	if r.conversations != nil {
		r.mounts = append(r.mounts, *r.conversations)
	}
	return nil
}

func (r *runSetup) openSkills(ctx context.Context) error {
	skills, err := r.s.openSkills(r.p)
	if err != nil {
		return fmt.Errorf("write skills: %w", err)
	}
	if skills != nil {
		r.addFolder(ctx, skills.dir)
		r.mounts = append(r.mounts, skills.mounts()...)
	}
	return nil
}

func (r *runSetup) buildCommand(context.Context) error {
	p := r.p
	base := p.command
	if p.resumes {
		if _, pattern := p.cli.Conversations(); hasConversation(p.interactive.conversationDir(), pattern) {
			base = append(slices.Clone(base), "--continue")
		}
	}
	var err error
	r.command, err = p.cli.Command(base, p.prompt, r.opts)
	return err
}

func (r *runSetup) openGuestFiles(ctx context.Context) error {
	files, err := r.s.openGuestFiles(r.p, r.opts)
	if err != nil {
		return fmt.Errorf("write guest files: %w", err)
	}
	if files != nil {
		r.addFolder(ctx, files.dir)
		r.mounts = append(r.mounts, files.mounts...)
	}
	return nil
}

// saveReady saves the run again, with its folders and all that a restart needs to pick it up.
func (r *runSetup) saveReady(context.Context) error {
	p := r.p
	if p.saved == nil {
		return nil
	}
	// Again, since Before can change it.
	wait, err := saveHooks(p.hooks)
	if err != nil {
		return err
	}
	if wait == nil {
		wait = &savedWait{}
	}
	wait.TTL = p.ttl
	wait.CLI = p.record.CLI
	wait.Model = p.record.Model
	wait.TranscriptDir = p.record.TranscriptDir
	wait.FinishDir = r.finishDir
	wait.AttemptKey = p.attemptKey
	wait.AttemptDay = p.attemptDay
	p.saved.Folders = r.folders
	p.saved.Wait = wait
	return r.s.saveRun(p.saved)
}

// run runs the agent with what the steps got ready. The run's tab closes once done is closed.
func (r *runSetup) run(ctx context.Context, done <-chan struct{}) (runner.RunResult, error) {
	s, p := r.s, r.p
	return s.Runner.Run(ctx, runner.RunRequest{
		Label:         p.label,
		Group:         p.group,
		Image:         p.cliConfig.Image,
		Command:       r.command,
		WorkDir:       r.workDir,
		MemoryMiB:     p.memoryMiB,
		Network:       s.Config.Network,
		ProxyURL:      s.proxyURL(p.record.Agent),
		TTL:           p.ttl,
		KeepOpen:      p.keepOpen,
		Mounts:        r.mounts,
		ExtraEnv:      r.env,
		FinishDir:     r.finishDir,
		Close:         done,
		ContainerName: p.record.ContainerName,
		OnStart:       func(tab runner.Tab) { s.tabOpened(ctx, p, tab) },
	})
}
