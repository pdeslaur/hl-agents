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
- **An image with `agy`.** It also needs an empty `/root/.gemini/antigravity-cli/antigravity-oauth-token-unified-session` file. To [watch `agy` work](#watch-agy-work-or-take-over), it needs [two more files](#files-that-skip-the-first-run-setup).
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

2. **Add the agent to your spec.** Set [`cli`]({{< relref "/reference/agent#cli" >}}) to `"agy"`, end `command` with `-p` so that `agy` exits when it's done, and mount the token with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}):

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

   If the image's entrypoint is already `agy`, [leave `"agy"` out of `command`](#choose-the-command).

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

   Use `reconcile`, because [`hl-agentctl run` can't start an `agy` agent with `-p`]({{< relref "/guides/give-agents-work/start-a-run-by-hand#before-you-start" >}}).

5. **Read the answer.** When the command returns, the run's record has `"status": "succeeded"`. [Open its session in Rex]({{< relref "/guides/set-up/watch-runs-in-rex#open-a-session" >}}) within 2 minutes to see what `agy` printed, or set a longer [`keepOpen`]({{< relref "/reference/agent#agent" >}}).

## Choose the command

`command` depends on the image's entrypoint, and on whether you want to see `agy`'s interface:

| Image's entrypoint | Exits when it's done | Opens its interface |
|---|---|---|
| None | `["agy", "-p"]` | `["agy"]` |
| `agy` | `["-p"]` | `[]` |

**With an `agy` entrypoint, `command` holds only flags.** Otherwise the run fails with `Error: unexpected argument "agy"`.

## Watch `agy` work, or take over

**Without `-p`, `agy` opens its interface in the run's Rex tab.** It starts on the prompt by itself, and you can type into the tab as with Claude Code. The run ends once `agy` has been [finished for `keepOpen`]({{< relref "/reference/agent#when-a-tab-closes" >}}), or when you exit it. To start a session of your own without a prompt, use [`hl agent run`]({{< relref "/guides/give-agents-work/interactive-runs" >}}).

**If `agy` asks you something, the run waits for your answer.** Without one, it fails at its [`ttl`]({{< relref "/reference/agent#when-a-run-reaches-its-ttl" >}}).

### Files that skip the first-run setup

Without `-p`, the image must skip `agy`'s first-run setup, or `agy` stops at its first screen and never reads the prompt. Add these files:

| File in `/root/.gemini/antigravity-cli/` | Content |
|---|---|
| `settings.json` | `{"trustedWorkspaces":["/work"]}` |
| `cache/onboarding.json` | `{"consumerOnboardingComplete":true,"enterpriseOnboardingComplete":false,"onboardingComplete":true}` |

**`onboarding.json` accepts Google's terms for whoever runs the image.** Read the terms and data use that `agy` shows on its first start before you add it.

## Choose what `agy` can do without asking

**By default, `agy` approves its own actions.** `hl-agentd` adds `--dangerously-skip-permissions`, because nobody is there to answer. To choose a mode instead, put `--mode` in `command`, before `-p` if it has one.

## Next steps

- [Run the agent on a schedule]({{< relref "/guides/give-agents-work/run-on-a-schedule" >}}), or give it [GitHub issues]({{< relref "/reconcilers/github-issues" >}}) to work on.
- [Keep part of your subscription]({{< relref "/guides/configure-agents/keep-part-of-your-subscription" >}}) for yourself.
