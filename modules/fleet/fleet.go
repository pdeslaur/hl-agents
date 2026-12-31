// Package fleet is an hl host module that deploys crun-krun, a lingering Rex Server and hl-agentd on a host.
package fleet

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportfindings"
	"github.com/pdeslaur/hl-agents/internal/mcptools/reportreview"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/quota"
	"github.com/pdeslaur/hl-agents/internal/skill"
	"github.com/pdeslaur/hl-agents/internal/usage"
	"github.com/pdeslaur/hl/bundle"
	"github.com/pdeslaur/hl/modules"
)

func init() {
	modules.Register("agents.fleet", func() any { return new(Fleet) })
}

// OAuthMount mirrors #OAuthMount in fleet.cue.
type OAuthMount struct {
	HostPath  string `json:"hostPath"`
	GuestPath string `json:"guestPath"`
}

// GitHubIssuesRule mirrors #GitHubIssuesRule in fleet.cue.
type GitHubIssuesRule struct {
	Label   string   `json:"label,omitempty"`
	Authors []string `json:"authors,omitempty"`
}

// GitHubIssuesReconciler mirrors #GitHubIssuesReconciler in fleet.cue.
type GitHubIssuesReconciler struct {
	Label          string             `json:"label,omitempty"`
	ExcludeLabels  []string           `json:"excludeLabels,omitempty"`
	Authors        []string           `json:"authors,omitempty"`
	Any            []GitHubIssuesRule `json:"any,omitempty"`
	IncludeBlocked bool               `json:"includeBlocked,omitempty"`
}

// GitHubPathsReconciler mirrors #GitHubPathsReconciler in fleet.cue.
type GitHubPathsReconciler struct {
	Paths []string `json:"paths,omitempty"`
	// RepoPaths replaces Paths for the repositories it names. Use PathsFor to read both.
	RepoPaths map[string][]string `json:"repoPaths,omitempty"`
}

// PathsFor returns the path patterns for repo, which must be spelled as in the agent's repos.
func (p *GitHubPathsReconciler) PathsFor(repo string) []string {
	if paths, ok := p.RepoPaths[repo]; ok {
		return paths
	}
	return p.Paths
}

func (p *GitHubPathsReconciler) check(repos []string) error {
	if len(p.Paths) == 0 && len(p.RepoPaths) == 0 {
		return fmt.Errorf("githubPaths reconciler requires at least one path pattern")
	}
	if err := checkPathPatterns("githubPaths", p.Paths); err != nil {
		return err
	}
	for _, repo := range slices.Sorted(maps.Keys(p.RepoPaths)) {
		if !slices.Contains(repos, repo) {
			return fmt.Errorf("githubPaths reconciler repoPaths: %q isn't in the agent's repos", repo)
		}
		if err := checkPathPatterns("githubPaths", p.RepoPaths[repo]); err != nil {
			return fmt.Errorf("repoPaths %q: %w", repo, err)
		}
	}
	for _, repo := range repos {
		if len(p.PathsFor(repo)) == 0 {
			return fmt.Errorf("githubPaths reconciler has no path pattern for %q: add one to paths or repoPaths", repo)
		}
	}
	return nil
}

// GitHubPRsReconciler mirrors #GitHubPRsReconciler in fleet.cue.
type GitHubPRsReconciler struct {
	BranchPrefix     string   `json:"branchPrefix,omitempty"`
	Label            string   `json:"label,omitempty"`
	ExcludeLabels    []string `json:"excludeLabels,omitempty"`
	Authors          []string `json:"authors,omitempty"`
	SkipAssigned     *bool    `json:"skipAssigned,omitempty"`
	MaxCommits       int      `json:"maxCommits,omitempty"`
	IncludeCI        *bool    `json:"includeCI,omitempty"`
	IncludeConflicts *bool    `json:"includeConflicts,omitempty"`
	IncludeReviews   *bool    `json:"includeReviews,omitempty"`
	IncludeComments  *bool    `json:"includeComments,omitempty"`
	Reviewers        []string `json:"reviewers,omitempty"`
}

// GitHubReviewsReconciler mirrors #GitHubReviewsReconciler in fleet.cue.
type GitHubReviewsReconciler struct {
	BranchPrefix  string   `json:"branchPrefix,omitempty"`
	Label         string   `json:"label,omitempty"`
	ExcludeLabels []string `json:"excludeLabels,omitempty"`
	Authors       []string `json:"authors,omitempty"`
	SkipAssigned  *bool    `json:"skipAssigned,omitempty"`
	Paths         []string `json:"paths,omitempty"`
	CheckName     string   `json:"checkName,omitempty"`
}

