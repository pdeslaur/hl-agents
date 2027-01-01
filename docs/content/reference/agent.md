---
title: Agent
weight: 2
aliases:
  - /reference/configuration/
---

An agent is a CLI in a container image, with the repositories it works on and the limits on its runs. Look up here the exact rules for its runs, and the fields of one agent in a [fleet]({{< relref "/reference/fleet" >}})'s `agents`, except the options of its [`reconciler`]({{< relref "/reference/reconcilers" >}}).

This agent works on open issues labeled `agent`, with at most two runs an hour and four in 24 hours:

```cue
sources: github: observerIdentity: "hl-agents-reader"

agents: "issues": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "--dangerously-skip-permissions", "-p"]
		oauth: {
			hostPath:  "/var/lib/hl-agents/oauth/claude.json"
			guestPath: "/root/.claude/.credentials.json"
		}
	}]
	repos: ["example/app"]
	rateLimits: [{limit: 2, per: "1h"}, {limit: 4, per: "24h"}]
	stsIdentity: "agents"
	reconciler: githubIssues: label: "agent"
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
| `ttl` | string, a Go duration | `"30m"` | How long a run can take before `hl-agentd` ends it, with its tab and microVM. See [When a run reaches its `ttl`](#when-a-run-reaches-its-ttl). |
| `rateLimits` | list of [`#RateLimit`](#ratelimit) | `[{limit: 10, per: "24h"}]` | The most runs the agent can start in any period of each length. A run starts only when all of them have room. `[]` sets no limit. See [what counts](#what-counts-toward-the-limits). |
| `dailyAttempts` | int, 1 or more | `2` | The most runs per UTC day on [one issue, pull request, commit to review, broken commit or path]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) found by the `reconciler`. See [what counts](#what-counts-toward-the-limits). |
| `concurrency` | int, 1 or more | `1` | How many runs the agent can have [at once]({{< relref "/learn/what-limits-a-run#runs-at-once" >}}). Each has its own microVM, so `3` can take three times the `memory`. |
| `keepOpen` | string, a Go duration, `"0s"` or more | `"2m"` | How long the run's Rex tab stays open after the agent [finishes](#when-a-tab-closes). `"0s"` closes it right away. |
| `stsIdentity` | string | None | The name of the octo-sts trust policy used to mint a [GitHub token]({{< relref "/guides/configure-agents/let-an-agent-push" >}}) for each run. It needs `spiffe: true` on the fleet. |
| `questionIdentity` | string, not the same as any agent's `stsIdentity` | None, which turns questions off | The name of the octo-sts trust policy that `hl-agentd` uses to post the agent's [question]({{< relref "/reconcilers/questions-and-answers" >}}) and record your answer. It needs a `githubIssues` reconciler. |
| `issuesIdentity` | string, not the same as any agent's `stsIdentity` | None, which turns filing issues off | The name of the octo-sts trust policy that `hl-agentd` uses to turn an audit's [findings]({{< relref "/reconcilers/repository-paths#after-the-run" >}}) into GitHub issues. It needs a `githubPaths` reconciler. |
| `issues` | [`#Issues`](#issues) | None | Settings for the issues filed from an audit's findings. It needs `issuesIdentity`. |
| `checksIdentity` | string, not the same as any agent's `stsIdentity` | None | The name of the octo-sts trust policy that `hl-agentd` uses to publish the agent's review as a check. A [`githubReviews`]({{< relref "/reference/reconcilers#githubreviewsreconciler" >}}) reconciler requires it, and it can't be set with another one. |
| `allowHosts` | list of strings | None, which allows every public host | The hosts the agent should use, as exact names or `*.suffix`. It's [not a hard boundary]({{< relref "/reference/security-limits#open-egress-and-allowhosts" >}}). |
| `schedule` | string, a Go duration | None | The time between [scheduled runs]({{< relref "/learn/what-starts-a-run#schedules" >}}), such as `"6h"`. It can't be set with `reconciler`: use `rateLimits` to limit how often such an agent runs. |
| `reconciler` | [`#Reconciler`]({{< relref "/reference/reconcilers#reconciler" >}}) | None | Where to look for work. The agent starts as soon as there's some and its [limits]({{< relref "/learn/what-limits-a-run" >}}) allow. It can't be set with `schedule`. It needs [`observerIdentity`]({{< relref "/reference/fleet#githubsource" >}}) on the fleet. |
| `prompt` | string, a Go template | None | The prompt for runs that a `schedule`, a `reconciler` or `hl-agentctl reconcile` starts. It's required, and can't be empty, when you set `reconciler`. |
| `skills` | map of skill name to a map of file name to text | None | The [skills](#skills) that the agent can use |

**`hl check` doesn't validate `ttl` and `schedule`.** With an invalid `ttl`, `hl-agentd` uses 30 minutes. With an invalid `schedule`, the agent never runs on its own.

**`prompt` is added to the end of the CLI's `command`, as one argument.** Runs that you start with `hl-agentctl run` don't use it. See [Prompt variables]({{< relref "/reference/prompt-variables" >}}) for the variables it can use.

### Labels, clones and branches

**The default [label]({{< relref "/learn/how-a-run-works#label" >}}) is `<agent>-<Unix timestamp>`.** Pass `-label` to set another one. A reconciler sets its own, such as `issue-16`. Labels for runs on a repository can't contain spaces, `/` or `\`.

**Two runs of the same agent can't share a label at once.** The second fails because the first holds the [clone]({{< relref "/learn/how-a-run-works#clone" >}}).

**Each clone is self-contained.** `hl-agentd` makes it from a bare mirror of the repository on the host, which it updates first. It deletes the clone when the run ends or reaches its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}).

**Two kinds of run keep `/work`.** An [interactive run]({{< relref "/reference/http-api#post-interactive" >}}) keeps its clone for 7 days after last use so you can resume it. A run with no repository gets an empty `/work` directory that isn't deleted.

**A new [branch]({{< relref "/learn/how-a-run-works#branch" >}}) ignores the one on GitHub.** `hl-agentd` creates `agent/<label>` from the repository's default branch, even if `agent/<label>` already exists on GitHub. Reusing a label starts without earlier commits, so GitHub can reject a normal push. With a `githubPRs` or `githubReviews` reconciler, it checks out the pull request's existing branch instead.

### What counts toward the limits

[`rateLimits`]({{< relref "/learn/what-limits-a-run#rate-limits" >}}) count the runs of an agent, and [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) its runs on one work item. A run counts toward a rate limit until its `per` has passed since the run started, while attempts start again at midnight UTC.

| What happens | `rateLimits` | `dailyAttempts` |
|---|---|---|
| A `reconciler` starts a run | Counts | Counts |
| You start a run by hand, or a `schedule` does | Counts | Doesn't count |
| A run fails after the agent starts | Counts | Counts |
| A run [fails before the agent starts]({{< relref "/reference/hl-agentctl#pauses" >}}) | Counts | Given back, unless midnight UTC passed during the run |
| A run is refused, such as for a repository that isn't in `repos` | Doesn't count | Doesn't count |
| A sweep finds no work | Doesn't count | Doesn't count |

**A failure never gives a run back to `rateLimits`.** `hl-agentd` counts the run before it mints a token or clones the repository.

**The counts are saved on disk.** Restarting `hl-agentd` doesn't reset them.

**`rateLimits` count runs, not cost.** They don't limit tokens or time. [`concurrency`](#agent) limits how many runs go on at once.

**Runs are only remembered for the longest `per`.** When you add a longer one, runs that started before the old one don't count toward it.

**An answer resets an issue's attempts.** When you answer the agent's [question]({{< relref "/reconcilers/questions-and-answers" >}}), the issue gets a fresh set of `dailyAttempts`.

### When a run reaches its `ttl`

The [time limit]({{< relref "/learn/what-limits-a-run#time-limit" >}}) starts when the Rex tab opens, so it includes pulling the image. When it's reached, `hl-agentd` marks the run `failed` with exit code 1.

| Part of the run | At `ttl` |
|---|---|
| Rex tab and its output | Closed and lost, whatever `keepOpen` says |
| MicroVM | Removed |
| Clone | Deleted, except for an [interactive run]({{< relref "/guides/give-agents-work/interactive-runs" >}}) |
| [Transcript]({{< relref "/guides/fix-problems/read-a-past-run" >}}) | Kept |

### Session names

Runs that a reconciler starts in the same repository share a [Rex session]({{< relref "/learn/how-a-run-works#session" >}}), each in a tab named after its agent and work. Its first tab, **Overview**, shows the same list of runs as [`hl-agentctl watch`]({{< relref "/reference/hl-agentctl#watch" >}}).

| Run for | Session name | Tab name |
|---|---|---|
| Issue 118 in `example/app` | `app` | `issue-worker #118` |
| Pull request 156 in `example/app` | `app` | `pr-reviewer PR #156` |
| An audit of `internal/runner` in `example/app` | `app` | `code-audit internal/runner` |
| Commit `1a2b3c4d5e6f` of a broken `main` in `example/app` | `app` | `main-fixer main@1a2b3c4d5e6f` |
| A run started by hand, or by a `schedule` without a `reconciler` | The run's label | Chosen by Rex |

**Repositories of the same name have a session each.** The sessions of `example/app` and `other/app` are both called `app`, and the first line of the Overview tells them apart.

**A tab's name is cut at 128 bytes.**

**A run opens in the background.** The tab you're using keeps the focus.

**A run can get a session of its own.** If `hl-agentd` can't use the shared session, it opens one named after the run's label.

### When a tab closes

By default, a run's tab [closes]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}) 2 minutes after its agent finishes, and its output goes with it. Set `keepOpen` to keep it open for longer, or to `"0s"` to close it right away.

| Agent | Finishes when | The run ends |
|---|---|---|
| Claude Code or `agy` with `-p` | It exits | When it exits, so the agent can start its next run while you can still read the output |
| Claude Code without `-p` | It ends its turn with no background or scheduled tasks, or exits | When `hl-agentd` closes the tab, or when it exits. The agent's next run waits until then. |
| `agy` without `-p` | It ends its turn without an error and with no subagent or background task at work, or exits | The same |

**A run whose tab `hl-agentd` closes this way is marked `succeeded`.** For an agent that exits, `hl-agentd` records the result and removes the microVM and clone right away.

**An `agy` turn that ends in an error doesn't count as finished.** The tab stays open so you can take over. If nobody does, the run is marked `failed` at its `ttl`.

**Activity restarts the wait; being attached does not.** Sending a prompt or running a tool keeps the tab open, but the Rex app attaches to every session, so `hl-agentd` can't tell if you're looking. Unsent input is lost when the tab closes.

**Some tabs don't wait for `keepOpen`.** A run that reaches its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}) always loses its tab, and one that asks a [question]({{< relref "/reconcilers/questions-and-answers" >}}) closes at once. The tab of an [interactive run]({{< relref "/guides/give-agents-work/interactive-runs" >}}) stays open while the agent is idle, and closes as soon as you exit.

**The microVM is removed even if the tab stays open.** Podman removes it when the agent exits, and `hl-agentd` removes it when the tab closes during a run or the run reaches its `ttl`.

**The CLI reports when it finishes, for `keepOpen`.** `hl-agentd` mounts a folder at `/run/hl-agents/finish` and adds hooks: to `--settings` for Claude Code, and in a read-only `/root/.gemini/config/hooks.json` for `agy` without `-p`. If a Claude Code build doesn't report background tasks to its `Stop` hook, its tab isn't closed until it exits. It isn't a security boundary: an agent can report that it finished early or never, but can only end its own run.

### When a shared session closes

**A shared session closes an hour after its last run's tab [closed](#when-a-tab-closes)**, with its Overview. It can take a few minutes longer. If `hl-agentd` restarts, the hour starts again.

The session stays open while it has a run in progress or a tab that waits for `keepOpen`. The Overview's list of runs is deleted with the session, but [transcripts]({{< relref "/guides/fix-problems/read-a-past-run" >}}) are kept. This happens even if the issues that the runs worked on are still open.

**If you close the session yourself, it stays closed until the next run.** If you only closed the Overview, the session closes with its last run's tab. A run with a session to itself takes the session with it.

### After a restart

When `hl-agentd` [starts again]({{< relref "/learn/how-a-run-works#restarts" >}}), and before it looks for work, it picks up each run whose session is still open: it closes the tab when the agent is done, posts its question and records its result. [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}) still counts from when the tab opened, and that agent starts no run on its own in the meantime. Work that was waiting for an agent is saved on disk, so it stays queued. You can keep working in an open interactive run, and runs that start later still join the open sessions.

