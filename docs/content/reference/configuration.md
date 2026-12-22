---
title: Configuration
weight: 1
---

You configure hl-agents in CUE, by adding `fleet.#Fleet` to a host's modules in your `hl` spec. This page lists every field you can set.

This spec uses a field from each definition:

```cue
package lab

import (
	"github.com/pdeslaur/hl"
	"github.com/pdeslaur/hl/schema"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

hl.#Lab

hosts: srv01: {
	platform: schema.#MicroOS & {arch: "amd64"}
	ssh: host: "srv01.example.com"
	modules: "fleet": fleet.#Fleet & {
		tailscaleHostname: "srv01-rex"
		agents: "issues": {
			clis: [{
				image:   "ghcr.io/example/agent-claude:latest"
				command: ["claude", "-p"]
				oauth: {
					hostPath:  "/var/lib/hl-agents/oauth/claude.json"
					guestPath: "/root/.claude/.credentials.json"
				}
			}]
			repos:    ["example/app"]
			schedule: "15m"
			trigger: githubIssues: label: "agent"
			prompt: "Fix issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}"
		}
	}
}
```

Run `hl check` to validate a spec. It rejects fields that don't exist and values of the wrong type.

> [!NOTE]
> These docs describe the `main` branch, which can be ahead of the latest release. The [changelog](https://github.com/pdeslaur/hl-agents/blob/main/CHANGELOG.md) lists what each release added.

## `#Fleet`

The settings for a host. All of them are optional.

| Field | Type | Default | Description |
|---|---|---|---|
| `agents` | Map of name to [`#Agent`](#agent) | `{}` | The agents on this host |
| `user` | string | `"agents"` | The dedicated user that runs everything, with lingering enabled. `hl` creates it. |
| `uid` | int, 1000 or more | `3000` | The user ID and group ID of `user` |
| `home` | string, an absolute path | `"/var/lib/hl-agents"` | The home of `user`. It holds the binaries, configuration, state, clones and the `hl-agentd.sock` socket. |
| `network` | string | `"hl-agents"` | The name of the Podman network that the microVMs are on. The proxy's way out is a second network, `<network>-egress`. |
| `proxyPort` | int, 1024 to 65535 | `3128` | The port that the egress proxy listens on, inside `network` |
| `proxyImage` | [image](#images) | `"ghcr.io/pdeslaur/hl-agents/proxy:latest"` | The egress proxy's container image |
| `tailscale` | bool | `true` | Serve Rex on your tailnet |
| `tailscaleHostname` | string | `"<host>-agents"` | The name of the Rex server's device on your tailnet. It has no effect when `tailscale` is `false`. |
| `spiffe` | bool | `false` | Register `user` as a SPIRE workload, and let `hl-agentd` use the host's SPIRE agent. [`stsIdentity`](#agent) needs it. |
| `rex` | [artifact](#artifacts) | A pinned amd64 release | The Rex release to install as `/usr/local/bin/rex` |
| `transcriptRetentionDays` | int, 1 or more | `90` | How many days to keep each run's [transcripts]({{< relref "/guides/read-a-past-run" >}}), counted from when the run started. |

`#Fleet` also sets `module` to `"agents.fleet"`, which tells `hl` which module to use. You can't change it.

**`hl-agentd` and `hl-agentctl` come from your `hl` binary.** If it doesn't include them, `hl check` succeeds but `hl` doesn't install them. See [Install hl-agents]({{< relref "/guides/install-hl-agents" >}}).

**Some commands depend on `user`, `uid` and `home`.** The examples in these docs use the defaults. If you change `home`, also [tell `hl-agentctl` where the socket is]({{< relref "/reference/hl-agentctl#global-option" >}}).

### Images

An image is a container image reference that includes its registry, such as `ghcr.io/example/agent-claude:latest`. `hl check` rejects short names such as `agent-claude:latest`.

### Artifacts

`rex` is a file that `hl` downloads and checks:

| Field | Type | Default | Description |
|---|---|---|---|
| `url` | string | *required* | Where to download the file |
| `sha256` | string, 64 lowercase hex digits | *required* | The checksum of the download |
| `extract` | string | None | The path of the file to install, inside a `.tar.gz` |

The default `rex` is:

```cue
rex: {
	url:     "https://blob.superlogical.com/download/rex/stable/fd6318a2a8b1aeb29f554dc25d55aaaa8febbdb0/rex-linux-amd64.tar.gz"
	sha256:  "5edbd023e837b88cc376b547ac0c8408091930ba61cb941e5b429da1e22a19ac"
	extract: "rex"
}
```

## `#Agent`

An agent and the limits on its runs. Only `clis` is always required.

| Field | Type | Default | Description |
|---|---|---|---|
| `clis` | list of one or more [`#CLI`](#cli) | *required* | The CLIs that the agent can run, in order of preference. Each run uses the first one whose plan is [under its `usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}). `hl check` fails if an entry other than the last has no `usageLimit`, because the ones after it would never be used. |
| `repos` | list of `"owner/name"` | `[]` | The GitHub repositories the agent may work on. See [Choose a repository]({{< relref "/guides/start-a-run-by-hand#choose-a-repository" >}}). |
| `memory` | string, a whole number of `m` or `g`, `"256m"` or more | `"2g"` | The memory of each run's microVM, written as for `podman run --memory`. A program that needs more is killed. |
| `ttl` | string, a Go duration | `"30m"` | How long a run can take before `hl-agentd` ends it, with its session and microVM. See [Time limit]({{< relref "/learn/what-limits-a-run#time-limit" >}}). |
| `dailyCap` | int, 1 or more | `10` | The most runs the agent can start per UTC day. See [Daily cap]({{< relref "/learn/what-limits-a-run#daily-cap" >}}). |
| `dailyAttempts` | int, 1 or more | `2` | The most runs per UTC day on [one issue, pull request or path]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) found by `trigger`. |
| `keepOpen` | bool | `true` | Keep the [Rex session]({{< relref "/learn/how-a-run-works#session" >}}) open after the agent exits by itself. A run that reaches its `ttl` loses its session either way. |
| `closeAfter` | string, a Go duration or `"off"` | `"2m"` | How long Claude Code stays [finished]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}) before `hl-agentd` closes its session; `"off"` leaves it open. Needs the fleet's state directory (mounted per run at `/run/hl-agents/finish`) and adds hooks to `--settings`. A Claude Code build that doesn't report background tasks to its `Stop` hook isn't closed. Not a security boundary: the agent can report finished early or never, but can only end its own run. |
| `stsIdentity` | string | None | The name of the octo-sts trust policy used to mint a [GitHub token]({{< relref "/guides/let-an-agent-push" >}}) for each run. It needs `spiffe: true` on the fleet. |
| `questionIdentity` | string, not the same as `stsIdentity` | None, which turns questions off | The name of the octo-sts trust policy that `hl-agentd` uses to post the agent's [question]({{< relref "/reconcilers/questions-and-answers" >}}) on its issue and to record your answer. Its token stays on the host. It needs a `githubIssues` trigger. `hl-agentd` gives the agent an [`ask_question`]({{< relref "/reference/guest-files-and-variables#ask_question" >}}) tool, served in the microVM from its own binary, and adds when to ask to its prompt. |
| `issuesIdentity` | string, not the same as `stsIdentity` | None, which turns issue reconciliation off | The name of the octo-sts trust policy that `hl-agentd` uses to list open managed issues and reconcile an audit agent's [findings]({{< relref "/reconcilers/repository-paths#after-the-run" >}}) into GitHub issues after exit. Its token stays on the host. It needs a `githubPaths` trigger. |
| `issues` | [`#Issues`](#issues) | None | Settings for GitHub issues filed from audit findings. Needs `issuesIdentity` and a `githubPaths` trigger. |
| `allowHosts` | list of strings | None, which allows every public host | The hosts the agent should use, as exact names or `*.suffix`. It's [not a hard boundary]({{< relref "/reference/security-limits#open-egress-and-allowhosts" >}}). |
| `schedule` | string, a Go duration | None | The time between [scheduled runs]({{< relref "/learn/what-starts-a-run#schedules" >}}), such as `"6h"` |
| `trigger` | [`#Trigger`](#trigger) | None | Where to look for work. With a trigger, a scheduled run only starts when there's some. |
| `prompt` | string, a Go template | None | The prompt for scheduled runs and `hl-agentctl reconcile`. It's required, and can't be empty, when you set `trigger`. |
| `skills` | map of skill name to a map of file name to text | None | The [skills](#skills) that the agent can use |

**`hl check` doesn't validate durations.** With an invalid `ttl`, `hl-agentd` uses 30 minutes. With an invalid `closeAfter`, it uses 2 minutes. With an invalid `schedule`, the agent never runs on its own.

**`prompt` is added to the end of the CLI's `command`, as one argument.** Runs that you start with `hl-agentctl run` don't use it. See [Write the prompt]({{< relref "/guides/github-issues#write-the-prompt" >}}) for the fields it can use.

**You can also deploy an agent on its own.** [`agent.#Agent`](https://github.com/pdeslaur/hl-agents/blob/main/modules/agent/agent.cue) takes the same fields, and you apply it with `hl agent apply`.

## `#CLI`

A CLI that an agent can run, and the settings that depend on it. Only `image` is always required.

| Field | Type | Default | Description |
|---|---|---|---|
| `image` | [image](#images) | *required* | The agent's container image. Each run pulls it again if there's a newer one. |
| `cli` | `"claude"` or `"agy"` | `"claude"` | The program that the image runs: Claude Code or the [Antigravity CLI]({{< relref "/guides/use-agy" >}}). It sets how `hl-agentd` passes it the prompt, `model`, the usage report and the question instructions, and the default `transcriptPath`. `hl check` fails if you set something that `cli` can't do. `"agy"` needs a `command` that ends with `-p`, its `command` must not pass `--settings` when `questionIdentity` is set, and its `usageLimit` must use plan `"google"`. |
| `model` | string, not empty and not starting with `-` | None, which uses the CLI's default | The [model](#models) for every run with this CLI. |
| `command` | list of strings | `[]` | The command to run. When it's empty, the run uses the image's default. |
| `usageLimit` | [`#UsageLimit`](#usagelimit) | None | Stop using this CLI for new runs once its model subscription is used beyond a percentage. Required for every entry of `clis` but the last. |
| `oauth` | [`#OAuthMount`](#oauthmount) | None | A credential file to mount in the microVM |
| `transcriptPath` | string, an absolute path with no `:` or `,` | Where `cli` writes them: `"/root/.claude/projects"` for Claude Code, `"/root/.gemini/antigravity-cli/brain"` for `agy` | Where the agent writes its session transcripts in the microVM. Each run gets a new host folder there, which is [kept after the run]({{< relref "/guides/read-a-past-run" >}}). |

### Models

`hl-agentd` passes `model` to the agent's CLI, after the prompt: `--model <model>` for both Claude Code and `agy`. It applies to every run with that CLI, scheduled or started with `hl-agentctl run`, even one with its own command.

```cue
// Claude Code
agents: "issue-triage": clis: [{model: "claude-sonnet"}]
agents: "issue-worker": clis: [{model: "claude-opus"}]

// Antigravity CLI (Google AI plan)
agents: "gemini-worker": clis: [{
	cli:   "agy"
	model: "gemini-neon-medium"
}]
agents: "claude-on-agy": clis: [{
	cli:   "agy"
	model: "claude-opus"
}]
```

**A family name or alias follows the latest model, while a full name stays fixed.** For Claude Code, `claude-opus`, `claude-sonnet`, `claude-haiku` and `claude-fable` map to Claude Code's `opus`, `sonnet`, `haiku` and `fable` aliases, so they follow the latest model that Claude Code in the agent's image knows. Full names such as `claude-opus-5-5` stay fixed. Other `claude-` names without a version fail with an error. Bigger models use up a subscription faster.

**For `agy`, a name without its version runs the latest model that `agy models` lists.** `hl-agentd` looks it up before each run, and uses medium effort if the name has no effort level. If `agy` lists `claude-opus-5-5-medium`, `claude-opus-5-5-high` and `gemini-4-neon-medium`:

| `model` | Runs |
|---|---|
| `claude-opus-high` | `claude-opus-5-5-high` |
| `claude-opus` | `claude-opus-5-5-medium` |
| `gemini-neon-medium` | `gemini-4-neon-medium` |
| `claude-opus-5-5-high` | `claude-opus-5-5-high`, always |
| `claude-nosuch` | Nothing: `hl-agentd` refuses the run, which doesn't count toward `dailyCap` |

If a family has no medium model, a name without an effort level runs its latest model that has none either. The lookup runs in a short microVM before the run, the same one as the usage check if the agent has a Google [`usageLimit`](#usagelimit). If `agy` can't list its models, `hl-agentd` logs a warning and passes the name as it is, and `agy` rejects it unless it's a full name. `hl-agentd` logs the model it chose, while `hl-agentctl` shows the configured name.

**`agy` also accepts full model IDs and display names.** IDs such as `claude-opus-5-5-medium` and display names such as `Orchestrator (Neon)` stay fixed. Run `agy models` to list them. On a Google AI plan, Gemini models and Claude/GPT models have independent quota groups, and Claude models on `agy` still only need `*.googleapis.com` in `allowHosts`.

**Set the model in one place.** `hl check` fails if `command` has `--model` too, and `hl-agentd` refuses a run whose own command has it. Without `model`, the CLI chooses, and that default can change; for an `agy` agent with a Google [`usageLimit`](#usagelimit), leaving `model` unset checks every quota group so whichever is fullest decides.

## `#Issues`

How `hl-agentd` files and reconciles GitHub issues for an audit agent's findings. Needs `issuesIdentity` and a `githubPaths` trigger.

| Field | Type | Default | Description |
|---|---|---|---|
| `maxOpenIssues` | int, 1 or more | `5` | Maximum number of open managed issues per audited path |
| `labels` | list of non-empty strings | None | Extra labels applied when an issue is created, in addition to the host's managed label (`hl:<agent>:<path>`). Later updates leave non-managed labels alone. No default labels are added. |

## Skills

`skills` maps each skill's name to its files, by file name. The agent gets them read-only, [where its `cli` looks for skills]({{< relref "/guides/add-skills#where-the-agent-finds-its-skills" >}}):

```cue
agents: "issue-triage": skills: "issue-format": "SKILL.md": """
	---
	name: issue-format
	description: How to write a GitHub issue. Use it whenever you draft or edit one.
	---

	Start with one sentence that states the problem.
	"""
```

To load skills from files, see [Add skills]({{< relref "/guides/add-skills" >}}). `hl check` fails if a skill breaks one of these limits:

| Part | Limit |
|---|---|
| Files | A `SKILL.md` is required. Files are text, and a skill can't have subfolders. |
| Skill and file names | Letters, digits, `.`, `_` and `-`, at most 255 bytes. They can't start with `.` or contain `..`. |
| Size | At most 256 KiB per skill, all its files together |

**Each [run]({{< relref "/learn/how-a-run-works" >}}) gets the skills its agent had when the run started.** `hl-agentd` writes a copy for the run on the host and deletes it when the run ends. An apply during a run reaches the next one.

**An agent only gets its own skills.** It doesn't get those of other agents in the config.

**Skills in the image or the repository keep working.** A skill in the config hides one of the same name in the image's folder for that `cli`.

## `#UsageLimit`

How much of a model subscription can be used before the agent stops starting runs on it. See [Usage limit]({{< relref "/learn/what-limits-a-run#usage-limit" >}}) for how the limit works, and [Keep part of your subscription]({{< relref "/guides/keep-part-of-your-subscription" >}}) to set one up.

| Field | Type | Default | Description |
|---|---|---|---|
| `plan` | `"claude"` or `"google"` | *required* | The subscription the CLI runs on. `"claude"` needs `cli: "claude"`, and each run reports the plan's usage. `"google"` needs `cli: "agy"`, and `hl-agentd` checks the plan's usage in a short microVM before each run that gets to this entry of `clis`. |
| `maxPercent` | int, 1 to 100 | *required* | No run starts on the plan once this percentage of any of the plan's limits is used. It rises as each limit's reset gets closer, up to 95%. |

### How usage is measured

| Plan | Limits | How `hl-agentd` gets the usage |
|---|---|---|
| `"claude"` | 5-hour and 7-day | Each interactive run saves it from Claude Code's status line, after the first response |
| `"google"` | 5-hour and weekly, for the quota group of `model` | A check before each run, in a microVM of its own |

**Agents with the same plan share its usage.** Each can have its own `maxPercent`. The two plans are separate, so a full Google plan never holds back a Claude agent, or the other way round.

**A Claude agent must run without `-p`.** `hl-agentd` sets the status line with a `--settings` argument at the end of the command, and Claude Code doesn't run it with `-p`. `hl check` doesn't report this.

**The Google check runs `agy usage --json`.** Its microVM gets the agent's `image`, its `oauth` file and the proxy, but no clone, prompt or GitHub token. It needs `sh` in the image, and runs the first word of `command` as `agy`.

**Each `agy` agent is checked against its model's quota group.** One group is for Gemini models and one is for Claude and GPT models, so a full Gemini group doesn't hold back a Claude model on `agy`. Without `model`, every group applies and the fullest one decides.

**Without a usage report, runs aren't limited.** If the Google check fails or takes more than two minutes, `hl-agentd` logs it and starts the run.

## `#OAuthMount`

A file on the host that each run can read. Use it for credentials, such as the ones for your agent's model.

| Field | Type | Default | Description |
|---|---|---|---|
| `hostPath` | string, an absolute path | *required* | The file on the host. The fleet's `user` must be able to read it. |
| `guestPath` | string, an absolute path | *required* | Where the file appears in the microVM |

For an `agy` agent, mount the host's `antigravity-oauth-token-unified` file at `/root/.gemini/antigravity-cli/antigravity-oauth-token-unified`, and allow `*.googleapis.com` in `allowHosts` if you set it.

**The file is mounted read-only.** The agent can't save refreshed credentials to it. It can still [read them and send them somewhere]({{< relref "/reference/security-limits#files-runs-and-host" >}}).

## `#Trigger`

Where `hl-agentd` looks for work before it starts a run. Set one of `githubIssues`, `githubPaths`, or `githubPRs`.

| Field | Type | Default | Description |
|---|---|---|---|
| `githubIssues` | [`#GitHubIssuesTrigger`](#githubissuestrigger) | None | Which GitHub issues to work on |
| `githubPaths` | [`#GitHubPathsTrigger`](#githubpathstrigger) | None | Which repository directory paths to walk in rotation. |
| `githubPRs` | [`#GitHubPRsTrigger`](#githubprstrigger) | None | Which open pull requests to watch for CI failures, merge conflicts, unresolved review threads, or conversation comments. |

## `#GitHubPRsTrigger`

Which open pull requests in the agent's `repos` to watch for failed CI checks, merge conflicts, unresolved review threads, or conversation comments from trusted reviewers. [GitHub pull requests]({{< relref "/reconcilers/github-pull-requests" >}}) explains how `hl-agentd` picks one of them.

| Field | Type | Default | Description |
|---|---|---|---|
| `branchPrefix` | string, not empty | None | Only pick PRs whose head branch name starts with this prefix, such as `"agent/"` |
| `label` | string, not empty | None | Only pick PRs with this label (case-insensitive) |
| `excludeLabels` | list of strings, not empty | None | Skip PRs with any of these labels (case-insensitive) |
| `authors` | list of strings, not empty | None | Only pick PRs opened by one of these GitHub users (case-insensitive) |
| `skipAssigned` | bool | `true` | Skip PRs that have one or more assignees |
| `maxCommits` | int, >= 1 | `5` | Skip PRs that have reached this many non-merge commits (merge commits don't count) |
| `includeCI` | bool | `true` | Report failed CI check runs (`failure`, `timed_out`, `cancelled`, `action_required`) as findings; commit statuses aren't read. Running checks are waited for either way. |
| `includeConflicts` | bool | `true` | Report merge conflicts as findings |
| `includeReviews` | bool | `true` | Report unresolved review threads whose last reply is from a trusted reviewer as findings |
| `includeComments` | bool | `false` | Report PR conversation comments from trusted reviewers posted after the last push as findings (comments that `@mention` someone are ignored) |
| `reviewers` | list of strings, not empty | None | Optional GitHub username allowlist for trusted reviewers (case-insensitive). When unset, repository owners, members, and collaborators are trusted. |

**Fork PRs are always skipped.** `hl-agentd` checks that `head.repo` matches the repository before booting a microVM, because the microVM holds push credentials for the repository.

**Pending CI and unknown mergeability wait for the next sweep.** No microVM boots while GitHub is still computing `mergeable`, while any check run on the head commit is not yet completed, or when a PR has no findings. On private repositories, `githubPRs` needs `checks: read` in the trust policy, whatever `includeCI` is.

## `#GitHubPathsTrigger`

Which directories in the agent's `repos` to walk in rotation. [Repository paths]({{< relref "/reconcilers/repository-paths" >}}) explains how `hl-agentd` expands patterns and skips unchanged paths.

| Field | Type | Default | Description |
|---|---|---|---|
| `paths` | non-empty list of non-empty strings | *required* | Directory patterns on each repo's default branch. Supports exact directory paths (including `"."`) and single-segment `*` globs such as `"internal/*"` and `"cmd/*"`. |

**`hl-agentd` checks tree SHAs through the GitHub API before booting a microVM.** A path whose tree SHA matches its last completed run is skipped. If GitHub returns a truncated recursive tree, the sweep fails instead of guessing.

## `#GitHubIssuesTrigger`

Which open issues in the agent's `repos` to work on. An issue must match every field you set. [GitHub issues]({{< relref "/reconcilers/github-issues" >}}) explains how `hl-agentd` picks one of them.

| Field | Type | Default | Description |
|---|---|---|---|
| `label` | string, not empty | None | Only pick issues with this label. |
| `excludeLabels` | list of strings, not empty | None | Skip issues with any of these labels. |
| `authors` | list of strings, not empty | None | Only pick issues opened by one of these GitHub users. |
| `any` | list of [`#GitHubIssuesRule`](#githubissuesrule) | None | Only pick issues that match at least one of these rules. |
| `includeBlocked` | bool | `false` | Also pick issues with open "blocked by" dependencies or open sub-issues, which are skipped otherwise |

`excludeLabels`, `authors` and the rules in `any` ignore case. An empty list has no effect.

> [!WARNING]
> Without `label`, `authors` or `any`, the agent works on every open issue. On a public repository, anyone can open one and so give your agent instructions.

**Each sweep reads at most the oldest 2,000 open issues and pull requests.** `label` applies before that limit. The other fields apply after it, so issues that they skip still count, and can keep later ones from being seen.

## `#GitHubIssuesRule`

One of the rules in `any`. An issue must match every field you set in the rule.

| Field | Type | Default | Description |
|---|---|---|---|
| `label` | string, not empty | None | Match issues with this label |
| `authors` | list of strings, not empty | None | Match issues opened by one of these GitHub users |

This trigger picks issues that `alice` opened, and issues from anyone that have the label `agent`. It skips both if they have the label `blocked`:

```cue
trigger: githubIssues: {
	excludeLabels: ["blocked"]
	any: [
		{authors: ["alice"]},
		{label: "agent"},
	]
}
```

**A rule without fields matches every issue.**