// DefaultFixBranchPrefix is the default for GitHubBranchReconciler.BranchPrefix.
const DefaultFixBranchPrefix = "agent/fix-main"

// fixBranchPrefixPattern mirrors branchPrefix of #GitHubBranchReconciler in fleet.cue. A run works on agent/<label>, and
// a label can't have a slash.
var fixBranchPrefixPattern = regexp.MustCompile(`^agent/[A-Za-z0-9_][A-Za-z0-9_-]*([.][A-Za-z0-9_-]+)*$`)

// GitHubBranchReconciler mirrors #GitHubBranchReconciler in fleet.cue.
type GitHubBranchReconciler struct {
	BranchPrefix string `json:"branchPrefix,omitempty"`
}

func (b *GitHubBranchReconciler) check() error {
	if b.BranchPrefix != "" && !fixBranchPrefixPattern.MatchString(b.BranchPrefix) {
		return fmt.Errorf("githubBranch reconciler branchPrefix %q must be agent/ and a name of letters, digits, _, - and single dots", b.BranchPrefix)
	}
	return nil
}

// Reconciler mirrors #Reconciler in fleet.cue.
type Reconciler struct {
	GitHubIssues  *GitHubIssuesReconciler  `json:"githubIssues,omitempty"`
	GitHubPaths   *GitHubPathsReconciler   `json:"githubPaths,omitempty"`
	GitHubPRs     *GitHubPRsReconciler     `json:"githubPRs,omitempty"`
	GitHubReviews *GitHubReviewsReconciler `json:"githubReviews,omitempty"`
	GitHubBranch  *GitHubBranchReconciler  `json:"githubBranch,omitempty"`
}

// UsageLimit mirrors #UsageLimit in fleet.cue.
type UsageLimit struct {
	Plan       string `json:"plan"`
	MaxPercent int    `json:"maxPercent"`
}

// Issues mirrors #Issues in fleet.cue.
type Issues struct {
	MaxOpenIssues int      `json:"maxOpenIssues,omitempty"`
	Labels        []string `json:"labels,omitempty"`
}

// CLI mirrors #CLI in fleet.cue.
type CLI struct {
	Image string `json:"image"`
	// CLI is the program the image runs, harness.Claude when it's empty.
	CLI string `json:"cli,omitempty"`
	// Model is the model every run with this CLI uses, the CLI's default when it's empty.
	Model      string      `json:"model,omitempty"`
	Command    []string    `json:"command"`
	UsageLimit *UsageLimit `json:"usageLimit,omitempty"`
	OAuth      *OAuthMount `json:"oauth,omitempty"`
	// TranscriptPath is where the agent writes its transcripts in the guest, its CLI's default when it's empty.
	TranscriptPath string `json:"transcriptPath,omitempty"`
}

// RateLimit mirrors #RateLimit in fleet.cue.
type RateLimit struct {
	Limit int `json:"limit"`
	// Per is a Go duration.
	Per string `json:"per"`
}

// Agent mirrors #Agent in fleet.cue.
type Agent struct {
	// CLIs holds at least one entry. Each run uses the first one whose plan is under its usageLimit.
	CLIs  []CLI    `json:"clis"`
	Repos []string `json:"repos"`
	// Memory is the memory of each run's microVM, such as "4g", the runtime's default when it's empty.
	Memory string `json:"memory,omitempty"`
	TTL    string `json:"ttl"`
	// RateLimits must all have room for a run to start. An empty list is no limit, and nil is invalid.
	RateLimits    []RateLimit `json:"rateLimits"`
	DailyAttempts int         `json:"dailyAttempts,omitempty"`
	// Concurrency is 0 in a file that an older hl wrote. Use MaxRuns to read it.
	Concurrency int `json:"concurrency,omitempty"`
	// KeepOpen is how long a run's Rex tab stays open after the agent finishes, a Go duration, 2 minutes when it's empty.
	KeepOpen    string `json:"keepOpen,omitempty"`
	STSIdentity string `json:"stsIdentity,omitempty"`
	// QuestionIdentity is the octo-sts identity that hl-agentd posts the agent's questions with.
	// Its token stays on the host. Questions are off without it.
	QuestionIdentity string `json:"questionIdentity,omitempty"`
	// IssuesIdentity is the octo-sts identity that hl-agentd files audit findings with.
	// Its token stays on the host. Findings reconciliation is off without it.
	IssuesIdentity string `json:"issuesIdentity,omitempty"`
	// Issues configures how hl-agentd files GitHub issues from audit findings.
	Issues *Issues `json:"issues,omitempty"`
	// ChecksIdentity is the octo-sts identity that hl-agentd publishes reviews with. Its token stays on the host.
	ChecksIdentity string      `json:"checksIdentity,omitempty"`
	AllowHosts     []string    `json:"allowHosts,omitempty"`
	Schedule       string      `json:"schedule,omitempty"`
	Reconciler     *Reconciler `json:"reconciler,omitempty"`
	Prompt         string      `json:"prompt,omitempty"`
	// Skills are mounted read-only where the agent's CLI reads them. Each name maps file names to their text.
	Skills skill.Skills `json:"skills,omitempty"`
}

