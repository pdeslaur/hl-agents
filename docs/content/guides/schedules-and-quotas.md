---
title: Schedules and Quotas
weight: 2
---

Set a usage limit to keep part of your model subscription for yourself. For schedules, see [Run on a schedule]({{< relref "/guides/run-on-a-schedule" >}}) and [What starts a run]({{< relref "/learn/what-starts-a-run" >}}). For all five run limits, see [What limits a run]({{< relref "/learn/what-limits-a-run" >}}).

## Usage limit

A [usage limit]({{< relref "/learn/what-limits-a-run#usage-limit" >}}) stops an agent from starting runs once your model subscription reaches `maxPercent` of any rate-limit window. This agent stops starting runs once 60% of any of your Claude plan's limits is used, by agents or by you:

```cue
agents: "deps": {
	clis: [{
		image:      "ghcr.io/example/agent-claude:latest"
		command:    ["claude"]
		usageLimit: {plan: "claude", maxPercent: 60}
	}]
	repos: ["example/app"]
}
```

There are two plans:

| Plan | `cli` | Limits | How `hl-agentd` gets the usage |
|---|---|---|---|
| `"claude"` | `"claude"` | 5-hour and 7-day | Each run saves it from Claude Code's status line |
| `"google"` | `"agy"` | 5-hour and weekly, for the quota group of the agent's `model` | A check before each run, in a microVM of its own |

Agents with the same plan share its usage, and each can have its own `maxPercent`. The two plans keep separate usage, so a full Google plan never holds back a Claude agent, or the other way round. `hl check` fails if `plan` and `cli` don't match.

**A Claude agent must run Claude Code in interactive mode.** `hl-agentd` adds a `--settings` argument at the end of the command, which makes Claude Code's status line save the plan's usage. The status line doesn't run with `-p`.

**A Google agent's usage is checked before each run.** `hl-agentd` starts a microVM with the agent's `image`, its `oauth` file and the proxy, and runs `agy usage --json` there through `sh`, with the first word of `command` as `agy`. It gets no clone, prompt or GitHub token, and has two minutes. `agy` reports two independent quota groups: one for Gemini models (such as `gemini-4-neon-medium` and `Orchestrator (Neon)`) and one for Claude and GPT models (such as `claude-opus-5-5-medium`). Each agent is checked against its `model`'s group, so a full Gemini group doesn't hold back a Claude-on-`agy` agent, or the other way round. Without `model`, every group applies and the fullest one decides. A [name without its version]({{< relref "/reference/configuration#models" >}}) is looked up with `agy models` in the same microVM, and the agent is checked against the group of the model it will run. The check adds one short microVM boot before every run that gets to it in the agent's `clis`.

```cue
agents: "triage": {
	clis: [{
		cli:     "agy"
		image:   "ghcr.io/example/agent-agy:latest"
		command: ["agy", "-p"]
		model:   "gemini-neon-medium"
		oauth: {
			hostPath:  "/var/lib/hl-agents/oauth/agy.json"
			guestPath: "/root/.gemini/antigravity-cli/antigravity-oauth-token-unified"
		}
		usageLimit: {plan: "google", maxPercent: 60}
	}]
	repos: ["example/app"]
}

agents: "worker": {
	clis: [{
		cli:     "agy"
		image:   "ghcr.io/example/agent-agy:latest"
		command: ["agy", "-p"]
		model:   "claude-opus"
		oauth: {
			hostPath:  "/var/lib/hl-agents/oauth/agy.json"
			guestPath: "/root/.gemini/antigravity-cli/antigravity-oauth-token-unified"
		}
		usageLimit: {plan: "google", maxPercent: 60}
	}]
	repos: ["example/app"]
}
```

**Claude usage is only as recent as the last run.** `hl-agentd` doesn't see what you use between runs. The next run can then start over the limit, and it updates the usage. Without a report, runs aren't limited.

**A failed Google check doesn't hold runs back.** If the microVM doesn't start, times out or writes no valid report, `hl-agentd` logs it and starts the run.

**It isn't a security boundary.** The usage comes from a microVM, so a Claude agent can report a wrong one, and a Google agent's image runs its own check. [`dailyCap`]({{< relref "/learn/what-limits-a-run#daily-cap" >}}) still applies.
