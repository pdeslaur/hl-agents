---
title: GitHub Tokens
weight: 4
---

`hl-agentd` can mint a short-lived GitHub token for each run. You need this for agents that push branches, open pull requests or work on private repositories. By default, runs get no token.

The host proves who it is with [SPIRE](https://spiffe.io/docs/latest/spire-about/), and [octo-sts](https://github.com/octo-sts/app) exchanges that proof for a GitHub token. There's no personal access token to store.

## Before you start

- **SPIRE on the host.** `hl` sets it up when your lab has an `identity`. See [its identity example](https://github.com/pdeslaur/hl/tree/main/examples/04-identity).
- **An issuer that octo-sts can reach.** octo-sts checks the host's identity with OpenID Connect discovery. Set `identity.server.jwtIssuer` to a public HTTPS address that serves your SPIRE server's discovery document and keys.
- **The octo-sts app.** [Install it](https://github.com/apps/octo-sts/installations/new) on the account or organization that owns your repositories. Give it access to those repositories and to `.github`.
- **`gh` in the agent's image.** Git uses it to sign in to GitHub.

## Turn on tokens

1. Set `spiffe` on the fleet and `stsIdentity` on the agent:

   ```cue
   modules: "fleet": fleet.#Fleet & {
   	spiffe: true
   	agents: "claude": {
   		image:       "ghcr.io/example/agent-claude:latest"
   		command:     ["claude"]
   		repos:       ["example/app"]
   		stsIdentity: "agents"
   	}
   }
   ```

2. Add a trust policy to the owner's `.github` repository. The file's name must match `stsIdentity`, so here it's `.github/chainguard/agents.sts.yaml` in `example/.github`:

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
   | `subject` | `spiffe://<trust domain>/host/<host>/<user>`, where the user is the fleet's, `agents` by default |
   | `permissions` | What the token can do |
   | `repositories` | The repositories it covers, without the owner |

3. Apply the host:

   ```bash
   hl host apply srv01
   ```

If an agent has repositories with different owners, each owner needs the policy.

## What the token covers

**The trust policy sets the token's access, not the run.** `hl-agentd` asks for a token for the repository's owner, so each token covers every repository in the policy, not only the one the run works on. The agent's `repos` don't limit it.

**Always list `repositories`.** Without it, the token covers every repository of that owner that the octo-sts app can access.

**All agents on a host share one identity.** A policy can't tell them apart. Use a separate policy and `stsIdentity` for each set of permissions, but don't rely on the policy to check which agent is asking.

**The token isn't renewed.** GitHub makes these tokens expire after one hour. If an agent works longer than that, it can't push any more, whatever its `ttl`.

**The token isn't revoked when the run ends.** `hl-agentd` leaves it to expire.

## What the microVM receives

A run gets these variables when the agent has a `stsIdentity` and the run has a repository:

| Variable | Value |
|---|---|
| `GH_TOKEN` | The GitHub token |
| `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_0`, `GIT_CONFIG_VALUE_0` | Make Git sign in to `https://github.com` with `gh auth git-credential` |
| `GIT_AUTHOR_NAME`, `GIT_COMMITTER_NAME` | `hl-agents[bot]` |
| `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_EMAIL` | `hl-agents[bot]@users.noreply.github.com` |

Every run gets these, with or without a token:

| Variable | Value |
|---|---|
| `HTTP_PROXY`, `HTTPS_PROXY`, `http_proxy`, `https_proxy` | The address of the [egress proxy]({{< relref "/security/network-access" >}}) |
| `NO_PROXY`, `no_proxy` | `localhost,127.0.0.1` |
| `IS_SANDBOX` | `1`. |

A run on an issue also gets `HL_AGENTS_QUESTION_FILE` when the agent has a [`questionIdentity`]({{< relref "/guides/questions" >}}). It names the file the agent writes its question to. The `questionIdentity` token isn't passed to the microVM.

**The SPIRE socket stays on the host.** Only `hl-agentd` uses it. The microVM gets the GitHub token, not the identity it was minted with.

**The token isn't in the host's process list.** `hl-agentd` passes it to Podman in a temporary file that only the fleet user and root can read, and deletes the file when the run ends.

## If minting fails

The run fails before the microVM starts, and it counts against the agent's `dailyCap`. `hl-agentctl runs` shows the reason:

| Error | What to check |
|---|---|
| `SPIRE GitHub auth is not configured` | `spiffe` isn't `true` on the fleet |
| `fetch SPIRE JWT-SVID` | The host's SPIRE agent isn't running, or doesn't know the fleet user |
| `octo-sts exchange` | The policy's name, `issuer`, `subject` or `repositories`, or the app's access |

With a `trigger`, a failure while looking for work doesn't start a run; see [Sweep now]({{< relref "/reconcilers/how-reconcilers-work#sweep-now" >}}) for how `hl-agentctl reconcile` reports repository errors.