// MaxRuns returns how many runs a can have at once.
func (a Agent) MaxRuns() int { return max(a.Concurrency, 1) }

// Name returns the program that c's image runs.
func (c CLI) Name() string {
	if c.CLI == "" {
		return harness.Claude
	}
	return c.CLI
}

// Harness returns the program that c, an entry of a's clis, runs, and the options that c and a ask of every run.
// They include every MCP tool that a's identities allow, though only runs that a's reconciler started get one.
func (a Agent) Harness(c CLI) (harness.CLI, harness.Options, error) {
	cli, err := harness.Lookup(c.CLI)
	if err != nil {
		return nil, harness.Options{}, err
	}
	o := harness.Options{Model: c.Model}
	if l := c.UsageLimit; l != nil {
		// hl-agentd checks the Google plan's usage itself, so the run reports none.
		if l.Plan != usage.PlanGoogle {
			o.UsagePlan = l.Plan
		} else if c.CLI != harness.Agy {
			return nil, harness.Options{}, fmt.Errorf("usageLimit plan %q needs cli %q", usage.PlanGoogle, harness.Agy)
		}
	}
	var tools []tool.Tool
	if a.QuestionIdentity != "" {
		tools = append(tools, askquestion.Tool)
	}
	if a.IssuesIdentity != "" {
		tools = append(tools, reportfindings.Tool)
	}
	if a.ChecksIdentity != "" {
		tools = append(tools, reportreview.Tool)
	}
	if len(tools) > 0 {
		o.MCPServers = []harness.MCPServer{tool.Server(tools...)}
	}
	return cli, o, nil
}

// checkCLIs rejects settings that an entry of a's clis can't honor with its command, and entries that no run
// would get to.
func (a Agent) checkCLIs() error {
	if len(a.CLIs) == 0 {
		return errors.New("clis must have at least one entry")
	}
	for i, c := range a.CLIs {
		cli, o, err := a.Harness(c)
		if err == nil {
			err = cli.Check(c.Command, o)
		}
		if err != nil {
			return fmt.Errorf("clis[%d]: %w", i, err)
		}
		if c.UsageLimit == nil && i < len(a.CLIs)-1 {
			return fmt.Errorf("clis[%d] needs a usageLimit, because without one the entries after it are never used", i)
		}
	}
	return nil
}

// MemoryMiB returns a's memory in MiB, or zero when it isn't set.
func (a Agent) MemoryMiB() (int, error) {
	if a.Memory == "" {
		return 0, nil
	}
	number, gib := strings.CutSuffix(a.Memory, "g")
	if !gib {
		number = strings.TrimSuffix(a.Memory, "m")
	}
	n, err := strconv.Atoi(number)
	if err != nil || number == a.Memory {
		return 0, fmt.Errorf("memory %q isn't a whole number followed by m or g", a.Memory)
	}
	if gib {
		n *= 1024
	}
	// crun ignores 128 MiB or less, and uses its default.
	if n < 256 {
		return 0, fmt.Errorf("memory %q is less than 256m", a.Memory)
	}
	return n, nil
}

const defaultKeepOpen = 2 * time.Minute

// KeepOpenTime returns how long a's Rex tabs stay open after it finishes.
func (a Agent) KeepOpenTime() (time.Duration, error) {
	if a.KeepOpen == "" {
		return defaultKeepOpen, nil
	}
	d, err := time.ParseDuration(a.KeepOpen)
	if err != nil {
		return 0, fmt.Errorf("keepOpen %q isn't a duration such as 10m", a.KeepOpen)
	}
	if d < 0 {
		return 0, fmt.Errorf("keepOpen %q is negative", a.KeepOpen)
	}
	return d, nil
}

