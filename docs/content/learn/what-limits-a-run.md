---
title: What limits a run
weight: 4
---

An unattended agent can burn through your model subscription, retry a broken setup or hang in a microVM. Five limits keep runs in check, and most of them are on by default.

| Limit | What it counts | When it resets |
|---|---|---|
| Daily cap | Runs an agent starts | Midnight UTC |
| Daily attempts | Runs on one issue, pull request or path | Midnight UTC, or when you answer the agent's question on the issue |
| Usage limit | How much of your model subscription is used | When the plan's own limit does |
| Time limit | How long one run takes | Every run |
| Pause | Runs in a row that fail before the agent starts | When a run starts, or `hl-agentd` restarts |

This agent runs at most four times a day, waits up to an hour per run and stops once 60% of its Claude subscription is used:

```cue
agents: "deps": {
	clis: [{
		image:      "ghcr.io/example/agent-claude:latest"
		command:    ["claude"]
		usageLimit: {plan: "claude", maxPercent: 60}
	}]
	repos:    ["example/app"]
	dailyCap: 4
	ttl:      "1h"
}
```

## Daily cap

By default, each agent can start 10 runs per UTC day ([`dailyCap`]({{< relref "/reference/configuration#agent" >}})). The count is saved on disk, so restarting `hl-agentd` doesn't reset it. See it in the `QUOTA` column of [`hl-agentctl agents`]({{< relref "/reference/hl-agentctl#agents" >}}).

**Every way of starting a run uses the same cap, and failed runs count.** `hl-agentd` counts the run before it mints a token or clones the repository, so a failure never gives the run back. A run that's refused (such as for a disallowed repository) and a sweep that finds no work don't count.

**The cap counts runs, not cost.** It doesn't limit tokens, time or how many runs you start at once by hand.

## Daily attempts

By default, a reconciler tries the same issue, pull request or path at most twice per UTC day ([`dailyAttempts`]({{< relref "/reference/configuration#agent" >}})). Once an item uses its attempts, `hl-agentd` passes it over until midnight UTC and picks the next one.

**Attempts only apply to work found by a `trigger`.** A run that fails before the agent starts gives its attempt back, unless midnight UTC passed during the run. Answering an agent's [question]({{< relref "/reconcilers/questions-and-answers" >}}) on an issue resets that issue's attempts.

## Usage limit

By default, there is no [`usageLimit`]({{< relref "/reference/configuration#usagelimit" >}}). Set one to keep part of your model subscription for yourself: once your plan reaches `maxPercent` of any rate-limit window, `hl-agentd` starts no run on it until that window resets, including runs you start by hand.

**An agent with several [`clis`]({{< relref "/reference/configuration#agent" >}}) runs on the first one under its limit.** `hl-agentd` checks them in order before each run, so the agent goes back to the first once it has room. If none has, the run is refused. Only a usage limit makes it try the next CLI: a run that fails for another reason doesn't.

**Two kinds of run don't switch to another `cli`.** A run with its own command only tries the first entry. A resumed [interactive run]({{< relref "/guides/interactive-runs" >}}) keeps the `cli` it started with, because another can't read its conversation.

**The limit rises as each reset gets closer.** What you keep (`100 - maxPercent`) shrinks evenly across each window, because anything left at the reset is lost. With `maxPercent: 60`, agents can use 60% of a 5-hour limit right after it resets, 80% halfway through and up to 95% near the end (unless `maxPercent` is higher). A run already in progress isn't stopped.

See [Schedules and Quotas]({{< relref "/guides/schedules-and-quotas#usage-limit" >}}) to set up a Claude or Google usage limit.

## Time limit

By default, [`ttl`]({{< relref "/reference/configuration#agent" >}}) is `"30m"`. The timer starts when the Rex session opens, so it includes pulling the image. When `ttl` is reached, `hl-agentd` marks the run `failed` with exit code 1 and deletes the clone (except for [interactive runs]({{< relref "/guides/interactive-runs" >}})).

**By default, `ttl` doesn't stop the microVM.** With [`keepOpen`]({{< relref "/reference/configuration#agent" >}})`: true`, `ttl` only limits how long `hl-agentd` waits (other than [finished runs]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}})), so a hung agent can outlive it until you close its session, which also removes the microVM within a minute. With `keepOpen: false`, or in an [interactive run]({{< relref "/guides/interactive-runs" >}}), `hl-agentd` ends the session and removes the microVM when `ttl` is reached.

## Pause

When a run fails before the agent starts, `hl-agentd` pauses the agent instead of retrying a broken setup. A run fails this way when `hl-agentd` can't mint a GitHub token, clone the repository or create its folders, when Rex can't open the session, or when Podman exits `125`, `126` or `127` (such as a missing `oauth` file).

**The pause only holds back schedules.** It lasts 10 minutes and doubles with each failure in a row, up to 2 hours, while other agents keep running. The pause isn't saved on disk, so restarting `hl-agentd` clears it. When a pause expires by itself, the failure count stays, so another failure in a row pauses for longer.

**A run that starts clears the pause.** After fixing the setup, run [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) or [`hl-agentctl run`]({{< relref "/reference/hl-agentctl#run" >}}) — both ignore the pause. See active pauses in the `PAUSED` column of [`hl-agentctl agents`]({{< relref "/reference/hl-agentctl#agents" >}}).