**A tab waiting for `keepOpen` still closes on time.** If its time passed while `hl-agentd` was down, it closes at the next start.

**The result can be lost with `keepOpen: "0s"`.** If the agent exits while `hl-agentd` is down, Rex doesn't keep its exit code. The run is recorded as `failed` with the error `result unknown`.

**Runs that can't be picked up are cleaned up.** `hl-agentd` closes the tab, removes the microVM, deletes the clone and temporary files, and logs `run interrupted by a restart` with the agent, issue and reason. A reconciler finds the work again at a later poll. This happens when:

- The session ended, such as when the host or the Rex server restarted.
- The run had no tab yet, because it was still being set up.
- The agent is no longer in the fleet's config.
- The run's clone is gone.

**A run that can't be cleaned up keeps its files.** `hl-agentd` tries again every minute, and starts no other run of that agent on the same label until it's done. Sessions and tabs that `hl-agentd` didn't open are never touched.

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
| `uid` | int, 1000 or more | `3000` | The fleet's `uid`. The two must match, because the user with this ID can get the agent's SPIFFE identity. |
| `home` | string, an absolute path | `"/var/lib/hl-agents"` | The fleet's `home`. The two must match. |

**SPIRE always gets an entry for it.** The agent can't see the fleet's [`agentIdentities`]({{< relref "/reference/fleet#agent-identities" >}}), so in a lab with an `identity`, the SPIRE server registers `spiffe://<trust domain>/agent/<name>` even when the option is off. `hl-agentd` doesn't use the entry until the option is on, but any process of the fleet's user can get the identity. `hl agent apply` doesn't apply the SPIRE server, so apply its service too before the agent's first run with the option on.

