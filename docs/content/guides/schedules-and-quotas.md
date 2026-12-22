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

`schedule` and `ttl` are Go durations, such as `"90m"` or `"1h30m"`. There's no unit for days, and no cron syntax.

**`hl check` doesn't validate durations.** With an invalid `schedule`, the agent never runs on its own, and `hl-agentd` only logs a warning. With an invalid `ttl`, it uses 30 minutes.

## How a schedule works

**The first run starts one interval after `hl-agentd` does.** With `"6h"`, that's six hours later, not right away. Restarting `hl-agentd` starts the interval again. Changing the fleet with `hl host apply` restarts it.

**A scheduled run uses the agent's `prompt` if it has one.** `hl-agentd` adds it to the end of `command`. See [Write the prompt]({{< relref "/guides/github-issues#write-the-prompt" >}}) for the fields it can use.

**Without a `trigger`, use one repository per scheduled agent.** A schedule can't choose between several, so the run gets an empty `/work` and no GitHub token.

**With a `trigger`, the schedule looks for work first.** It only starts a run when it finds some. See [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}).

## When a run is skipped

A scheduled run doesn't start when:

- **The agent is already running.** Runs that you start by hand count too.
- **The agent reached its `dailyCap`.**
- **The agent's plan is over its `usageLimit`.**
- **The agent is paused**, because its last run [failed before it started](#runs-that-fail-before-the-agent-starts).
- **Its `trigger` found no work.**

`hl-agentd` logs the reason and tries again at the next interval.

**The next interval starts when a scheduled run ends.** An agent with `schedule: "15m"` starts looking for work again 15 minutes after its last scheduled run ended, however long that run took.

**A hung agent can overlap with the next run.** Once a run reaches its `ttl`, or `hl-agentd` restarts, `hl-agentd` no longer counts it as running, even if its microVM is. The schedule can then start another one.

## Daily cap

Each agent has its own count. It goes back to zero at midnight UTC, and it's saved on disk, so restarting `hl-agentd` doesn't reset it. See it in the `QUOTA` column:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl agents
```

**Every way of starting a run uses the same quota.** That includes schedules, `hl-agentctl run` and `hl-agentctl reconcile`.

**A run that fails still counts.** The count goes up before `hl-agentd` mints a token and clones the repository, so it isn't given back if one of those fails, even when the agent [never started](#runs-that-fail-before-the-agent-starts). A run that's refused, for example for a repository the agent may not use, doesn't count. Neither does a sweep that finds no work.

**The cap counts runs, not cost.** It doesn't limit the time, tokens or money a run uses. To limit what agents take from a subscription, set a [usage limit](#usage-limit). It also doesn't limit how many runs you start at once by hand.

## Attempts on one issue

**An agent works on the same issue at most twice a day.** When a run ends without a pull request, the issue still matches the `trigger`. After `dailyAttempts` runs on it, `hl-agentd` passes it over until midnight UTC and picks the next one. Runs that fail count too, unless they [failed before the agent started](#runs-that-fail-before-the-agent-starts).

## Runs that fail before the agent starts

A setup problem, such as a token that can't be minted, fails every run of the agent until you fix it. So when a run fails before the agent starts, `hl-agentd` pauses the agent instead of using up its issues' attempts.

**Such a run doesn't use an attempt on its issue.** It still counts towards `dailyCap`, which limits how often a broken setup is retried. A run fails this way when:

- `hl-agentd` can't mint its GitHub token, clone the repository or create its folders.
- Rex can't create the session.
- Podman can't start the container, and exits with `125`, `126` or `127`. A missing `oauth` file does this.

**Other failures count as attempts.** When the agent may have done some work, such as when it exits with an error or reaches its `ttl`, the attempt isn't given back. That includes a Claude Code that starts but whose sign-in is rejected: it stays open until the run reaches its `ttl` or is closed.

**The pause is for the agent, not one issue.** Schedules don't start the agent for 10 minutes. Each failure in a row doubles the pause, up to 2 hours. Other agents keep running. See it in the `PAUSED` column of `hl-agentctl agents`, with the error that caused it.

**A run that starts ends the pause.** Once you've fixed the setup, test it with `hl-agentctl reconcile` or `hl-agentctl run`, which start the agent even while it's paused.

**Restarting `hl-agentd` ends the pause too.** It isn't saved on disk.

**An attempt counted the day before isn't given back.** If midnight UTC passes during the run, the new day's attempts aren't changed.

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

There are two plans:

| Plan | `cli` | Limits | How `hl-agentd` gets the usage |
|---|---|---|---|
| `"claude"` | `"claude"` | 5-hour and 7-day | Each run saves it from Claude Code's status line |
| `"google"` | `"agy"` | 5-hour and weekly, for the quota group of the agent's `model` | A check before each run, in a microVM of its own |

Agents with the same plan share its usage, and each can have its own `maxPercent`. The two plans keep separate usage, so a full Google plan never holds back a Claude agent, or the other way round. `hl check` fails if `plan` and `cli` don't match.

**A Claude agent must run Claude Code in interactive mode.** `hl-agentd` adds a `--settings` argument at the end of the command, which makes Claude Code's status line save the plan's usage. The status line doesn't run with `-p`.

**A Google agent's usage is checked before each run.** `hl-agentd` starts a microVM with the agent's `image`, its `oauth` file and the proxy, and runs `agy usage --json` there through `sh`, with the first word of `command` as `agy`. It gets no clone, prompt or GitHub token, and has two minutes. `agy` reports two independent quota groups: one for Gemini models (such as `gemini-4-neon-medium` and `Orchestrator (Neon)`) and one for Claude and GPT models (such as `claude-opus-5-5-medium`). Each agent is checked against its `model`'s group, so a full Gemini group doesn't hold back a Claude-on-`agy` agent, or the other way round. Without `model`, every group applies and the fullest one decides. Run `agy models` to list available model names. The check adds one short microVM boot before every run of the agent.

```cue
agents: "triage": {
	cli:        "agy"
	image:      "ghcr.io/example/agent-agy:latest"
	command:    ["agy", "-p"]
	model:      "gemini-4-neon-medium"
	repos:      ["example/app"]
	oauth: {
		hostPath:  "/var/lib/hl-agents/oauth/agy.json"
		guestPath: "/root/.gemini/antigravity-cli/antigravity-oauth-token-unified"
	}
	usageLimit: {plan: "google", maxPercent: 60}
}

agents: "worker": {
	cli:        "agy"
	image:      "ghcr.io/example/agent-agy:latest"
	command:    ["agy", "-p"]
	model:      "claude-opus-5-5-medium"
	repos:      ["example/app"]
	oauth: {
		hostPath:  "/var/lib/hl-agents/oauth/agy.json"
		guestPath: "/root/.gemini/antigravity-cli/antigravity-oauth-token-unified"
	}
	usageLimit: {plan: "google", maxPercent: 60}
}
```

**The limit rises as the reset gets closer.** What you keep, `100 - maxPercent`, is only worth keeping while there's time to use it. So it shrinks evenly over each window: with `maxPercent: 60`, agents can use 60% of a 5-hour limit right after it resets, 80% halfway through, and up to 95% near the end. The last 5% is always kept for you, unless `maxPercent` is higher. The 7-day limit works the same way.

**Once over the limit, runs wait for the reset.** `hl-agentd` logs which limit was reached and when it resets. Runs that you start by hand with `hl-agentctl` are refused too.

**Claude usage is only as recent as the last run.** `hl-agentd` doesn't see what you use between runs. The next run can then start over the limit, and it updates the usage. Without a report, runs aren't limited.

**A failed Google check doesn't hold runs back.** If the microVM doesn't start, times out or writes no valid report, `hl-agentd` logs it and starts the run.

**A run that has started isn't stopped.** It can go over the limit, so leave some margin.

**It isn't a security boundary.** The usage comes from a microVM, so a Claude agent can report a wrong one, and a Google agent's image runs its own check. `dailyCap` still applies.

## Time limit

The `ttl` starts when the Rex session does, so it includes the time to pull the image. When it's reached, `hl-agentd` marks the run as `failed` with exit code 1 and deletes the clone (except for [interactive runs]({{< relref "/reference/http-api#interactive-runs" >}})).

**By default, `ttl` doesn't stop the microVM.** With `keepOpen: true`, `ttl` only limits how long `hl-agentd` waits (other than [finished runs]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}})), so an agent that hangs can outlive it until you end its session and remove its microVM, as shown in [Dispatching Runs]({{< relref "/guides/dispatching-runs#watch-a-run-in-rex" >}}). With `keepOpen: false`, `hl-agentd` ends the session and removes the microVM when `ttl` is reached.
