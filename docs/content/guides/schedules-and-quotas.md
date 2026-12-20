---
title: Schedules and Quotas
weight: 2
---

A schedule starts an agent at a fixed interval. Quotas limit how often an agent runs and how long `hl-agentd` waits for it. Set them when you want an agent to work unattended.

This agent checks a repository every six hours, at most four times a day:

```cue
agents: "deps": {
	image:    "ghcr.io/example/agent-claude:latest"
	command:  ["claude", "-p"]
	prompt:   "Update the dependencies, run the tests and open a pull request."
	repos:    ["example/app"]
	schedule: "6h"
	dailyCap: 4
	ttl:      "1h"
}
```

| Field | Default | What it sets |
|---|---|---|
| `schedule` | None | The time between runs |
| `dailyCap` | `10` | The most runs the agent can start per UTC day |
| `dailyAttempts` | `2` | The most runs per UTC day on one issue found by `trigger` |
| `usageLimit` | None | How much of your model subscription can be used before the agent stops starting runs |
| `ttl` | `"30m"` | How long `hl-agentd` waits for a run |
| `closeAfter` | `"2m"` | How long a finished run waits before its session closes |

`schedule`, `ttl` and `closeAfter` are Go durations, such as `"90m"` or `"1h30m"`. There's no unit for days, and no cron syntax.

**`hl check` doesn't validate durations.** With an invalid `schedule`, the agent never runs on its own, and `hl-agentd` only logs a warning. With an invalid `ttl`, it uses 30 minutes.

## How a schedule works

**The first run starts one interval after `hl-agentd` does.** With `"6h"`, that's six hours later, not right away. Restarting `hl-agentd` starts the interval again. Changing the fleet with `hl host apply` restarts it.

**A scheduled run uses the agent's `prompt` if it has one.** `hl-agentd` adds it to the end of `command`. See [Write the prompt]({{< relref "/guides/github-issues#write-the-prompt" >}}) for the fields it can use. In v0.2.0, the latest release, `hl-agentd` adds `-p` before the prompt itself, so leave `-p` out of `command` there.

**Without a `trigger`, use one repository per scheduled agent.** A schedule can't choose between several, so the run gets an empty `/work` and no GitHub token.

**With a `trigger`, the schedule looks for work first.** It only starts a run when it finds some. See [Working From GitHub Issues]({{< relref "/guides/github-issues" >}}).

## When a run is skipped

A scheduled run doesn't start when:

- **The agent is already running.** Runs that you start by hand count too.
- **The agent reached its `dailyCap`.**
- **The agent's plan is over its `usageLimit`.**
- **Its `trigger` found no work.**

`hl-agentd` logs the reason and tries again at the next interval.

**A long scheduled run can be followed by another right away.** If an interval passes while a scheduled run is still going, the next run starts as soon as it ends. It doesn't matter how many intervals passed, only one run is made up. Set `schedule` longer than `ttl` to avoid this.

**A hung agent can overlap with the next run.** Once a run reaches its `ttl`, or `hl-agentd` restarts, `hl-agentd` no longer counts it as running, even if its microVM is. The schedule can then start another one.

## Daily cap

