---
title: Security Model
weight: 1
---

hl-agents isolates agents with two things: a microVM around each run, and a proxy between the microVMs and the internet. They protect your host and your network. They don't protect what you give the agent, so know the limits on this page before you give one credentials.

## The boundary

**The microVM separates the agent from the host.** Each run has its own kernel and is removed when the agent exits. It runs in rootless Podman, as the dedicated fleet user, not as root.

**The proxy separates the agent from your network.** The microVMs are on an internal network with no gateway. The proxy is their way out, and it refuses private addresses. See [Network Access]({{< relref "/security/network-access" >}}).

## What the agent can reach

| Resource | Access |
|---|---|
| The clone at `/work` | Read and write. It's a copy, deleted after the run. |
| The file you mount with `oauth` | Read only |
| Its own [transcript]({{< relref "/guides/transcripts" >}}) folder | Read and write. It's kept after the run. |
| Other runs' transcripts | Not mounted |
| The GitHub token, with `stsIdentity` | Full use, until it expires |
| Its own question folder, with `questionIdentity` | Read and write. What it writes there can be [posted on its issue]({{< relref "/reconcilers/questions-and-answers" >}}). Deleted after the run. |
| The `questionIdentity` token | Not given. `hl-agentd` keeps it on the host. |
| The public internet | Open by default, through the proxy |
| Private, loopback, link-local, multicast and Tailscale addresses | Blocked by the proxy |
| The rest of the host's files | Not mounted |
| The SPIRE socket | Not mounted |
| The `hl-agentd` and Rex sockets | Not mounted |
| Other microVMs that are running | Not blocked. They share one network. |

## Limits

**Public egress is open by default.** An agent can send anything it can read to the internet, including its credentials.

**`allowHosts` is not a hard boundary.** The proxy identifies an agent by the username in its proxy URL, which code in the microVM can change or omit. Private addresses are blocked either way. See [Limit an agent to some hosts]({{< relref "/security/network-access#limit-an-agent-to-some-hosts" >}}).

**`ttl` does not stop the microVM by default.** With `keepOpen: true`, an agent that hangs can outlive its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}) and keep its credentials and network access until you [end its session and remove its microVM]({{< relref "/guides/dispatching-runs#watch-a-run-in-rex" >}}). Set `keepOpen: false` to do both when `ttl` is reached.

**The SPIRE socket stays on the host.** Only `hl-agentd` uses it. The microVM receives only the resulting GitHub token, but it can use that token for everything the [trust policy]({{< relref "/guides/github-tokens#what-the-token-covers" >}}) allows, on every repository the policy covers.

**Transcripts keep what the agent saw.** A run's transcript can hold private code and any secret the agent printed, for as long as [`transcriptRetentionDays`]({{< relref "/guides/transcripts#how-long-transcripts-are-kept" >}}) says. Only the fleet user can read them.

**Questions are published.** With [`questionIdentity`]({{< relref "/reconcilers/questions-and-answers" >}}), an agent's question is posted on its issue, which anyone can read on a public repository. `hl-agentd` neutralizes mentions and HTML comments, but it can't tell whether the text holds private details.

**Read only doesn't mean secret.** An agent can't change the file you mount with `oauth`, but it can read it and send it somewhere.

**microVMs aren't isolated from each other's network.** All of a fleet's microVMs are on the same one, and hl-agents doesn't block connections between them. A service that one agent starts can be reachable from another.

**The fleet user holds everything.** Anyone who can act as `agents` on the host can start runs, read the mounted credentials, read the GitHub tokens of current runs and use the host's SPIRE identity for the fleet. Code that escapes a microVM would have that user's access.

**Issues and repositories can carry instructions.** An agent acts on what it reads. With a [`trigger`]({{< relref "/reconcilers/github-issues" >}}), an issue's author can edit its title and body after you label it. Files in the repository and web pages can steer an agent too, and isolation doesn't prevent that.

**The image is trusted.** It's pulled again at each run if there's a newer one, so whoever can publish it decides what runs with the agent's credentials.

## Reduce the risk

1. Give each agent only the repositories and permissions it needs. List `repositories` in the trust policy.
2. Use credentials made for the agent, which you can revoke and which have a spending limit.
3. Protect your default branch, and review each pull request before you merge it.
4. Only label issues from people you trust.
5. Keep `dailyCap` low until you know how the agent behaves.
6. Set `allowHosts` to catch mistakes, but don't count on it against hostile code.
