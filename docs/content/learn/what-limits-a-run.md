---
title: What limits a run
weight: 4
---

An unattended agent can burn through your model subscription, retry a broken setup or hang in a microVM. Six limits keep runs in check, and most of them are on by default.

| Limit | What it counts | When it resets |
|---|---|---|
| Rate limits | Runs an agent starts in a period, such as 24 hours | As each run gets older than the period |
| Daily attempts | Runs on one issue, pull request, commit to review, broken commit or path | Midnight UTC, or when you answer the agent's question on the issue |
| Usage limit | How much of your model subscription is used | When the plan's own limit does |
| Runs at once | Runs of an agent that are in progress | As each run ends |
| Time limit | How long one run takes | Every run |
| Pause | Runs in a row that fail before the agent starts | When a run starts, or `hl-agentd` restarts |

This agent starts at most two runs an hour and four in 24 hours, waits up to an hour per run and stops once 60% of its Claude subscription is used:

```cue
agents: "deps": {
	clis: [{
		image:      "ghcr.io/example/agent-claude:latest"
		command:    ["claude"]
		usageLimit: {plan: "claude", maxPercent: 60}
	}]
	repos: ["example/app"]
	rateLimits: [{limit: 2, per: "1h"}, {limit: 4, per: "24h"}]
	ttl: "1h"
}
```

## Rate limits

By default, each agent can start 10 runs in any 24 hours ([`rateLimits`]({{< relref "/reference/agent#ratelimit" >}})). Add a limit with a shorter period to spread runs out, such as for an agent with a [`reconciler`]({{< relref "/reconcilers/how-reconcilers-work" >}}), which otherwise starts its next run as soon as one ends. See the use of each one in the `QUOTA` column of [`hl-agentctl agents`]({{< relref "/reference/hl-agentctl#agents" >}}).

**A run starts only when every limit has room.** Each period slides: with 2 runs per `"1h"`, a third can start one hour after the first did. Queued work waits until then, and starts by itself.

**Every way of starting a run uses the same limits, and failed runs count.** Refused runs [don't]({{< relref "/reference/agent#what-counts-toward-the-limits" >}}). The limits count runs, not tokens or time.

## Daily attempts

By default, a reconciler tries the same issue, pull request, commit to review, broken commit or path at most twice per UTC day ([`dailyAttempts`]({{< relref "/reference/agent#agent" >}})), then picks the next one. This only applies to work found by a reconciler. Some runs [give their attempt back]({{< relref "/reference/agent#what-counts-toward-the-limits" >}}).

## Usage limit

By default, there is no [`usageLimit`]({{< relref "/reference/agent#usagelimit" >}}). Set one to keep part of your model subscription for yourself: once your plan reaches `maxPercent` of any rate-limit window, `hl-agentd` starts no run on it, not even one you start by hand. A run already in progress isn't stopped.

**The limit rises as each reset gets closer**, because anything left at the reset is lost. With `maxPercent: 60`, agents can use 60% of a 5-hour limit right after it resets, and [80% halfway through]({{< relref "/reference/agent#how-the-limit-rises" >}}).

**An agent with several [`clis`]({{< relref "/reference/agent#agent" >}}) runs on the first one under its limit.** If none has room, the run is refused. [Some runs don't switch]({{< relref "/reference/agent#which-cli-a-run-uses" >}}) to another CLI.

See [Keep part of your subscription]({{< relref "/guides/configure-agents/keep-part-of-your-subscription" >}}) to set up a Claude or Google usage limit.

## Runs at once

By default, an agent has one run at a time. Set [`concurrency`]({{< relref "/reference/agent#agent" >}}) to let one with independent work, such as a reviewer, have several:

```cue {partial=true}
agents: "reviewer": concurrency: 3
```

**The agent never has two runs on the same work.** A run by a reconciler waits while another run of the agent has its [label]({{< relref "/learn/how-a-run-works#label" >}}), even in another repository. Reviews of one pull request or one commit also wait for each other.

**Runs you start with `hl-agentctl run` count, but are never held back.**

**Runs at once can go further over `usageLimit` than one could.** Those that start together see the same usage report.

## Time limit

By default, a run can take 30 minutes ([`ttl`]({{< relref "/reference/agent#agent" >}})), including the time to pull the image.

**`ttl` always ends the run.** `hl-agentd` marks it `failed`, closes its Rex tab and removes the microVM. The clone is usually deleted too, so the agent must push its work before then. See [what is deleted and what is kept]({{< relref "/reference/agent#when-a-run-reaches-its-ttl" >}}).

## Pause

When a run [fails before the agent starts]({{< relref "/reference/hl-agentctl#pauses" >}}), such as when `hl-agentd` can't mint a GitHub token, `hl-agentd` pauses the agent instead of retrying a broken setup. The pause holds back the runs that `hl-agentd` starts on its own, for a schedule, queued work or an answer, for 10 minutes at first and [longer after each failure]({{< relref "/reference/hl-agentctl#pauses" >}}).

**A run that starts clears the pause.** After fixing the setup, run [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) or [`hl-agentctl run`]({{< relref "/reference/hl-agentctl#run" >}}), which both ignore the pause. See active pauses in the `PAUSED` column of [`hl-agentctl agents`]({{< relref "/reference/hl-agentctl#agents" >}}).
