---
title: Agent
weight: 2
aliases:
  - /reference/configuration/
---

An agent is a CLI in a container image, with the repositories it works on and the limits on its runs. Look up here the fields of one agent in a [fleet]({{< relref "/reference/fleet" >}})'s `agents`, except the options of its [`trigger`]({{< relref "/reference/triggers" >}}).

This agent works on open issues labeled `agent`, at most four times a day:

```cue
agents: "issues": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "--dangerously-skip-permissions", "-p"]
		oauth: {
			hostPath:  "/var/lib/hl-agents/oauth/claude.json"
			guestPath: "/root/.claude/.credentials.json"
		}
	}]
	repos:       ["example/app"]
	schedule:    "15m"
	dailyCap:    4
	stsIdentity: "agents"
	trigger: githubIssues: label: "agent"
	prompt: "Fix issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}"
}
```

## `#Agent`

An agent and the limits on its runs. Only `clis` is always required.

| Field | Type | Default | Description |
|---|---|---|---|
| `clis` | list of one or more [`#CLI`](#cli) | *required* | The CLIs that the agent can run, in order of preference. Each run uses the first one whose plan is [under its `usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}). |
| `repos` | list of `"owner/name"` | `[]` | The GitHub repositories the agent may work on. See [Choose a repository]({{< relref "/guides/give-agents-work/start-a-run-by-hand#choose-a-repository" >}}). |
| `memory` | string, a whole number of `m` or `g`, `"256m"` or more | `"2g"` | The memory of each run's microVM, written as for `podman run --memory`. A program that needs more is killed. |
| `ttl` | string, a Go duration | `"30m"` | How long a run can take before `hl-agentd` ends it, with its tab and microVM. See [Time limit]({{< relref "/learn/what-limits-a-run#time-limit" >}}). |
| `dailyCap` | int, 1 or more | `10` | The most runs the agent can start per UTC day. See [Daily cap]({{< relref "/learn/what-limits-a-run#daily-cap" >}}). |
| `dailyAttempts` | int, 1 or more | `2` | The most runs per UTC day on [one issue, pull request or path]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) found by `trigger`. |
| `keepOpen` | string, a Go duration, `"0s"` or more | `"2m"` | How long the run's Rex tab stays open after the agent [finishes]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}). `"0s"` closes it right away. |
| `stsIdentity` | string | None | The name of the octo-sts trust policy used to mint a [GitHub token]({{< relref "/guides/configure-agents/let-an-agent-push" >}}) for each run. It needs `spiffe: true` on the fleet. |
| `questionIdentity` | string, not the same as `stsIdentity` | None, which turns questions off | The name of the octo-sts trust policy that `hl-agentd` uses to post the agent's [question]({{< relref "/reconcilers/questions-and-answers" >}}) and record your answer. It needs a `githubIssues` trigger. |
| `issuesIdentity` | string, not the same as `stsIdentity` | None, which turns filing issues off | The name of the octo-sts trust policy that `hl-agentd` uses to turn an audit's [findings]({{< relref "/reconcilers/repository-paths#after-the-run" >}}) into GitHub issues. It needs a `githubPaths` trigger. |
| `issues` | [`#Issues`](#issues) | None | Settings for the issues filed from an audit's findings. It needs `issuesIdentity`. |
| `allowHosts` | list of strings | None, which allows every public host | The hosts the agent should use, as exact names or `*.suffix`. It's [not a hard boundary]({{< relref "/reference/security-limits#open-egress-and-allowhosts" >}}). |
| `schedule` | string, a Go duration | None | The time between [scheduled runs]({{< relref "/learn/what-starts-a-run#schedules" >}}), such as `"6h"` |
| `trigger` | [`#Trigger`]({{< relref "/reference/triggers#trigger" >}}) | None | Where to look for work. With a trigger, a scheduled run only starts when there's some. |
| `prompt` | string, a Go template | None | The prompt for scheduled runs and `hl-agentctl reconcile`. It's required, and can't be empty, when you set `trigger`. |
| `skills` | map of skill name to a map of file name to text | None | The [skills](#skills) that the agent can use |

**`hl check` doesn't validate `ttl` and `schedule`.** With an invalid `ttl`, `hl-agentd` uses 30 minutes. With an invalid `schedule`, the agent never runs on its own.

**`prompt` is added to the end of the CLI's `command`, as one argument.** Runs that you start with `hl-agentctl run` don't use it. See [Prompt variables]({{< relref "/reference/prompt-variables" >}}) for the variables it can use.

**Claude Code reports when it finishes, for `keepOpen`.** `hl-agentd` mounts a folder at `/run/hl-agents/finish` and adds hooks to `--settings`. If a Claude Code build doesn't report background tasks to its `Stop` hook, its tab isn't closed until it exits. It isn't a security boundary: an agent can report that it finished early or never, but can only end its own run.

### Deploy an agent on its own

`agent.#Agent`, from `github.com/pdeslaur/hl-agents/modules/agent`, is an agent that you apply with `hl agent apply`, without applying its host. Add it to your lab's `workloads`:

```cue
workloads: "readme-check": agent.#Agent & {
	host: "srv01"
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "-p"]
	}]
	repos:  ["example/app"]
	prompt: "Compare the README with the code. Print what is out of date."
}
```

It takes every field of `#Agent`, and these:

| Field | Type | Default | Description |
|---|---|---|---|
| `host` | string | *required* | The host to run on, which needs a [fleet]({{< relref "/reference/fleet" >}}) |
| `user` | string | `"agents"` | The fleet's `user`. The two must match. |
| `home` | string, an absolute path | `"/var/lib/hl-agents"` | The fleet's `home`. The two must match. |

## `#CLI`

A CLI that an agent can run, and the settings that depend on it. Only `image` is always required.

| Field | Type | Default | Description |
|---|---|---|---|
| `image` | [image]({{< relref "/reference/fleet#images" >}}) | *required* | The agent's container image. Each run pulls it again if there's a newer one. |
| `cli` | `"claude"` or `"agy"` | `"claude"` | The program that the image runs: Claude Code or the [Antigravity CLI]({{< relref "/guides/configure-agents/use-agy" >}}). [Some settings depend on it](#settings-that-depend-on-cli). |
| `model` | string, not empty and not starting with `-` | None, which uses the CLI's default | The [model](#models) for every run with this CLI. |
| `command` | list of strings | `[]` | The command to run. When it's empty, the run uses the image's default. |
| `usageLimit` | [`#UsageLimit`](#usagelimit) | None | Stop using this CLI for new runs once its model subscription is used beyond a percentage. Every entry of `clis` but the last needs one, because the entries after it would never be used. |
| `oauth` | [`#OAuthMount`](#oauthmount) | None | A credential file to mount in the microVM |
| `transcriptPath` | string, an absolute path with no `:` or `,` | Where `cli` writes them: `"/root/.claude/projects"` for Claude Code, `"/root/.gemini/antigravity-cli/brain"` for `agy` | Where the agent writes its session transcripts in the microVM. Each run gets a new host folder there, which is [kept after the run]({{< relref "/guides/fix-problems/read-a-past-run" >}}). |

### Settings that depend on `cli`

`cli` sets the default `transcriptPath`, and how `hl-agentd` passes the prompt, `model`, the usage report and the question instructions. `hl check` fails if you set something that the program can't do. With `"agy"`:

- `command` must end with `-p`.
- `command` must not pass `--settings` when `questionIdentity` is set.
- `usageLimit` must use plan `"google"`.

### Models

`hl-agentd` passes `model` to the agent's CLI, after the prompt: `--model <model>` for both Claude Code and `agy`. It applies to every run with that CLI, scheduled or started with `hl-agentctl run`, even one with its own command.

```cue {partial=true}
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

**`agy` also accepts full model IDs and display names.** IDs such as `claude-opus-5-5-medium` and display names such as `Orchestrator (Neon)` stay fixed. Run `agy models` to list them. Claude models on `agy` only need `*.googleapis.com` in `allowHosts`.

**Set the model in one place.** `hl check` fails if `command` has `--model` too, and `hl-agentd` refuses a run whose own command has it. Without `model`, the CLI chooses, and that default can change.

## `#Issues`

How `hl-agentd` files an audit's findings as GitHub issues. See [Repository paths]({{< relref "/reconcilers/repository-paths#after-the-run" >}}) for when it opens, updates and closes them.

| Field | Type | Default | Description |
|---|---|---|---|
| `maxOpenIssues` | int, 1 or more | `5` | Maximum number of open managed issues per audited path |
| `labels` | list of non-empty strings | None | Labels to add when an issue is created, next to its [managed label]({{< relref "/reconcilers/repository-paths#after-the-run" >}}). |

## Skills

`skills` maps each skill's name to its files, by file name. The agent gets them read-only, [where its `cli` looks for skills]({{< relref "/guides/configure-agents/add-skills#where-the-agent-finds-its-skills" >}}):

```cue {partial=true}
agents: "issue-triage": skills: "issue-format": "SKILL.md": """
	---
	name: issue-format
	description: How to write a GitHub issue. Use it whenever you draft or edit one.
	---

	Start with one sentence that states the problem.
	"""
```

To load skills from files, see [Add skills]({{< relref "/guides/configure-agents/add-skills" >}}). `hl check` fails if a skill breaks one of these limits:

| Part | Limit |
|---|---|
| Files | A `SKILL.md` is required. Files are text, and a skill can't have subfolders. |
| Skill and file names | Letters, digits, `.`, `_` and `-`, at most 255 bytes. They can't start with `.` or contain `..`. |
| Size | At most 256 KiB per skill, all its files together |

**Each [run]({{< relref "/learn/how-a-run-works" >}}) gets the skills its agent had when the run started.** `hl-agentd` writes a copy for the run on the host and deletes it when the run ends. An apply during a run reaches the next one.

**An agent only gets its own skills.** It doesn't get those of other agents in the config.

**Skills in the image or the repository keep working.** A skill in the config hides one of the same name in the image's folder for that `cli`.

## `#UsageLimit`

How much of a model subscription can be used before the agent stops starting runs on it. See [Usage limit]({{< relref "/learn/what-limits-a-run#usage-limit" >}}) for how the limit works, and [Keep part of your subscription]({{< relref "/guides/configure-agents/keep-part-of-your-subscription" >}}) to set one up.

| Field | Type | Default | Description |
|---|---|---|---|
| `plan` | `"claude"` or `"google"` | *required* | The subscription the CLI runs on. `"claude"` needs `cli: "claude"`, and `"google"` needs `cli: "agy"`. |
| `maxPercent` | int, 1 to 100 | *required* | No run starts on the plan once this percentage of any of the plan's limits is used. It rises as each limit's reset gets closer, up to 95%. |

### How usage is measured

| Plan | Limits | How `hl-agentd` gets the usage |
|---|---|---|
| `"claude"` | 5-hour and 7-day | Each interactive run saves it from Claude Code's status line, after the first response |
| `"google"` | 5-hour and weekly, for the quota group of `model` | A check before each run, in a microVM of its own |

**Agents with the same plan share its usage.** Each can have its own `maxPercent`. The two plans are separate, so a full Google plan never holds back a Claude agent, or the other way round.

**A Claude agent must run without `-p`.** `hl-agentd` sets the status line with a `--settings` argument at the end of the command, and Claude Code doesn't run it with `-p`. `hl check` doesn't report this.

**The Google check runs `agy usage --json`.** It happens before each run that gets to this entry of `clis`. Its microVM gets the agent's `image`, its `oauth` file and the proxy, but no clone, prompt or GitHub token. It needs `sh` in the image, and runs the first word of `command` as `agy`.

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
