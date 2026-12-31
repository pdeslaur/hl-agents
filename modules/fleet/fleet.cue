package fleet

import "github.com/pdeslaur/hl/schema"

// #OAuthMount mounts a host credential file read-only into the microVM.
#OAuthMount: {
	hostPath:  string & =~"^/"
	guestPath: string & =~"^/"
}

// #GitHubIssuesRule matches an issue when all of its set fields match.
#GitHubIssuesRule: {
	label?: string & != ""
	authors?: [...(string & != "")]
}

// #GitHubIssuesReconciler polls open GitHub issues across the agent's repos,
// skipping issues that already have an open PR on branch agent/issue-<number>.
#GitHubIssuesReconciler: {
	// Optional required label. When omitted, polls open issues regardless of label.
	label?: string & != ""
	// Skip issues carrying any of these labels (case-insensitive).
	excludeLabels?: [...(string & != "")]
	// Optional GitHub username allowlist enforced host-side before booting a microVM.
	authors?: [...(string & != "")]
	// Optional OR of match rules: an issue is eligible if it matches at least
	// one rule (in addition to passing top-level label, authors, and excludeLabels).
	any?: [...#GitHubIssuesRule]
	// When true, also consider issues with open "blocked by" dependencies or
	// open sub-issues. Useful for read-only maintenance agents (e.g., polishing
	// issue descriptions) that should still run on blocked or parent issues.
	includeBlocked?: bool
}

// #GitHubPathsReconciler walks directories matching path patterns in the agent's repos,
// offering one path per poll in rotation and skipping paths whose tree SHA
// hasn't changed since the last completed audit.
#GitHubPathsReconciler: {
	// Path patterns to expand against each repo's default branch tree via the
	// GitHub API. Supports single-segment "*" globs (e.g. "internal/*", "cmd/*")
	// and exact directory paths (e.g. "internal/dispatcher" or ".").
	// Required unless every repo has an entry in repoPaths.
	paths?: [string & != "", ...(string & != "")]
	// Path patterns that replace paths for one of the agent's repos, by
	// owner/name as spelled in repos.
	repoPaths?: [=~"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$"]: [string & != "", ...(string & != "")]
}

// #GitHubPRsReconciler polls open pull requests across the agent's repos and
// starts a run only when a non-fork PR has failed CI checks, merge conflicts,
// or unresolved review threads from trusted reviewers.
#GitHubPRsReconciler: {
	// Optional prefix matched against the PR head branch name (e.g. "agent/").
	branchPrefix?: string & != ""
	// Optional required label (case-insensitive).
	label?: string & != ""
	// Skip PRs carrying any of these labels (case-insensitive).
	excludeLabels?: [...(string & != "")]
	// Optional GitHub username allowlist on the PR author (case-insensitive).
	authors?: [...(string & != "")]
	// Skip PRs that have one or more assignees.
	skipAssigned: *true | bool
	// Skip PRs that have reached this many non-merge commits.
	maxCommits: *5 | (int & >=1)
	// Report failed CI check runs as findings.
	includeCI: *true | bool
	// Report merge conflicts as findings.
	includeConflicts: *true | bool
	// Report unresolved review threads from trusted reviewers as findings.
	includeReviews: *true | bool
	// Report trusted PR conversation comments posted after the last push as findings.
	includeComments: *false | bool
	// Optional GitHub username allowlist for trusted reviewers (case-insensitive).
	// When unset, repo owners, members, and collaborators are trusted.
	reviewers?: [...(string & != "")]
}