// RateWindows returns a's rateLimits as windows to count runs in.
func (a Agent) RateWindows() ([]quota.Window, error) {
	if a.RateLimits == nil {
		return nil, errors.New("rateLimits is missing")
	}
	windows := make([]quota.Window, len(a.RateLimits))
	for i, l := range a.RateLimits {
		if l.Limit < 1 {
			return nil, fmt.Errorf("rateLimits[%d]: limit %d must be 1 or more", i, l.Limit)
		}
		per, err := time.ParseDuration(l.Per)
		if err != nil {
			return nil, fmt.Errorf("rateLimits[%d]: per %q isn't a duration such as 24h", i, l.Per)
		}
		if per <= 0 {
			return nil, fmt.Errorf("rateLimits[%d]: per %q must be more than zero", i, l.Per)
		}
		windows[i] = quota.Window{Limit: l.Limit, Per: per}
	}
	return windows, nil
}

// checkSkills rejects skills that skill.Check rejects, and skills for an entry of a's clis that can't be given any.
func (a Agent) checkSkills() error {
	if len(a.Skills) == 0 {
		return nil
	}
	for _, c := range a.CLIs {
		cli, err := harness.Lookup(c.CLI)
		if err != nil {
			return err
		}
		if cli.SkillsPath() == "" {
			return fmt.Errorf("cli %q can't be given skills", c.CLI)
		}
	}
	return skill.Check(a.Skills)
}

// CheckQuestionIdentity rejects a questionIdentity that the microVM would get a token for, or without issues to ask on.
func (a Agent) CheckQuestionIdentity() error {
	if a.QuestionIdentity == "" {
		return nil
	}
	if a.QuestionIdentity == a.STSIdentity {
		return fmt.Errorf("questionIdentity must differ from stsIdentity, whose token the microVM gets")
	}
	if a.Reconciler == nil || a.Reconciler.GitHubIssues == nil {
		return fmt.Errorf("questionIdentity needs a githubIssues reconciler")
	}
	return nil
}

// CheckIssuesIdentity rejects an issuesIdentity that the microVM would get a token for, and issues settings
// without a githubPaths reconciler or an issuesIdentity.
func (a Agent) CheckIssuesIdentity() error {
	if a.IssuesIdentity == "" {
		if a.Issues != nil {
			return fmt.Errorf("issues needs issuesIdentity")
		}
		return nil
	}
	if a.IssuesIdentity == a.STSIdentity {
		return fmt.Errorf("issuesIdentity must differ from stsIdentity, whose token the microVM gets")
	}
	if a.Reconciler == nil || a.Reconciler.GitHubPaths == nil {
		return fmt.Errorf("issuesIdentity needs a githubPaths reconciler")
	}
	if a.Issues != nil && a.Issues.MaxOpenIssues < 0 {
		return fmt.Errorf("issues.maxOpenIssues must be positive")
	}
	return nil
}

// CheckChecksIdentity rejects a checksIdentity that the microVM would get a token for, or without a githubReviews
// reconciler, and a githubReviews reconciler without a checksIdentity.
func (a Agent) CheckChecksIdentity() error {
	reviews := a.Reconciler != nil && a.Reconciler.GitHubReviews != nil
	if a.ChecksIdentity == "" {
		if reviews {
			return fmt.Errorf("githubReviews reconciler needs checksIdentity")
		}
		return nil
	}
	if a.ChecksIdentity == a.STSIdentity {
		return fmt.Errorf("checksIdentity must differ from stsIdentity, whose token the microVM gets")
	}
	if !reviews {
		return fmt.Errorf("checksIdentity needs a githubReviews reconciler")
	}
	return nil
}

func (a Agent) checkReconciler() error {
	if a.Reconciler == nil {
		return nil
	}
	return a.Reconciler.Check(a.Repos)
}

// Check rejects a reconciler that doesn't set exactly one source, or has invalid settings for an agent with
// these repos.
func (r *Reconciler) Check(repos []string) error {
	count := 0
	if r.GitHubIssues != nil {
		count++
	}
	if r.GitHubPaths != nil {
		count++
	}
	if r.GitHubPRs != nil {
		count++
	}
	if r.GitHubReviews != nil {
		count++
	}
	if r.GitHubBranch != nil {
		count++
	}
	if count > 1 {
		return fmt.Errorf("reconciler must set only one of githubIssues, githubPaths, githubPRs, githubReviews, or githubBranch")
	}
	if count == 0 {
		return fmt.Errorf("reconciler must set one of githubIssues, githubPaths, githubPRs, githubReviews, or githubBranch")
	}
	if p := r.GitHubPaths; p != nil {
		if err := p.check(repos); err != nil {
			return err
		}
	}
	if p := r.GitHubPRs; p != nil {
		if p.MaxCommits < 0 {
			return fmt.Errorf("githubPRs reconciler maxCommits must be positive")
		}
	}
	if b := r.GitHubBranch; b != nil {
		return b.check()
	}
	if p := r.GitHubReviews; p != nil {
		return checkPathPatterns("githubReviews", p.Paths)
	}
	return nil
}

