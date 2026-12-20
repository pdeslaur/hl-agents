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
| `ttl` | `"30m"` | How long `hl-agentd` waits for a run |

`schedule` and `ttl` are Go durations, such as `"90m"` or `"1h30m"`. There's no unit for days, and no cron syntax.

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

**The cap counts runs, not cost.** It doesn't limit the time, tokens or money a run uses. It also doesn't limit how many runs you start at once by hand.

## Time limit

The `ttl` starts when the Rex session does, so it includes the time to pull the image. When it's reached, `hl-agentd` marks the run as `failed` with exit code 1 and deletes the clone.

**`ttl` doesn't stop the microVM.** It limits how long `hl-agentd` waits, so an agent that hangs can outlive it. To stop the agent, end its session with `rex kill`, as shown in [Dispatching Runs]({{< relref "/guides/dispatching-runs#watch-a-run-in-rex" >}}).