Each agent has its own count. It goes back to zero at midnight UTC, and it's saved on disk, so restarting `hl-agentd` doesn't reset it. See it in the `QUOTA` column:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl agents
```

**Every way of starting a run uses the same quota.** That includes schedules, `hl-agentctl run` and `hl-agentctl reconcile`.

**A run that fails still counts.** The count goes up before `hl-agentd` mints a token and clones the repository, so it isn't given back if one of those fails. A run that's refused, for example for a repository the agent may not use, doesn't count. Neither does a sweep that finds no work.

**The cap counts runs, not cost.** It doesn't limit the time, tokens or money a run uses. To limit what agents take from a subscription, set a [usage limit](#usage-limit). It also doesn't limit how many runs you start at once by hand.

## Attempts on one issue

**An agent works on the same issue at most twice a day.** When a run ends without a pull request, the issue still matches the `trigger`. After `dailyAttempts` runs on it, `hl-agentd` passes it over until midnight UTC and picks the next one. Runs that fail count too.

## Usage limit

A usage limit keeps part of a model subscription for you. This agent stops starting runs once 60% of any of your Claude plan's limits is used, by agents or by you:

```cue
agents: "deps": {
	image:      "ghcr.io/example/agent-claude:latest"
	command:    ["claude"]
	repos:      ["example/app"]
	usageLimit: {plan: "claude", maxPercent: 60}
}
```

`"claude"` is the only plan. It covers the 5-hour and 7-day limits of a Claude subscription. Agents with the same plan share its usage, and each can have its own `maxPercent`.

**The agent must run Claude Code in interactive mode.** `hl-agentd` adds a `--settings` argument at the end of the command, which makes Claude Code's status line save the plan's usage. The status line doesn't run with `-p`.

**The limit rises as the reset gets closer.** What you keep, `100 - maxPercent`, is only worth keeping while there's time to use it. So it shrinks evenly over each window: with `maxPercent: 60`, agents can use 60% of a 5-hour limit right after it resets, 80% halfway through, and up to 95% near the end. The last 5% is always kept for you, unless `maxPercent` is higher. The 7-day limit works the same way.

**Once over the limit, runs wait for the reset.** `hl-agentd` logs which limit was reached and when it resets. Runs that you start by hand with `hl-agentctl` are refused too.

**Usage is only as recent as the last run.** `hl-agentd` doesn't see what you use between runs. The next run can then start over the limit, and it updates the usage. Without a report, runs aren't limited.

**A run that has started isn't stopped.** It can go over the limit, so leave some margin.

**It isn't a security boundary.** The usage comes from the microVM, so an agent can report a wrong one. `dailyCap` still applies.

## Finished runs

An interactive Claude Code session doesn't exit when its work is done. `hl-agentd` closes it instead, once the agent has been finished for `closeAfter`, so the next run doesn't wait for `ttl`:

```text
starts ──► pull request open ──► finished for 2 minutes ──► session closes ──► next run
```

The run is recorded as `succeeded`. Newer than v0.2.0.

**Finished means Claude Code ended its turn with nothing left going.** A background task that it started, such as a test run, keeps the run going until the task ends and Claude Code ends its turn again.

**Activity restarts the wait.** A run starts working again when it gets a prompt or uses a tool. While you're attached to its session in Rex, it stays open, and the wait starts over when you leave. Scripts that use the `rex` command, such as `rex send`, don't count as being attached.

**Closing a session deletes the clone.** Work the agent didn't push is lost, so make your prompt push before it ends. The [transcripts]({{< relref "/guides/transcripts" >}}) are kept.

**Set `closeAfter: "off"` to keep finished sessions open.** The run then goes on until the agent exits or reaches its `ttl`, as before:

```cue
agents: "claude": {
	image:      "ghcr.io/example/agent-claude:latest"
	command:    ["claude"]
	repos:      ["example/app"]
	closeAfter: "off"
}
```

**Closing needs the fleet's state directory.** Each run gets a folder there, mounted at `/run/hl-agents/finish`, that only its own microVM can write to. Claude Code reports that it's finished through hooks that `hl-agentd` adds to the `--settings` argument.

**A run that never says it's finished isn't closed.** That includes a Claude Code version too old to report its background tasks to its `Stop` hook. Such a run waits for its `ttl`.

## Time limit

The `ttl` starts when the Rex session does, so it includes the time to pull the image. When it's reached, `hl-agentd` marks the run as `failed` with exit code 1 and deletes the clone.

**`ttl` doesn't stop the microVM.** Only [finished runs](#finished-runs) are closed. `ttl` limits how long `hl-agentd` waits, so an agent that hangs can outlive it. To stop the agent, end its session with `rex kill`, as shown in [Dispatching Runs]({{< relref "/guides/dispatching-runs#watch-a-run-in-rex" >}}).