func checkPathPatterns(reconciler string, patterns []string) error {
	for _, pat := range patterns {
		if pat == "" {
			return fmt.Errorf("%s reconciler contains an empty path pattern", reconciler)
		}
		if _, err := path.Match(pat, ""); err != nil {
			return fmt.Errorf("%s reconciler invalid pattern %q: %w", reconciler, pat, err)
		}
	}
	return nil
}

// GitHubSource mirrors #GitHubSource in fleet.cue.
type GitHubSource struct {
	// ObserverIdentity is the octo-sts identity to poll GitHub with for all agents. Its token stays on the host.
	// A fleet that has an agent with a reconciler needs it.
	ObserverIdentity string `json:"observerIdentity,omitempty"`
	// PollInterval is the time between polls, a Go duration.
	PollInterval string `json:"pollInterval,omitempty"`
}

// Sources mirrors #Sources in fleet.cue.
type Sources struct {
	GitHub *GitHubSource `json:"github,omitempty"`
}

// Events mirrors #Events in fleet.cue.
type Events struct {
	RelayHost string `json:"relayHost"`
	RelayGID  int    `json:"relayGID"`
}

const defaultPollInterval = 2 * time.Minute

// GitHubPollInterval returns the time between polls of GitHub.
func (s *Sources) GitHubPollInterval() (time.Duration, error) {
	if s == nil || s.GitHub == nil || s.GitHub.PollInterval == "" {
		return defaultPollInterval, nil
	}
	d, err := time.ParseDuration(s.GitHub.PollInterval)
	if err != nil {
		return 0, fmt.Errorf("sources.github.pollInterval %q isn't a duration such as 2m", s.GitHub.PollInterval)
	}
	if d <= 0 {
		return 0, fmt.Errorf("sources.github.pollInterval %q must be above zero", s.GitHub.PollInterval)
	}
	return d, nil
}

// Fleet mirrors #Fleet in fleet.cue.
type Fleet struct {
	User              string           `json:"user"`
	UID               int              `json:"uid"`
	Home              string           `json:"home"`
	Network           string           `json:"network"`
	ProxyPort         int              `json:"proxyPort"`
	ProxyImage        string           `json:"proxyImage"`
	Tailscale         bool             `json:"tailscale"`
	TailscaleHostname string           `json:"tailscaleHostname,omitempty"`
	SPIFFE            bool             `json:"spiffe"`
	AgentIdentities   bool             `json:"agentIdentities"`
	Rex               bundle.Artifact  `json:"rex"`
	Sources           *Sources         `json:"sources,omitempty"`
	Events            *Events          `json:"events,omitempty"`
	Agents            map[string]Agent `json:"agents"`

	TranscriptRetentionDays int `json:"transcriptRetentionDays"`
}

// Needs asks for the host's SPIRE agent when SPIFFE is enabled, and for its admin socket when AgentIdentities is.
func (f *Fleet) Needs() modules.Needs {
	n := modules.Needs{SPIFFE: f.SPIFFE}
	if f.AgentIdentities {
		n.SPIFFEDelegates = []modules.SPIFFEDelegate{{Workload: f.User, GID: f.UID}}
	}
	return n
}

// Config is the policy in <home>/config/fleet.json, which hl-agentd and hl-agents-proxy read.
type Config struct {
	Host      string           `json:"host"`
	Network   string           `json:"network"`
	ProxyPort int              `json:"proxyPort"`
	WorkDir   string           `json:"workDir"`
	StateDir  string           `json:"stateDir"`
	Sources   *Sources         `json:"sources,omitempty"`
	Agents    map[string]Agent `json:"agents"`

	// TranscriptRetentionDays is how long run transcripts are kept. Zero means transcript.DefaultRetention.
	TranscriptRetentionDays int `json:"transcriptRetentionDays,omitempty"`

	// Outdated holds the agents that LoadConfig found without an entry in clis or without rateLimits, with a trigger,
	// or with both a schedule and a reconciler, because an older hl wrote their config. They must not start a run, but one that's still going needs their allowHosts.
	Outdated map[string]Agent `json:"-"`

	// Skipped holds the agents that LoadConfig couldn't read, by name. They must not run.
	Skipped map[string]SkippedAgent `json:"-"`
}

// SkippedAgent is an agent with a setting that can't be read, such as one of the wrong type.
type SkippedAgent struct {
	Err error
	// AllowHosts is still enforced, because an hl-agentd of another version may run the agent.
	AllowHosts []string
}
