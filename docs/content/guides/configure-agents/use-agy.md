---
title: Use agy
weight: 2
aliases:
  - /guides/use-agy/
---

Run an agent on your Google AI plan, with the Antigravity CLI (`agy`) instead of Claude Code. The example compares a repository's README with its code.

This guide assumes [How a run works]({{< relref "/learn/how-a-run-works" >}}) and [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}).

## Before you start

- **A host with a fleet.** See [Run your first agent]({{< relref "/quick-start/run-your-first-agent" >}}).
- **An image with `agy`.** It also needs an empty `/root/.gemini/antigravity-cli/antigravity-oauth-token-unified-session` file.
- **A machine where you're signed in to `agy`.** The agent uses a copy of its sign-in token.

## Steps

1. **Copy the token to the host.** On the machine where you're signed in:

   ```bash
   scp ~/.gemini/antigravity-cli/antigravity-oauth-token-unified srv01.example.com:agy.json
   ```

   Then, on the host, move it to a place that only the fleet's user can read:

   ```bash
   sudo install -D -m 600 -o agents agy.json /var/lib/hl-agents/oauth/agy.json
   rm agy.json
   ```

2. **Add the agent to your spec.** Set [`cli`]({{< relref "/reference/agent#cli" >}}) to `"agy"`, end `command` with `-p`, and mount the token with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}):

   ```cue
   package lab

   import "github.com/pdeslaur/hl-agents/modules/fleet"

   hosts: srv01: modules: "fleet": fleet.#Fleet & {
   	agents: "readme-check": {
   		clis: [{
   			cli:     "agy"
   			image:   "ghcr.io/example/agent-agy:latest"
   			command: ["agy", "-p"]
   			model:   "gemini-neon-medium"
   			oauth: {
   				hostPath:  "/var/lib/hl-agents/oauth/agy.json"
   				guestPath: "/root/.gemini/antigravity-cli/antigravity-oauth-token-unified"
   			}
   		}]
   		prompt: "Compare the README with the code. Print what is out of date."
   		repos: ["example/app"]
   	}
   }
   ```

   For a Claude model on the same plan, set `model` to a name such as `"claude-opus"`. See [Models]({{< relref "/reference/agent#models" >}}) for the names you can use.

3. **Check the spec and apply the host.**

   ```bash
   hl check
   hl host apply srv01
   ```

4. **Start a run with the agent's `prompt`.** On the host:

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile readme-check
   ```

   Use `reconcile`, because [`hl-agentctl run` can't start an `agy` agent]({{< relref "/guides/give-agents-work/start-a-run-by-hand#before-you-start" >}}).

5. **Read the answer.** When the command returns, the run's record has `"status": "succeeded"`. [Open its session in Rex]({{< relref "/guides/set-up/watch-runs-in-rex#open-a-session" >}}) within 2 minutes to see what `agy` printed, or set a longer [`keepOpen`]({{< relref "/reference/agent#agent" >}}).

## Choose what `agy` can do without asking

**By default, `agy` approves its own actions.** `hl-agentd` adds `--dangerously-skip-permissions`, because nobody is there to answer. To choose a mode instead, put `--mode` before `-p` in `command`.

## Next steps

- [Run the agent on a schedule]({{< relref "/guides/give-agents-work/run-on-a-schedule" >}}), or give it [GitHub issues]({{< relref "/reconcilers/github-issues" >}}) to work on.
- [Keep part of your subscription]({{< relref "/guides/configure-agents/keep-part-of-your-subscription" >}}) for yourself.