// #GitHubReviewsReconciler polls open pull requests across the agent's repos and
// starts a run for the latest commit of a non-fork PR that has no conflicts,
// passed CI and has no completed review. Needs checksIdentity.
#GitHubReviewsReconciler: {
	// Optional prefix matched against the PR head branch name (e.g. "agent/").
	branchPrefix?: string & != ""
	// Optional required label (case-insensitive).
	label?: string & != ""
	// Skip PRs carrying any of these labels (case-insensitive). They get a
	// skipped check.
	excludeLabels?: [...(string & != "")]
	// Optional GitHub username allowlist on the PR author (case-insensitive).
	authors?: [...(string & != "")]
	// Skip PRs that have one or more assignees.
	skipAssigned: *true | bool
	// Only review PRs that change a file in these paths, with the same patterns
	// as githubPaths. Others get a skipped check.
	paths?: [...(string & != "")]
	// Optional name of the check that shows the review, "hl-agents/<agent>" by
	// default. Agents that review the same repo need different names.
	checkName?: string & != ""
}

// #GitHubBranchReconciler polls the default branch of the agent's repos and
// starts a run when a check failed on its latest commit and no fix PR is open.
#GitHubBranchReconciler: {
	// Start of the name of the branches for fixes. The run works on
	// <branchPrefix>-<commit>, and an open PR from any branch with this prefix
	// holds back other runs.
	branchPrefix: *"agent/fix-main" | (string & =~"^agent/[A-Za-z0-9_][A-Za-z0-9_-]*([.][A-Za-z0-9_-]+)*$")
}

// #Reconciler selects how an agent finds its work.
#Reconciler: {
	githubIssues: #GitHubIssuesReconciler
} | {
	githubPaths: #GitHubPathsReconciler
} | {
	githubPRs: #GitHubPRsReconciler
} | {
	githubReviews: #GitHubReviewsReconciler
} | {
	githubBranch: #GitHubBranchReconciler
}

// #UsageLimit stops an agent from starting runs once its model subscription is
// used beyond maxPercent, in any of its rate limit windows. The limit rises as
// each window's reset gets closer, up to 95%.
#UsageLimit: {
	// Subscription the agent runs on. Agents with the same plan share its usage.
	// "claude" needs cli "claude" and a command that starts Claude Code in
	// interactive mode, which reports its usage. "google" needs cli "agy":
	// before each run, hl-agentd checks the plan's usage in a short microVM
	// that only runs "agy usage --json", and "agy models" when model needs it.
	plan:       "claude" | "google"
	maxPercent: int & >=1 & <=100
}

// #Issues configures how hl-agentd files and reconciles GitHub issues for an
// audit agent's findings. Needs issuesIdentity and a githubPaths reconciler.
#Issues: {
	// Maximum number of open managed issues per audited path.
	maxOpenIssues: *5 | (int & >=1)
	// Extra labels applied when an issue is created, in addition to the host's
	// managed label (hl:<agent>:<path>). Later updates leave non-managed labels
	// alone. No labels are added by default.
	labels?: [...(string & != "")]
}

// #CLI is a CLI that an agent can run, and the settings that depend on it.
#CLI: {
	image: schema.#Image
	// Program the image runs. It sets how hl-agentd passes the prompt, model,
	// usage report and tool instructions, and where transcripts go by
	// default: "claude" for Claude Code, "agy" for the Antigravity CLI. agy
	// runs once with the prompt when command ends with "-p", and opens its
	// interface otherwise. Its usageLimit must use plan "google".
	cli: *"claude" | "claude" | "agy"
	// Optional model for every run with this CLI. For Claude Code, a family name such as
	// "claude-opus" or an alias such as "opus" follows the latest model of its
	// family, while a full name stays fixed. For agy, a name without its
	// version, such as "claude-opus-high", runs the latest match that "agy
	// models" lists before each run, at medium effort when it names none, while
	// a full ID or display name stays fixed. When omitted, the CLI's default
	// applies. command must not also choose one.
	model?: string & != "" & !~"^-"
	command: [...string] | *[]
	usageLimit?: #UsageLimit
	oauth?:      #OAuthMount
	// Where the agent writes its session transcripts in the guest, by default
	// where cli does (/root/.claude/projects for Claude Code,
	// /root/.gemini/antigravity-cli/brain for agy). hl-agentd
	// mounts a new host folder there for each run and keeps it after the run.
	transcriptPath?: string & =~"^/[^:,]*$"
}

