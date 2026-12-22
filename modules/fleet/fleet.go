// Package fleet is an hl host module that deploys crun-krun, a lingering Rex Server and hl-agentd on a host.
package fleet

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/pdeslaur/hl"
	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/mcptools/askquestion"
	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
	"github.com/pdeslaur/hl-agents/internal/skill"
	"github.com/pdeslaur/hl-agents/internal/usage"
	"github.com/pdeslaur/hl/bundle"
	"github.com/pdeslaur/hl/modules"
)

func init() {
	modules.Register("agents.fleet", func() any { return new(Fleet) })
}

//go:embed templates/*.tmpl
var files embed.FS

var tmpl = modules.Templates(files)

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

// GitHubIssuesTrigger mirrors #GitHubIssuesTrigger in fleet.cue.
type GitHubIssuesTrigger struct {
	Label          string             `json:"label,omitempty"`
	ExcludeLabels  []string           `json:"excludeLabels,omitempty"`
	Authors        []string           `json:"authors,omitempty"`
	Any            []GitHubIssuesRule `json:"any,omitempty"`
	IncludeBlocked bool               `json:"includeBlocked,omitempty"`
}

// GitHubPathsTrigger mirrors #GitHubPathsTrigger in fleet.cue.
type GitHubPathsTrigger struct {
	Paths []string `json:"paths"`
}

