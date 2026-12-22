---
title: What starts a run
weight: 3
---

An agent only runs when something asks `hl-agentd` to start it: you, or a schedule. Knowing what starts a run tells you when work happens and why a schedule sometimes waits.

This agent runs on its own every six hours on `example/app`:

```cue
agents: "deps": {
	image:       "ghcr.io/example/agent-claude:latest"
	command:     ["claude", "-p"]
	prompt:      "Update the dependencies, run the tests and open a pull request."
	repos:       ["example/app"]
	stsIdentity: "agents"
	schedule:    "6h"
}
```

## Ways to start a run

| Way | How you start it | Uses `prompt` | Uses `trigger` |
|---|---|---|---|
| By hand | [`hl-agentctl run`]({{< relref "/reference/hl-agentctl#run" >}}) or [`POST /runs`]({{< relref "/reference/http-api#post-runs" >}}) | No | No |
| Interactive session | [`hl agent run`]({{< relref "/guides/interactive-runs" >}}) | No | No |
| Schedule | [`schedule`]({{< relref "/reference/configuration#agent" >}}) on the agent | Yes | If set |
| Manual sweep | [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) or [`POST /reconcile`]({{< relref "/reference/http-api#post-reconcile" >}}) | Yes | If set |

**A manual sweep does what a schedule does, right away.** Without a `trigger`, [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) starts a run using the agent's [`prompt`]({{< relref "/reference/configuration#agent" >}}). With a `trigger`, it polls for work first and only starts a run when it finds some.

## Schedules

**The first scheduled run starts one interval after the schedule loads.** With `schedule: "6h"`, that's six hours after `hl-agentd` starts. When `hl-agentd` reloads agent configs without restarting (such as after `hl agent apply`), only added agents and agents whose `schedule` changed start a fresh interval. Restarting `hl-agentd` starts every interval again.

**The next interval starts when a scheduled run ends.** An agent with `schedule: "15m"` waits 15 minutes after its last scheduled run finishes before starting again, however long that run took.

**With a `trigger`, a schedule runs a reconciler.** A **reconciler** is the whole loop — find work, check limits, run the agent, follow up — selected by [`trigger`]({{< relref "/reference/configuration#trigger" >}}). Both a schedule and `hl-agentctl reconcile` only start a run when the reconciler finds work. See [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}).

## When a schedule skips a run

A scheduled run doesn't start when:

- **The agent is already running.** Runs that you start by hand count too.
- **The agent reached its [`dailyCap`]({{< relref "/learn/what-limits-a-run#daily-cap" >}}).**
- **The agent's plan is over its [`usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}).**
- **The agent is [paused]({{< relref "/learn/what-limits-a-run#pause" >}}).**
- **Its `trigger` found no work.**

`hl-agentd` logs the reason and tries again at the next interval.

**A hung agent can overlap with the next run.** Once a run hits its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}) or `hl-agentd` restarts, `hl-agentd` stops counting it as running even if its microVM is still alive, so the schedule can start another run.

Next, read [What limits a run]({{< relref "/learn/what-limits-a-run" >}}), or follow [Run on a schedule]({{< relref "/guides/run-on-a-schedule" >}}) to put an agent on a schedule.