**`hl check` can't compare `uid` with the fleet's.** With another one, the agent gets no token when `agentIdentities` is on, and the user with that ID could get the agent's identity.

#### Names in SPIFFE IDs

An agent's name can have letters, digits, `.`, `_` and `-`, and can't be `.` or `..`. `hl check` refuses other names, such as `a b`, for an agent applied on its own, even in a lab without SPIRE. For the fleet's `agents`, it only does so with `agentIdentities`.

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

`cli` sets the default `transcriptPath`, and how `hl-agentd` passes the prompt, `model`, the usage report and the instructions for MCP tools. `hl check` fails if you set something that the program can't do. With `"agy"`:

- `command` ends with `-p` for a run that exits when it's done. Without `-p`, or when it's empty, `agy` opens its interface. See [which `command` your image needs]({{< relref "/guides/configure-agents/use-agy#choose-the-command" >}}).
- `command` must not pass `--print`, `--prompt`, `-i` or `--prompt-interactive`, or have `-p` anywhere but at the end.
- `command` must not pass `--settings` when `questionIdentity`, `issuesIdentity` or `checksIdentity` is set.
- `usageLimit` must use plan `"google"`.

**By default, Claude Code works without approval prompts.** `hl-agentd` adds `--dangerously-skip-permissions` to every Claude Code run, including those you start by hand, because the microVM is the isolation boundary. It also skips the warning that Claude Code shows for this flag, even when the flag is in `command`. This overrides a default permission mode saved in the image.

