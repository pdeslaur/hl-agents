---
title: What starts a run
weight: 3
---

An agent only runs when something asks `hl-agentd` to start it: you, or a schedule. Knowing what starts a run tells you when work happens and why a schedule sometimes waits.

This agent runs on its own every six hours on `example/app`:

```cue
agents: "deps": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "-p"]
	}]
	prompt:      "Update the dependencies, run the tests and open a pull request."
	repos:       ["example/app"]
	stsIdentity: "agents"
	schedule:    "6h"
}
```

## Ways to start a run

| Way | How you start it | Uses `prompt` | Uses `reconciler` |
|---|---|---|---|
| By hand | [`hl-agentctl run`]({{< relref "/reference/hl-agentctl#run" >}}) or [`POST /runs`]({{< relref "/reference/http-api#post-runs" >}}) | No | No |
| Interactive session | [`hl agent run`]({{< relref "/guides/give-agents-work/interactive-runs" >}}) | No | No |
| Schedule | [`schedule`]({{< relref "/reference/agent#agent" >}}) on the agent | Yes | If set |
| Answer | [`/answer`]({{< relref "/reconcilers/questions-and-answers#answer-a-question" >}}) on an issue, for an agent with a `schedule` | Yes | Yes |
| Manual sweep | [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) or [`POST /reconcile`]({{< relref "/reference/http-api#post-reconcile" >}}) | Yes | If set |

**A manual sweep doesn't wait for the schedule.** Without a `reconciler`, [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) starts a run using the agent's [`prompt`]({{< relref "/reference/agent#agent" >}}). With a `reconciler`, it looks for work on GitHub first and only starts a run when it finds some.

## Schedules

**The first scheduled run starts one interval after the schedule loads.** With `schedule: "6h"`, that's six hours after `hl-agentd` starts. When `hl-agentd` reloads agent configs without restarting (such as after `hl agent apply`), only added agents and agents whose `schedule` changed start a fresh interval. Restarting `hl-agentd` starts every interval again.

**The next interval starts when a scheduled run ends.** An agent with `schedule: "15m"` waits 15 minutes after its last scheduled run finishes before starting again, however long that run took.

**With a [`reconciler`]({{< relref "/reference/reconcilers#reconciler" >}}), a scheduled agent finds its own work.** A **reconciler** is the whole loop: find work, check limits, run the agent, follow up. `hl-agentd` looks for work all the time and queues it, and the schedule sets how often the agent starts on it. See [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}).

## When a schedule skips a run

A schedule skips a run when the agent is already running, paused or over its limits. `hl-agentd` logs the reason and tries again at the next interval. With a `reconciler`, the work stays queued instead, and starts once the agent can run, also after `hl-agentd` restarts. See [Why didn't my agent run?]({{< relref "/guides/fix-problems/why-didnt-my-agent-run" >}}) for every skip reason and log message.

**A hung agent holds back its schedule until its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}).** `hl-agentd` then ends the run, so the schedule can start another one. To end it sooner, see [Stop a stuck agent]({{< relref "/guides/fix-problems/stop-a-stuck-agent" >}}).

Next, read [What limits a run]({{< relref "/learn/what-limits-a-run" >}}), or follow [Run on a schedule]({{< relref "/guides/give-agents-work/run-on-a-schedule" >}}) to put an agent on a schedule.