// #RateLimit is the most runs that can start in any period of a given length.
#RateLimit: {
	limit: int & >=1
	// Go duration above zero, such as "1h" or "24h".
	per: string
}

// #Agent defines one declarative agent profile compiled into fleet.json.
#Agent: {
	// The CLIs that the agent can run, in order of preference. Each run uses the
	// first one whose plan is under its usageLimit, so only the last one can
	// leave usageLimit out.
	clis: [#CLI, ...#CLI]
	repos: [...(=~"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")]
	// Memory of each run's microVM, at least "256m", as podman run --memory takes it.
	memory: *"2g" | =~"^[1-9][0-9]*[mg]$"
	ttl:    *"30m" | string
	// Most runs in any period of each length. A run starts only while all of
	// them have room. An empty list sets no limit.
	rateLimits: *[{limit: 10, per: "24h"}] | [...#RateLimit]
	// Most runs per UTC day on one work item found by the reconciler.
	dailyAttempts: *2 | (int & >=1)
	// Most runs that the reconciler, schedule or "hl-agentctl reconcile" can have
	// going at once, counting those started by hand. Each has its own microVM
	// with memory of its own.
	concurrency: *1 | (int & >=1)
	// How long the run's Rex tab stays open after the agent finishes, as a Go
	// duration. "0s" closes it right away. The agent starting again, such as
	// after a prompt, restarts the wait.
	keepOpen: *"2m" | string
	// Optional octo-sts trust policy identity (in <owner>/.github) used by
	// hl-agentd to mint per-run GitHub tokens via the host SPIRE agent.
	stsIdentity?: string
	// Optional octo-sts trust policy identity that hl-agentd uses to post the
	// agent's question on its issue and to record the answer. Its token stays
	// on the host. It must differ from every agent's stsIdentity and needs a
	// githubIssues reconciler. Questions are off when it's not set.
	questionIdentity?: string & != ""
	// Optional octo-sts trust policy identity that hl-agentd uses to list open
	// managed issues before an audit run and reconcile what the agent reports
	// with the report_findings tool into GitHub issues after a successful exit.
	// Its token stays on the host. It must differ from every agent's stsIdentity
	// and needs a githubPaths reconciler. Findings reconciliation is off when
	// it's not set.
	issuesIdentity?: string & != ""
	// Optional settings for GitHub issues filed from an audit agent's findings.
	// Needs issuesIdentity and a githubPaths reconciler.
	issues?: #Issues
	// Optional octo-sts trust policy identity that hl-agentd uses to publish
	// what the agent reports with the report_review tool as a check on the
	// commit. Its token stays on the host. It must differ from every agent's
	// stsIdentity. A githubReviews reconciler requires it, and no other
	// reconciler can have it.
	checksIdentity?: string & != ""
	// Optional domain allowlist (exact host or "*.suffix"). Empty allows broad
	// public HTTP/HTTPS while always blocking RFC1918/LAN/loopback/Tailscale.
	allowHosts?: [...string]
	// Time between runs, as a Go duration. An agent with a reconciler can't have
	// one: use rateLimits to limit how often it runs.
	schedule?: string
	// Optional work source. The agent starts as soon as hl-agentd found and
	// queued work, the agent has room for a run and its limits allow. hl-agentd
	// only consumes quota and boots a microVM when the reconciler yields
	// actionable work.
	reconciler?: #Reconciler
	// Go text/template prompt appended to command on reconciled runs (put "-p"
	// at the end of command for headless print mode, or omit it for interactive
	// TUI mode with live Rex output and takeover). Available fields: .Agent,
	// .Repo, .Label, .Branch, .Data, and reconciler-specific fields such as
	// .Issue.{Number,Title,Body,HTMLURL}, .PR, and .Findings.
	prompt?: string
	// Optional skills, by name, each a map of file names to their text, such
	// as {"SKILL.md": "..."}. Every skill needs a SKILL.md. Skill and file
	// names must be plain: letters, digits, ".", "_" and "-", without a
	// leading dot or "..". hl-agentd mounts each one read-only into the
	// microVM where cli reads personal skills (/root/.claude/skills/<name>
	// for Claude Code, /root/.gemini/antigravity-cli/skills/<name> for agy),
	// only for this agent and with what it had when the run started. A skill
	// holds at most 256 KiB of text. Skills are instructions to the agent:
	// review them like code and keep secrets out.
	skills?: [string]: {
		"SKILL.md": string
		[string]:   string
	}
	if reconciler != _|_ {
		prompt:    string & != ""
		schedule?: error("schedule and reconciler can't both be set: remove schedule, and limit how often the agent runs with rateLimits")
	}
}

// #GitHubSource configures polling GitHub once for all agents.
#GitHubSource: {
	// octo-sts trust policy identity to poll GitHub with. Required when an agent
	// of the fleet has a reconciler. Its token stays on the host. It must differ from
	// every agent's stsIdentity, and its policy needs issues: read,
	// pull_requests: read and contents: read.
	observerIdentity?: string & != ""
	// Time between polls, as a Go duration above zero.
	pollInterval: *"2m" | (string & != "")
}

