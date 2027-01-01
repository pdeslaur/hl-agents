---
title: Let an agent push
weight: 1
aliases:
  - /guides/let-an-agent-push/
  - /guides/github-tokens/
---

Give an agent a short-lived GitHub token for each run, so it can push a branch and open a pull request. By default, runs get no token.

Read [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) first. It explains what the token covers and how to reduce the risk.

## Before you start

- **SPIRE on the host.** `hl` sets it up when your lab has an `identity`. See [its identity example](https://github.com/pdeslaur/hl/tree/main/examples/04-identity).
- **An issuer that octo-sts can reach.** Set `identity.server.jwtIssuer` to a public HTTPS address that serves your SPIRE server's OpenID Connect discovery document and keys.
- **The octo-sts app.** [Install it](https://github.com/apps/octo-sts/installations/new) on the account or organization that owns your repositories. Give it access to those repositories and to `.github`.
- **`git` and `gh` in the agent's image.** Git uses `gh` to sign in to GitHub.
- **Model credentials on the host.** The agent works unattended, so it needs a file to mount with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}).

## Turn on tokens

1. Add a trust policy to the owner's `.github` repository. For `example/app`, create `.github/chainguard/agents.sts.yaml` in `example/.github`:

   ```yaml
   issuer: https://spire.example.com
   subject: spiffe://lab.example.com/host/srv01/agents

   permissions:
     contents: write
     issues: read
     pull_requests: write

   repositories:
     - app
   ```

   | Field | Value |
   |---|---|
   | `issuer` | Your `jwtIssuer` |
   | `subject` | `spiffe://<trust domain>/host/<host>/<user>`, where the user is the fleet's, `agents` by default. With [`agentIdentities`]({{< relref "/reference/fleet#agent-identities" >}}), `spiffe://<trust domain>/agent/<agent>`, such as `spiffe://lab.example.com/agent/claude` |
   | `permissions` | What the token can do |
   | `repositories` | The repositories it covers, without the owner |

   If the agent's `repos` have different owners, add the policy for each owner.

2. In your lab, set `spiffe` on the [fleet]({{< relref "/reference/fleet#fleet" >}}) and `stsIdentity` on the [agent]({{< relref "/reference/agent#agent" >}}). `stsIdentity` is the policy's file name without `.sts.yaml`:

   ```cue
   package lab

   import "github.com/pdeslaur/hl-agents/modules/fleet"

   hosts: srv01: modules: "fleet": fleet.#Fleet & {
   	spiffe: true
   	agents: "claude": {
   		clis: [{
   			image:   "ghcr.io/example/agent-claude:latest"
   			command: ["claude", "--dangerously-skip-permissions", "-p"]
   			oauth: {
   				hostPath:  "/var/lib/hl-agents/oauth/claude.json"
   				guestPath: "/root/.claude/.credentials.json"
   			}
   		}]
   		prompt:      "Fix one typo in the docs. Commit, push the branch you are on and open a pull request with `gh pr create`."
   		repos:       ["example/app"]
   		stsIdentity: "agents"
   	}
   }
   ```

   Claude Code works without approval prompts [by default]({{< relref "/reference/agent#settings-that-depend-on-cli" >}}), even without `--dangerously-skip-permissions`.

3. Apply the host:

   ```bash
   hl host apply srv01
   ```

4. Start a run with the agent's `prompt`, on the host:

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile claude
   ```

   The command waits for the run and prints its record.

5. Check that the pull request is there, from a machine where you're signed in to `gh`:

   ```bash
   gh pr list --repo example/app
   ```

   Its branch is `agent/` followed by the run's `label`.

To start the agent without a command, [run it on a schedule]({{< relref "/guides/give-agents-work/run-on-a-schedule" >}}) or give it a [reconciler]({{< relref "/reconcilers/how-reconcilers-work" >}}), which needs [one more identity](#add-a-read-only-identity-for-triggers). For the variables that a run gets with its token, see [Guest files and variables]({{< relref "/reference/guest-files-and-variables#github-and-proxy-variables" >}}).

## Add a read-only identity for reconcilers {#add-a-read-only-identity-for-triggers}

A fleet that has an agent with a [`reconciler`]({{< relref "/reference/reconcilers#reconciler" >}}) also needs an `observerIdentity`, a trust policy that can only read. All agents on the host share it, and its token stays on the host.

1. Add the policy to the owner's `.github` repository, next to the first one. For `example/app`, create `.github/chainguard/hl-agents-reader.sts.yaml` in `example/.github`:

   ```yaml
   issuer: https://spire.example.com
   subject: spiffe://lab.example.com/host/srv01/agents

   permissions:
     contents: read
     issues: read
     pull_requests: read

   repositories:
     - app
   ```

   In `repositories`, list those of every agent with a `reconciler`. If they have different owners, add the policy for each owner.

2. Set `observerIdentity` on the [fleet]({{< relref "/reference/fleet#githubsource" >}}) to the policy's file name without `.sts.yaml`. It must differ from every agent's `stsIdentity`:

   ```cue
   sources: github: observerIdentity: "hl-agents-reader"
   ```

3. Check the spec, then apply the host:

   ```bash
   hl check
   hl host apply srv01
   ```

## If minting fails

The run fails before the microVM starts, and [pauses the agent]({{< relref "/learn/what-limits-a-run#pause" >}}). `hl-agentctl runs` shows the reason:

| Error | What to check |
|---|---|
| `SPIRE GitHub auth is not configured` | `spiffe` isn't `true` on the fleet. `hl check` doesn't report this. |
| `fetch SPIRE JWT-SVID` | The host's SPIRE agent isn't running, or doesn't know the fleet user. With [`agentIdentities`]({{< relref "/reference/fleet#agent-identities" >}}), it may not know the agent: the error names the identity and selector of the missing entry. Apply the SPIRE server's service. For an agent applied on its own, also check that its [`uid`]({{< relref "/reference/agent#deploy-an-agent-on-its-own" >}}) is the fleet's. |
| `octo-sts exchange` | The policy's name, `issuer`, `subject` or `repositories`, or the app's access |

With a `reconciler`, a failure while looking for work doesn't start a run; see [Sweep now]({{< relref "/reconcilers/how-reconcilers-work#sweep-now" >}}) for how `hl-agentctl reconcile` reports repository errors.