**To choose a permission mode, set `--permission-mode` in `command`.** For example, `["claude", "--permission-mode", "plan"]` keeps `plan`. `hl-agentd` still allows the `hl-agents` MCP tools.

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
| `claude-nosuch` | Nothing: `hl-agentd` refuses the run, which doesn't count toward `rateLimits` |

If a family has no medium model, a name without an effort level runs its latest model that has none either. The lookup runs in a short microVM before the run, the same one as the usage check if the agent has a Google [`usageLimit`](#usagelimit). If `agy` can't list its models, `hl-agentd` logs a warning and passes the name as it is, and `agy` rejects it unless it's a full name. `hl-agentd` logs the model it chose, while `hl-agentctl` shows the configured name.

**`agy` also accepts full model IDs and display names.** IDs such as `claude-opus-5-5-medium` and display names such as `Orchestrator (Neon)` stay fixed. Run `agy models` to list them. Claude models on `agy` only need `*.googleapis.com` in `allowHosts`.

**Set the model in one place.** `hl check` fails if `command` has `--model` too, and `hl-agentd` refuses a run whose own command has it. Without `model`, the CLI chooses, and that default can change.

## `#Issues`

How `hl-agentd` files an audit's findings as GitHub issues. See [Repository paths]({{< relref "/reconcilers/repository-paths#after-the-run" >}}) for when it opens, updates and closes them.

| Field | Type | Default | Description |
|---|---|---|---|
| `maxOpenIssues` | int, 1 or more | `5` | Maximum number of open managed issues per audited path |
| `labels` | list of non-empty strings | None | Labels to add when an issue is created, next to its [managed label]({{< relref "/reference/guest-files-and-variables#host-state-and-managed-labels" >}}). |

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

## `#RateLimit`

The most runs that an agent can start in any period of a given length. See [Rate limits]({{< relref "/learn/what-limits-a-run#rate-limits" >}}) for how the periods slide.

| Field | Type | Default | Description |
|---|---|---|---|
| `limit` | int, 1 or more | *required* | The most runs that can start in the period |
| `per` | string, a Go duration above zero | *required* | The length of the period, such as `"1h"` or `"24h"`. Go durations have no unit for days. |

## `#UsageLimit`

How much of a model subscription can be used before the agent stops starting runs on it. See [Usage limit]({{< relref "/learn/what-limits-a-run#usage-limit" >}}) for how the limit works, and [Keep part of your subscription]({{< relref "/guides/configure-agents/keep-part-of-your-subscription" >}}) to set one up.

| Field | Type | Default | Description |
|---|---|---|---|
| `plan` | `"claude"` or `"google"` | *required* | The subscription the CLI runs on. `"claude"` needs `cli: "claude"`, and `"google"` needs `cli: "agy"`. |
| `maxPercent` | int, 1 to 100 | *required* | No run starts on the plan once this percentage of any of the plan's limits is used. It [rises](#how-the-limit-rises) as each limit's reset gets closer. |

### How the limit rises

What you keep (`100 - maxPercent`) shrinks evenly across each of the plan's windows, because anything left at the reset is lost. Agents can use up to 95% near the end, or `maxPercent` if it's higher. With `maxPercent: 60`, for a 5-hour limit:

| Time in the window | Agents can use |
|---|---|
| Right after a reset | 60% |
| Halfway through | 80% |
| Near the end | 95% |

### Which CLI a run uses

`hl-agentd` checks the agent's `clis` in order before each run and uses the first one under its limit, so the agent goes back to the first once it has room. If none has, the run is refused.

**Only a usage limit makes a run try the next CLI.** A run that fails for another reason doesn't.

**Two kinds of run don't switch to another `cli`.** A run with its own command only tries the first entry. A resumed [interactive run]({{< relref "/guides/give-agents-work/interactive-runs" >}}) keeps the `cli` it started with, because another can't read its conversation.

### How usage is measured

| Plan | Limits | How `hl-agentd` gets the usage |
|---|---|---|
| `"claude"` | 5-hour and 7-day | Each interactive run saves it from Claude Code's status line, after the first response |
| `"google"` | 5-hour and weekly, for the quota group of `model` | A check before each run, in a microVM of its own |

**Agents with the same plan share its usage.** Each can have its own `maxPercent`. The two plans are separate, so a full Google plan never holds back a Claude agent, or the other way round.

**A Claude agent must run without `-p`.** `hl-agentd` sets the status line with a `--settings` argument at the end of the command, and Claude Code doesn't run it with `-p`. `hl check` doesn't report this.

**The Google check runs `agy usage --json`.** It happens before each run that gets to this entry of `clis`. Its microVM gets the agent's `image`, its `oauth` file and the proxy, but no clone, prompt or GitHub token. It needs `sh` in the image, and runs the first word of `command` as `agy`, or `agy` itself if `command` is empty or starts with a flag.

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