// GitHubPRsTrigger mirrors #GitHubPRsTrigger in fleet.cue.
type GitHubPRsTrigger struct {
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

// Trigger mirrors #Trigger in fleet.cue.
type Trigger struct {
	GitHubIssues *GitHubIssuesTrigger `json:"githubIssues,omitempty"`
	GitHubPaths  *GitHubPathsTrigger  `json:"githubPaths,omitempty"`
	GitHubPRs    *GitHubPRsTrigger    `json:"githubPRs,omitempty"`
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

// Agent mirrors #Agent in fleet.cue.
type Agent struct {
	// CLIs holds at least one entry. Each run uses the first one whose plan is under its usageLimit.
	CLIs  []CLI    `json:"clis"`
	Repos []string `json:"repos"`
	// Memory is the memory of each run's microVM, such as "4g", the runtime's default when it's empty.
	Memory        string `json:"memory,omitempty"`
	TTL           string `json:"ttl"`
	DailyCap      int    `json:"dailyCap"`
	DailyAttempts int    `json:"dailyAttempts,omitempty"`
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
	Issues     *Issues  `json:"issues,omitempty"`
	AllowHosts []string `json:"allowHosts,omitempty"`
	Schedule   string   `json:"schedule,omitempty"`
	Trigger    *Trigger `json:"trigger,omitempty"`
	Prompt     string   `json:"prompt,omitempty"`
	// Skills are mounted read-only where the agent's CLI reads them. Each name maps file names to their text.
	Skills skill.Skills `json:"skills,omitempty"`
}

// Name returns the program that c's image runs.
func (c CLI) Name() string {
	if c.CLI == "" {
		return harness.Claude
	}
	return c.CLI
}

// Harness returns the program that c, an entry of a's clis, runs, and the options that c and a ask of every run.
// Questions are asked for when a has a questionIdentity, though a run only gets them when it works on an issue.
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
	if a.QuestionIdentity != "" {
		o.MCPServers = []harness.MCPServer{tool.Server(askquestion.Tool)}
	}
	return cli, o, nil
}

// CheckCLIs rejects settings that an entry of a's clis can't honor with its command, and entries that no run
// would get to.
func (a Agent) CheckCLIs() error {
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

// CheckSkills rejects skills that skill.Check rejects, and skills for an entry of a's clis that can't be given any.
func (a Agent) CheckSkills() error {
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
	if a.Trigger == nil || a.Trigger.GitHubIssues == nil {
		return fmt.Errorf("questionIdentity needs a githubIssues trigger")
	}
	return nil
}

// CheckIssuesIdentity rejects an issuesIdentity that the microVM would get a token for, and issues settings
// without a githubPaths trigger or an issuesIdentity.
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
	if a.Trigger == nil || a.Trigger.GitHubPaths == nil {
		return fmt.Errorf("issuesIdentity needs a githubPaths trigger")
	}
	if a.Issues != nil && a.Issues.MaxOpenIssues < 0 {
		return fmt.Errorf("issues.maxOpenIssues must be positive")
	}
	return nil
}

// CheckTrigger rejects a trigger that doesn't set exactly one source, or has invalid settings.
func (a Agent) CheckTrigger() error {
	if a.Trigger == nil {
		return nil
	}
	count := 0
	if a.Trigger.GitHubIssues != nil {
		count++
	}
	if a.Trigger.GitHubPaths != nil {
		count++
	}
	if a.Trigger.GitHubPRs != nil {
		count++
	}
	if count > 1 {
		return fmt.Errorf("trigger must set only one of githubIssues, githubPaths, or githubPRs")
	}
	if count == 0 {
		return fmt.Errorf("trigger must set one of githubIssues, githubPaths, or githubPRs")
	}
	if p := a.Trigger.GitHubPaths; p != nil {
		if len(p.Paths) == 0 {
			return fmt.Errorf("githubPaths trigger requires at least one path pattern")
		}
		for _, pat := range p.Paths {
			if pat == "" {
				return fmt.Errorf("githubPaths trigger contains an empty path pattern")
			}
			if _, err := path.Match(pat, ""); err != nil {
				return fmt.Errorf("githubPaths trigger invalid pattern %q: %w", pat, err)
			}
		}
	}
	if p := a.Trigger.GitHubPRs; p != nil {
		if p.MaxCommits < 0 {
			return fmt.Errorf("githubPRs trigger maxCommits must be positive")
		}
	}
	return nil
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
	Rex               bundle.Artifact  `json:"rex"`
	Agents            map[string]Agent `json:"agents"`

	TranscriptRetentionDays int `json:"transcriptRetentionDays"`
}

// Needs asks for the host's SPIRE agent when SPIFFE is enabled.
func (f *Fleet) Needs() modules.Needs { return modules.Needs{SPIFFE: f.SPIFFE} }

// Config is the policy in <home>/config/fleet.json, which hl-agentd and hl-agents-proxy read.
type Config struct {
	Host      string           `json:"host"`
	Network   string           `json:"network"`
	ProxyPort int              `json:"proxyPort"`
	WorkDir   string           `json:"workDir"`
	StateDir  string           `json:"stateDir"`
	Agents    map[string]Agent `json:"agents"`

	// TranscriptRetentionDays is how long run transcripts are kept. Zero means transcript.DefaultRetention.
	TranscriptRetentionDays int `json:"transcriptRetentionDays,omitempty"`

	// Outdated holds the agents that LoadConfig found without an entry in clis, as configs written before clis are.
	// They must not start a run, but one that's still going needs their allowHosts.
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

// Render configures crun-krun, the agents user, Rex Server, fleet.json and hl-agentd's user service.
func (f *Fleet) Render(h modules.Host, b *modules.Builder) error {
	if h.Platform.Init != bundle.Systemd {
		return fmt.Errorf("agents.fleet requires systemd, host %s uses %s", h.Name, h.Platform.Init)
	}
	for name, a := range f.Agents {
		if a.Prompt != "" {
			if _, err := template.New("prompt").Parse(a.Prompt); err != nil {
				return fmt.Errorf("agent %q invalid prompt template: %w", name, err)
			}
		}
		if err := a.CheckQuestionIdentity(); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
		if err := a.CheckIssuesIdentity(); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
		if err := a.CheckTrigger(); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
		if err := a.CheckCLIs(); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
		if err := a.CheckSkills(); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
		if _, err := a.MemoryMiB(); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
		if _, err := a.KeepOpenTime(); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
	}

	b.Package("podman")
	b.Package("crun-krun")
	b.Package("git-core")

	owner := fmt.Sprintf("%s:%s", f.User, f.User)
	b.User(bundle.User{
		Name:   f.User,
		UID:    f.UID,
		GID:    f.UID,
		Home:   f.Home,
		Shell:  "/bin/sh",
		Linger: true,
	})

	binDir := path.Join(f.Home, "bin")
	cfgDir := path.Join(f.Home, "config")
	agentsCfgDir := path.Join(cfgDir, "agents")
	stateDir := path.Join(f.Home, "state")
	workDir := path.Join(f.Home, "worktrees")
	unitDir := path.Join(f.Home, ".config", "systemd", "user")
	quadletDir := path.Join(f.Home, ".config", "containers", "systemd")

	b.Dir(bundle.Dir{Path: f.Home, Owner: owner, Mode: 0o700})
	for _, dir := range []string{binDir, stateDir, workDir} {
		b.Dir(bundle.Dir{Path: dir, Owner: owner, Mode: 0o750})
	}
	// Transcripts can hold private code and any secret an agent printed.
	b.Dir(bundle.Dir{Path: path.Join(stateDir, "transcripts"), Owner: owner, Mode: 0o700})
	// hl-agents-proxy mounts config/ read-only and reads the per-agent allowHosts from it.
	for _, dir := range []string{
		cfgDir,
		agentsCfgDir,
		path.Join(f.Home, ".config"),
		path.Join(f.Home, ".config", "systemd"),
		unitDir,
		path.Join(f.Home, ".config", "containers"),
		quadletDir,
	} {
		b.Dir(bundle.Dir{Path: dir, Owner: owner, Mode: 0o755})
	}

	rexPath := "/usr/local/bin/rex"
	rexArt := f.Rex
	b.File(bundle.File{
		Path:     rexPath,
		Owner:    modules.RootOwner,
		Mode:     0o755,
		Unit:     "rex-server.service",
		Artifact: &rexArt,
	})

	agentdPath := path.Join(binDir, "hl-agentd")
	agentctlPath := path.Join(binDir, "hl-agentctl")
	if bin, ok, err := embeddedBin("hl-agentd", h.Platform.Arch); err != nil {
		return err
	} else if ok {
		b.File(bundle.File{
			Path:  agentdPath,
			Owner: owner,
			Mode:  0o755,
			Unit:  "hl-agentd.service",
			Parts: []bundle.Part{bundle.Bytes(bin)},
		})
	}
	if bin, ok, err := embeddedBin("hl-agentctl", h.Platform.Arch); err != nil {
		return err
	} else if ok {
		b.File(bundle.File{
			Path:  agentctlPath,
			Owner: owner,
			Mode:  0o755,
			Parts: []bundle.Part{bundle.Bytes(bin)},
		})
	}

	cfg := Config{
		Host:      h.Name,
		Network:   f.Network,
		ProxyPort: f.ProxyPort,
		WorkDir:   workDir,
		StateDir:  stateDir,
		Agents:    f.Agents,

		TranscriptRetentionDays: f.TranscriptRetentionDays,
	}
	rawCfg, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal fleet config: %w", err)
	}
	rawCfg = append(rawCfg, '\n')

	cfgPath := path.Join(cfgDir, "fleet.json")
	b.File(bundle.File{
		Path:  cfgPath,
		Owner: owner,
		Mode:  0o644,
		Unit:  "hl-agentd.service",
		Parts: []bundle.Part{bundle.Text(string(rawCfg))},
	})

	userMgr := &bundle.Manager{Init: bundle.Systemd, User: f.User}
	netUnit := f.Network + "-network.service"
	egressNetUnit := f.Network + "-egress-network.service"
	proxyUnit := "hl-agents-proxy.service"

	tsHost := f.TailscaleHostname
	if tsHost == "" {
		tsHost = h.Name + "-agents"
	}

	tmplData := struct {
		RexPath           string
		AgentdPath        string
		ConfigPath        string
		ConfigDir         string
		Network           string
		ProxyImage        string
		ProxyPort         int
		SockPath          string
		Tailscale         bool
		TailscaleHostname string
		SPIFFE            bool
	}{
		RexPath:           rexPath,
		AgentdPath:        agentdPath,
		ConfigPath:        cfgPath,
		ConfigDir:         cfgDir,
		Network:           f.Network,
		ProxyImage:        f.ProxyImage,
		ProxyPort:         f.ProxyPort,
		SockPath:          path.Join(f.Home, "hl-agentd.sock"),
		Tailscale:         f.Tailscale,
		TailscaleHostname: tsHost,
		SPIFFE:            f.SPIFFE,
	}

	if err := b.Template(bundle.File{
		Path:    path.Join(quadletDir, f.Network+".network"),
		Owner:   owner,
		Mode:    0o644,
		Unit:    netUnit,
		Reloads: userMgr,
	}, tmpl, "hl-agents.network.tmpl", tmplData); err != nil {
		return fmt.Errorf("render %s.network: %w", f.Network, err)
	}

	if err := b.Template(bundle.File{
		Path:    path.Join(quadletDir, f.Network+"-egress.network"),
		Owner:   owner,
		Mode:    0o644,
		Unit:    egressNetUnit,
		Reloads: userMgr,
	}, tmpl, "hl-agents-egress.network.tmpl", tmplData); err != nil {
		return fmt.Errorf("render %s-egress.network: %w", f.Network, err)
	}

	if err := b.Template(bundle.File{
		Path:    path.Join(quadletDir, "hl-agents-proxy.container"),
		Owner:   owner,
		Mode:    0o644,
		Unit:    proxyUnit,
		Reloads: userMgr,
	}, tmpl, "hl-agents-proxy.container.tmpl", tmplData); err != nil {
		return fmt.Errorf("render hl-agents-proxy.container: %w", err)
	}

	if err := b.Template(bundle.File{
		Path:    path.Join(unitDir, "rex-server.service"),
		Owner:   owner,
		Mode:    0o644,
		Unit:    "rex-server.service",
		Reloads: userMgr,
	}, tmpl, "rex-server.service.tmpl", tmplData); err != nil {
		return fmt.Errorf("render rex-server.service: %w", err)
	}

	if err := b.Template(bundle.File{
		Path:    path.Join(unitDir, "hl-agentd.service"),
		Owner:   owner,
		Mode:    0o644,
		Unit:    "hl-agentd.service",
		Reloads: userMgr,
	}, tmpl, "hl-agentd.service.tmpl", tmplData); err != nil {
		return fmt.Errorf("render hl-agentd.service: %w", err)
	}

	// Quadlet generates these units, and their [Install] sections enable them during daemon-reload.
	b.Unit(bundle.Unit{
		Manager:  *userMgr,
		Name:     netUnit,
		OnChange: bundle.Restart,
	})
	b.Unit(bundle.Unit{
		Manager:  *userMgr,
		Name:     egressNetUnit,
		OnChange: bundle.Restart,
	})
	b.Unit(bundle.Unit{
		Manager:  *userMgr,
		Name:     proxyUnit,
		OnChange: bundle.Restart,
	})
	b.Unit(bundle.Unit{
		Manager:  *userMgr,
		Name:     "rex-server.service",
		OnChange: bundle.Restart,
		Enable:   true,
	})
	b.Unit(bundle.Unit{
		Manager:  *userMgr,
		Name:     "hl-agentd.service",
		OnChange: bundle.Restart,
		Enable:   true,
	})

	return nil
}

// embeddedBin finds a binary in hl.AgentBins(), laid out like hl's own: [bin/]<name>-linux-<arch>[.gz].
func embeddedBin(name, arch string) ([]byte, bool, error) {
	fsys := hl.AgentBins()
	if fsys == nil || arch == "" {
		return nil, false, nil
	}
	base := name + "-linux-" + arch
	candidates := []struct {
		path string
		gz   bool
	}{
		{"bin/" + base + ".gz", true},
		{base + ".gz", true},
		{"bin/" + base, false},
		{base, false},
	}
	for _, c := range candidates {
		raw, err := fs.ReadFile(fsys, c.path)
		if err != nil {
			continue
		}
		if !c.gz {
			return raw, true, nil
		}
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, false, fmt.Errorf("gunzip %s: %w", c.path, err)
		}
		out, readErr := io.ReadAll(gr)
		closeErr := gr.Close()
		if readErr != nil {
			return nil, false, fmt.Errorf("read gunzipped %s: %w", c.path, readErr)
		}
		if closeErr != nil {
			return nil, false, fmt.Errorf("close gunzip %s: %w", c.path, closeErr)
		}
		return out, true, nil
	}
	return nil, false, nil
}
