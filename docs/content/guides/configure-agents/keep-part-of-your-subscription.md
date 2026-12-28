---
title: Keep part of your subscription
weight: 4
aliases:
  - /guides/keep-part-of-your-subscription/
  - /guides/schedules-and-quotas/
---

Stop agents from starting runs once a percentage of your Claude or Google AI plan is used, so the rest is left for you. The example sets it to 60%.

This guide assumes [Usage limit]({{< relref "/learn/what-limits-a-run#usage-limit" >}}), which explains when the limit applies and how it rises before a reset.

## Before you start

- **A host with a fleet.** See [Run your first agent]({{< relref "/quick-start/run-your-first-agent" >}}).
- **Your Claude sign-in file on the host.** The agent mounts it with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}).
- **An image where Claude Code starts without questions.** In interactive mode, it can ask you to trust `/work`. Save that answer in the image, or the run waits for you until its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}).

## Steps

1. **Set [`usageLimit`]({{< relref "/reference/agent#usagelimit" >}}) on the agent's CLI.** This agent works every 6 hours, until 60% of the plan is used:

   ```cue
   package lab

   import "github.com/pdeslaur/hl-agents/modules/fleet"

   hosts: srv01: modules: "fleet": fleet.#Fleet & {
   	agents: "readme-check": {
   		clis: [{
   			image:   "ghcr.io/example/agent-claude:latest"
   			command: ["claude", "--dangerously-skip-permissions"]
   			oauth: {
   				hostPath:  "/var/lib/hl-agents/oauth/claude.json"
   				guestPath: "/root/.claude/.credentials.json"
   			}
   			usageLimit: {plan: "claude", maxPercent: 60}
   		}]
   		prompt:   "Compare the README with the code. Print what is out of date."
   		repos:    ["example/app"]
   		schedule: "6h"
   	}
   }
   ```

   **Leave `-p` out of a Claude agent's `command`.** With `-p`, Claude Code doesn't report its usage. `hl check` still passes, but the agent is only limited if another agent on the plan reports.

2. **Check the spec and apply the host.**

   ```bash
   hl check
   hl host apply srv01
   ```

3. **Start a run now**, on the host:

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile readme-check
   ```

4. **Check that it reported the plan's usage.** When the command returns, this file's time is from the run:

   ```bash
   sudo ls -l /var/lib/hl-agents/state/usage/claude/usage.json
   ```

Once the plan is at the limit, `reconcile` fails with `usage limit reached` and scheduled runs are skipped. See [Why didn't my agent run?]({{< relref "/guides/fix-problems/why-didnt-my-agent-run" >}}) to find the reason in the log.

Repeat step 1 for every agent on the plan. One without a `usageLimit` keeps starting runs.

## Limit a Google AI plan

Set up the agent as in [Use agy]({{< relref "/guides/configure-agents/use-agy" >}}), then add a limit with plan `"google"` to its CLI. Keep the [`command` for your image]({{< relref "/guides/configure-agents/use-agy#choose-the-command" >}}):

```cue {partial=true}
agents: "readme-check": clis: [{
	cli:        "agy"
	command:    ["agy", "-p"]
	usageLimit: {plan: "google", maxPercent: 60}
	// Keep image, model and oauth as they are.
}]
```

Here `command` can end with `-p`, because `hl-agentd` checks the plan itself [before each run]({{< relref "/reference/agent#how-usage-is-measured" >}}).

## What the limit can miss

**What you use between Claude runs isn't seen until the next run.** That run can start over the limit, and then reports the usage.

**It isn't a security boundary.** The usage comes from a microVM, so an agent can report a wrong one. [`rateLimits`]({{< relref "/learn/what-limits-a-run#rate-limits" >}}) still apply.
