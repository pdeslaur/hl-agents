package fleet

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"text/template"
)

// The same patterns as in fleet.cue, and as #Image in hl's schema.
var (
	repoPattern           = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	memoryPattern         = regexp.MustCompile(`^[1-9][0-9]*[mg]$`)
	imagePattern          = regexp.MustCompile(`^[a-z0-9.-]+\.[a-z]+/`)
	transcriptPathPattern = regexp.MustCompile(`^/[^:,]*$`)
)

// Check returns an error that names the agent when one of a's settings is invalid.
func (a Agent) Check(name string) error {
	if a.Prompt != "" {
		if _, err := template.New("prompt").Parse(a.Prompt); err != nil {
			return fmt.Errorf("agent %q invalid prompt template: %w", name, err)
		}
	}
	for _, check := range []func() error{
		a.CheckQuestionIdentity,
		a.CheckIssuesIdentity,
		a.CheckChecksIdentity,
		a.checkSchedule,
		a.checkReconciler,
		a.checkCLIs,
		a.checkSkills,
		func() error { _, err := a.MemoryMiB(); return err },
		func() error { _, err := a.KeepOpenTime(); return err },
		func() error { _, err := a.RateWindows(); return err },
		a.checkLimits,
		a.checkCLILimits,
		a.checkReconcilerLimits,
	} {
		if err := check(); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
	}
	return nil
}

func (a Agent) checkSchedule() error {
	if a.Schedule != "" && a.Reconciler != nil {
		return errors.New("schedule and reconciler can't both be set: remove schedule, and limit how often the agent runs with rateLimits")
	}
	return nil
}

// CheckAgent returns an error that names the agent when its microVMs would get a token that must stay on the host, or
// when another agent's microVMs would get one of its own. Agent.Check can't see this, because an agent deployed on its
// own doesn't have the rest of the fleet.
func (c Config) CheckAgent(name string, a Agent) error {
	return checkIdentities(c.Sources, c.Agents, name, a)
}

func checkIdentities(s *Sources, agents map[string]Agent, name string, a Agent) error {
	if s != nil && s.GitHub != nil && s.GitHub.ObserverIdentity != "" && a.STSIdentity == s.GitHub.ObserverIdentity {
		return fmt.Errorf("agent %q: stsIdentity, whose token the microVM gets, must differ from the fleet's sources.github.observerIdentity", name)
	}
	for _, other := range slices.Sorted(maps.Keys(agents)) {
		// Agent.Check compares the identities within one agent.
		if other == name {
			continue
		}
		o := agents[other]
		if setting := o.hostIdentitySetting(a.STSIdentity); setting != "" {
			return fmt.Errorf("agent %q: stsIdentity, whose token the microVM gets, must differ from the %s of agent %q", name, setting, other)
		}
		if setting := a.hostIdentitySetting(o.STSIdentity); setting != "" {
			return fmt.Errorf("agent %q: %s must differ from the stsIdentity of agent %q, whose token the microVM gets", name, setting, other)
		}
	}
	return nil
}

// hostIdentitySetting returns the name of a's setting that keeps identity's token on the host, or "" if none does.
func (a Agent) hostIdentitySetting(identity string) string {
	switch identity {
	case "":
		return ""
	case a.QuestionIdentity:
		return "questionIdentity"
	case a.IssuesIdentity:
		return "issuesIdentity"
	case a.ChecksIdentity:
		return "checksIdentity"
	}
	return ""
}

// checkReconciler is separate from checkIdentities, which hl-agentd also calls for runs that don't need the observerIdentity.
func (s *Sources) checkReconciler(name string, a Agent) error {
	if a.Reconciler == nil || s != nil && s.GitHub != nil && s.GitHub.ObserverIdentity != "" {
		return nil
	}
	return fmt.Errorf("agent %q: reconciler needs the fleet's sources.github.observerIdentity, the name of a read-only trust policy: add sources: github: observerIdentity: \"hl-agents-reader\"", name)
}

// checkEvents rejects a relay that couldn't reach the event socket on host.
func (f *Fleet) checkEvents(host string) error {
	if f.Events == nil {
		return nil
	}
	if f.Events.RelayHost != host {
		return fmt.Errorf("events.relayHost is %q, but the fleet is on %q: run the relay on the fleet's host, because it mounts a folder there", f.Events.RelayHost, host)
	}
	if f.Events.RelayGID == f.UID {
		return fmt.Errorf("events.relayGID %d is the fleet's own uid: set it to the uid of the relay's service", f.UID)
	}
	return nil
}

