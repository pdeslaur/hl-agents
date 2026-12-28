---
title: Start a run by hand
weight: 1
aliases:
  - /guides/start-a-run-by-hand/
  - /guides/dispatching-runs/
---

Give an agent one task from the host, wait for it to finish and read its answer. The example runs a repository's tests and explains any failure.

This guide assumes [How a run works]({{< relref "/learn/how-a-run-works" >}}). For a session that you steer, see [Work with an agent yourself]({{< relref "/guides/give-agents-work/interactive-runs" >}}).

## Before you start

Nobody is there to sign in, so the agent needs model credentials from the host. This Claude Code agent mounts them with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}), and its image has the tools that the tests need:

```cue
package lab

import "github.com/pdeslaur/hl-agents/modules/fleet"

hosts: srv01: modules: "fleet": fleet.#Fleet & {
	agents: "claude": {
		clis: [{
			image:   "ghcr.io/example/agent-claude:latest"
			command: ["claude"]
			oauth: {
				hostPath:  "/var/lib/hl-agents/oauth/claude.json"
				guestPath: "/root/.claude/.credentials.json"
			}
		}]
		repos: ["example/app"]
	}
}
```

**You can't start an `agy` agent with `-p` this way.** It needs a prompt, and `hl-agentctl run` doesn't pass one, even with a command after `--`. The run fails, counts toward the agent's [`rateLimits`]({{< relref "/learn/what-limits-a-run#rate-limits" >}}) and [pauses the agent]({{< relref "/learn/what-limits-a-run#pause" >}}). Set the agent's [`prompt`]({{< relref "/reference/agent#agent" >}}) and use [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) instead. With a `reconciler`, it only starts a run if there's work.

**Without `-p`, `agy` opens and waits for someone to type.** To work in it yourself, use [`hl agent run`]({{< relref "/guides/give-agents-work/interactive-runs" >}}) instead, so that you can resume the session.

## Steps

1. **Start the run.** On the host, put the task after `--`:

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude \
     -repo example/app -label run-tests -async \
     -- claude --dangerously-skip-permissions -p "Run the tests and explain any failure."
   ```

   The command after `--` replaces the whole [`command`]({{< relref "/reference/agent#cli" >}}) of the agent's first CLI. Claude Code runs the tests without approval [by default]({{< relref "/reference/agent#settings-that-depend-on-cli" >}}), even without `--dangerously-skip-permissions`. Read [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) for the risk.

   With `-async`, the command returns once the run is accepted. See [`run`]({{< relref "/reference/hl-agentctl#run" >}}) for every option.

2. **See whether it's still going.**

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl runs
   ```

   ```text
   LABEL      AGENT   CLI     MODEL  REPO         STATUS   EXIT  SESSION  ERROR
   run-tests  claude  claude  -      example/app  running  0
   ```

3. **Read the result.** Run the same command again until `STATUS` changes:

   ```text
   LABEL      AGENT   CLI     MODEL  REPO         STATUS     EXIT  SESSION                                       ERROR
   run-tests  claude  claude  -      example/app  succeeded  0     session:01a29138-c2e8-75c9-8cd0-1ff9ca643bf1
   ```

   `succeeded` means that the agent finished, not that the tests passed. For its answer, open the `run-tests` session [in Rex]({{< relref "/guides/set-up/watch-runs-in-rex#open-a-session" >}}) before [`keepOpen`]({{< relref "/reference/agent#agent" >}}) closes it.

   If it's `failed`, see [Read a past run]({{< relref "/guides/fix-problems/read-a-past-run" >}}).

## Choose a repository

**You can leave out `-repo` if the agent has exactly one repository.** The run uses that one.

**With several repositories, a run without `-repo` gets none.** It isn't refused: `/work` has no clone, and the run gets no GitHub token. The same happens for an agent without `repos`. `/work` is then a host folder named after the label, which isn't deleted, so another run with the same label gets its files.

**A private repository needs a GitHub token.** See [Let an agent push]({{< relref "/guides/configure-agents/let-an-agent-push" >}}).