// #Sources configures the places that agents' work comes from.
#Sources: {
	github?: #GitHubSource
}

// #Events lets hl-agentd accept events from a relay on the host.
#Events: {
	// Host of the relay's hl service. It must be the fleet's own host, because
	// the relay mounts the event socket's folder.
	relayHost: string

	// Group ID of the relay that may send events, which is the uid of its hl
	// service. It must differ from the fleet's uid.
	relayGID: int & >=1000 & <=9999
}

// #Fleet is a host module that configures crun-krun, a lingering Rex Server,
// and the hl-agentd dispatcher on a systemd host.
#Fleet: {
	module: "agents.fleet"

	user:       *"agents" | string
	uid:        *3000 | (int & >=1000)
	home:       *"/var/lib/hl-agents" | (string & =~"^/")
	network:    *"hl-agents" | string
	proxyPort:  *3128 | (int & >=1024 & <=65535)
	proxyImage: schema.#Image | *"ghcr.io/pdeslaur/hl-agents/proxy:latest"
	tailscale: *true | bool
	// Tailnet device name when tailscale is enabled. Defaults to "<host>-agents".
	tailscaleHostname?: string
	// When true, registers the fleet user's systemd slice as a SPIRE workload
	// (spiffe://<trustDomain>/host/<host>/<user>) and exposes the host SPIRE
	// Workload API socket to hl-agentd for octo-sts GitHub token minting.
	spiffe: *false | bool
	if spiffe {
		#exports: spiffe: workloads: (user): "user@\(uid).service"
	}
	// When true, hl-agentd mints each agent's stsIdentity token with the agent's
	// own identity, spiffe://<trustDomain>/agent/<name>, instead of the fleet
	// user's. It turns on spiffe and needs SPIRE 1.15.2 or later. WARNING: a
	// compromised hl-agentd, or any process of the fleet user, can then act as
	// every SPIRE workload on the host, except admin and downstream ones. Use it
	// only on a host without sensitive services.
	agentIdentities: *false | bool
	if agentIdentities {
		spiffe: true
		let fleet = agents
		#exports: spiffe: delegated: agent: {for name, _ in fleet {(name): {}}}
	}

	// Rex release binary installed to /usr/local/bin/rex.
	rex: schema.#Artifact | *{
		url:     "https://blob.superlogical.com/download/rex/stable/fd6318a2a8b1aeb29f554dc25d55aaaa8febbdb0/rex-linux-amd64.tar.gz"
		sha256:  "5edbd023e837b88cc376b547ac0c8408091930ba61cb941e5b429da1e22a19ac"
		extract: "rex"
	}

	// Days to keep each run's transcripts, counted from the run's start.
	transcriptRetentionDays: *90 | (int & >=1)

	// Settings of each source of work, shared by all agents. An agent with a
	// reconciler needs github.observerIdentity.
	sources?: #Sources

	// Accept events on a socket that only the relay's group, user and root can
	// reach. Off when it's not set.
	events?: #Events

	agents: [Name=string]: #Agent
}