// checkLimits rejects settings of a itself that are outside the limits in fleet.cue.
func (a Agent) checkLimits() error {
	if a.DailyAttempts < 1 {
		return fmt.Errorf("dailyAttempts %d must be 1 or more", a.DailyAttempts)
	}
	if a.Concurrency < 0 {
		return fmt.Errorf("concurrency %d must be 1 or more", a.Concurrency)
	}
	for _, repo := range a.Repos {
		if !repoPattern.MatchString(repo) {
			return fmt.Errorf("repos: %q isn't an owner/name", repo)
		}
	}
	if a.Memory != "" && !memoryPattern.MatchString(a.Memory) {
		return fmt.Errorf("memory %q must not start with a sign or a zero", a.Memory)
	}
	if a.Issues != nil && slices.Contains(a.Issues.Labels, "") {
		return errors.New("issues.labels has an empty string")
	}
	return nil
}

// checkCLILimits rejects settings in a's clis that are outside the limits in fleet.cue.
func (a Agent) checkCLILimits() error {
	for i, c := range a.CLIs {
		if err := c.checkLimits(); err != nil {
			return fmt.Errorf("clis[%d]: %w", i, err)
		}
	}
	return nil
}

func (c CLI) checkLimits() error {
	if !imagePattern.MatchString(c.Image) {
		return fmt.Errorf("image %q must start with its registry, such as ghcr.io/", c.Image)
	}
	if l := c.UsageLimit; l != nil {
		if l.Plan == "" {
			return errors.New("usageLimit needs a plan")
		}
		if l.MaxPercent < 1 || l.MaxPercent > 100 {
			return fmt.Errorf("usageLimit.maxPercent %d must be from 1 to 100", l.MaxPercent)
		}
	}
	if o := c.OAuth; o != nil {
		if !strings.HasPrefix(o.HostPath, "/") {
			return fmt.Errorf("oauth.hostPath %q must start with /", o.HostPath)
		}
		if !strings.HasPrefix(o.GuestPath, "/") {
			return fmt.Errorf("oauth.guestPath %q must start with /", o.GuestPath)
		}
	}
	if c.TranscriptPath != "" && !transcriptPathPattern.MatchString(c.TranscriptPath) {
		return fmt.Errorf("transcriptPath %q must start with / and have no : or ,", c.TranscriptPath)
	}
	return nil
}

// checkReconcilerLimits rejects a reconciler without a prompt, or with settings outside the limits in fleet.cue.
func (a Agent) checkReconcilerLimits() error {
	if a.Reconciler == nil {
		return nil
	}
	if a.Prompt == "" {
		return errors.New("reconciler needs a prompt")
	}
	if t := a.Reconciler.GitHubIssues; t != nil {
		if slices.Contains(t.ExcludeLabels, "") {
			return errors.New("githubIssues reconciler excludeLabels has an empty string")
		}
		if slices.Contains(t.Authors, "") {
			return errors.New("githubIssues reconciler authors has an empty string")
		}
		for i, rule := range t.Any {
			if slices.Contains(rule.Authors, "") {
				return fmt.Errorf("githubIssues reconciler any[%d].authors has an empty string", i)
			}
		}
	}
	if t := a.Reconciler.GitHubPRs; t != nil {
		if slices.Contains(t.ExcludeLabels, "") {
			return errors.New("githubPRs reconciler excludeLabels has an empty string")
		}
		if slices.Contains(t.Authors, "") {
			return errors.New("githubPRs reconciler authors has an empty string")
		}
		if slices.Contains(t.Reviewers, "") {
			return errors.New("githubPRs reconciler reviewers has an empty string")
		}
	}
	if t := a.Reconciler.GitHubReviews; t != nil {
		if slices.Contains(t.ExcludeLabels, "") {
			return errors.New("githubReviews reconciler excludeLabels has an empty string")
		}
		if slices.Contains(t.Authors, "") {
			return errors.New("githubReviews reconciler authors has an empty string")
		}
	}
	return nil
}
