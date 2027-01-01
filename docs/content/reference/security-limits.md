---
title: Security limits
weight: 8
---

This page lists what a microVM can reach and every known limit of hl-agents' isolation. Read [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) for the overview and how to reduce the risk.

## What the microVM can reach

| Resource | Access |
|---|---|
| The clone at `/work` | Read and write. Fresh copy, deleted after the run, except interactive runs keep it for 7 days after last use and runs with no repository keep their `/work` folder. See [Clone]({{< relref "/learn/how-a-run-works#clone" >}}). |
| The file mounted with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}) | Read only |
| Its own [transcript]({{< relref "/guides/fix-problems/read-a-past-run" >}}) folder | Read and write. Kept after the run. Includes earlier runs of an interactive session when resumed. |
| Its own conversations folder, on an [interactive]({{< relref "/reference/http-api#post-interactive" >}}) `agy` run | Read and write. Kept until the session is deleted. |
| Other runs' transcripts and conversations | Not mounted |
| The usage folder, with [`usageLimit`]({{< relref "/reference/agent#usagelimit" >}}) on the `claude` plan | Read and write. Shared by every agent on that plan. |
| Its own question folder, with [`questionIdentity`]({{< relref "/reconcilers/questions-and-answers" >}}) on an issue run | Read and write. What it writes there can be posted on its issue. Deleted after the run. |
| The `questionIdentity` token | Not given. `hl-agentd` keeps it on the host. |
| Its own findings folder, with [`issuesIdentity`]({{< relref "/reconcilers/repository-paths#after-the-run" >}}) on a `githubPaths` run | Read and write. What it writes there can be filed, updated or closed as GitHub issues. Deleted after the run. |
| The `issuesIdentity` token | Not given. `hl-agentd` keeps it on the host. |
| Its own review folder, on a [`githubReviews`]({{< relref "/reference/reconcilers#githubreviewsreconciler" >}}) run | Read and write. What it writes there can be published as a check on the reviewed commit. Deleted after the run. |
| The `checksIdentity` token | Not given. `hl-agentd` keeps it on the host. |
| Its own finish folder, except for interactive runs | Read and write. Signals a finished turn. Deleted after the run. |
| [Skills]({{< relref "/reference/agent#skills" >}}), CLI config files and the [MCP tools]({{< relref "/reference/guest-files-and-variables#mcp-tools" >}}) | Read only |
| The GitHub token, with [`stsIdentity`]({{< relref "/guides/configure-agents/let-an-agent-push" >}}) | Full use, until it expires |
| The public internet | Open by default, through `hl-agents-proxy` |
| Private, loopback, link-local, multicast, Tailscale and unspecified addresses | Blocked by the proxy |
| The rest of the host's files | Not mounted |
| The SPIRE socket | Not mounted |
| The `hl-agentd` and Rex sockets | Not mounted |
| Other microVMs that are running | Not blocked. They share one network. |

## Network

**Programs must use the proxy.** The microVM sits on an internal network whose gateway doesn't forward traffic, so a program that ignores `HTTP_PROXY` and `HTTPS_PROXY` can't connect. `hl-agents-proxy` handles HTTP requests and `CONNECT` tunnels. It doesn't carry UDP.

**Cloning doesn't use the proxy.** `hl-agentd` clones the repository and mints the GitHub token on the host before the microVM starts. Pushing happens in the microVM, so it uses the proxy.

### Blocked addresses

The proxy always refuses these addresses, for every agent:

| Addresses | Ranges |
|---|---|
| Private | `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7` |
| Loopback | `127.0.0.0/8`, `::1` |
| Link-local | `169.254.0.0/16`, `fe80::/10` |
| Multicast | `224.0.0.0/4`, `ff00::/8` |
| Tailscale and carrier-grade NAT | `100.64.0.0/10`. Tailscale's IPv6 addresses are in the private range. |
| Unspecified | `0.0.0.0`, `::` |

**You can't make an exception.** Adding a private host to `allowHosts` doesn't unblock it.

**A public name doesn't get around this.** The proxy resolves the host's addresses before connecting. If any address is blocked, it refuses the request; otherwise it connects to one of the addresses it checked.

**The proxy blocks addresses, not devices.** Something on your network with a public address isn't covered, such as a port forwarded from your router. The agent can reach it like anyone on the internet can.

### Open egress and `allowHosts`

**Public egress is open by default.** An agent can connect to any public host and send anything it can read there, including its credentials.

**Any port is allowed.** A `CONNECT` tunnel isn't limited to HTTPS, so an agent can also reach services such as SSH on public hosts. `allowHosts` doesn't limit ports either.

**`allowHosts` is not a hard boundary.** The proxy identifies an agent by the username in its proxy URL, which code in the microVM can change or omit. Without a username it knows, the proxy allows every public host. Private addresses are blocked either way. Use [`allowHosts`]({{< relref "/guides/configure-agents/limit-network-access" >}}) to keep a well-behaved agent on track, not to contain a hostile one.

**An allowed host can still receive your data.** An agent that can reach `github.com` can send what it reads to any repository its credentials can write to.

**microVMs aren't isolated from each other's network.** All of a fleet's microVMs join the same internal network, and hl-agents doesn't block connections between them. A service that one agent starts can be reachable from another.

## GitHub tokens

**The SPIRE socket stays on the host.** Only `hl-agentd` uses it. The microVM receives only the resulting GitHub token, not the identity it was minted with.

**The trust policy sets the token's access, not the run.** `hl-agentd` asks [octo-sts](https://github.com/octo-sts/app) for a token scoped to the repository's owner, so each token covers every repository in the policy, not only the one the run works on. The agent's `repos` don't limit it.

**Always list `repositories`.** Without it, the token covers every repository of that owner that the octo-sts app can access.

**By default, all agents on a host share one identity.** A policy can't tell them apart unless the fleet sets [`agentIdentities`]({{< relref "/reference/fleet#agent-identities" >}}). Without it, use a separate policy and [`stsIdentity`]({{< relref "/guides/configure-agents/let-an-agent-push" >}}) for each set of permissions, but don't rely on the policy to check which agent is asking.

**The token isn't renewed.** GitHub makes these tokens expire after one hour. If an agent works longer than that, it can't push any more, whatever its `ttl`.

**The token isn't revoked when the run ends.** `hl-agentd` leaves it to expire.

## Event socket

This applies to a fleet with [`events`]({{< relref "/reference/fleet#events" >}}).

**Whoever reaches the event socket can send any event.** `hl-agentd` can't see who sent it. An event can't start a run directly: `hl-agentd` looks on GitHub at what it names, and the agents' [limits]({{< relref "/learn/what-limits-a-run" >}}) still apply. The worst case is wasted lookups, and work that starts sooner than a poll would find it.

**With SELinux, every container on the host may connect to programs of regular users.** The policy that `hl` installs allows `container_t` to connect to Unix sockets of `unconfined_t`, not only to the event socket. Mounts and file permissions still decide which sockets a container can reach.

## Files, runs and host

**Read only doesn't mean secret.** An agent can't change the file you mount with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}), but it can read it and send it somewhere.

**The `claude` usage folder is shared.** With [`usageLimit`]({{< relref "/reference/agent#usagelimit" >}}) on the `claude` plan, the usage folder is mounted read and write for every agent on that plan, so one agent can change the report that decides whether the others may run.

**Transcripts keep what the agent saw.** A run's transcript can hold private code and any secret the agent printed, for as long as [`transcriptRetentionDays`]({{< relref "/guides/fix-problems/read-a-past-run#how-long-transcripts-are-kept" >}}) says, or while an interactive session can be resumed. The conversations folder of an interactive `agy` session holds the same, until [the session is deleted]({{< relref "/reference/http-api#post-interactive" >}}). Only the fleet user can read them.

**Questions, findings and reviews are published.** With [`questionIdentity`]({{< relref "/reconcilers/questions-and-answers" >}}), an agent's question is posted on its issue, which anyone can read on a public repository. With [`issuesIdentity`]({{< relref "/reconcilers/repository-paths#after-the-run" >}}), an audit agent's findings are filed as GitHub issues. With [`checksIdentity`]({{< relref "/reference/reconcilers#githubreviewsreconciler" >}}), a review's summary and findings are shown in a check on the commit. `hl-agentd` neutralizes mentions and HTML comments and refuses a question, findings or a review that contains the run's GitHub token, but it doesn't look for other secrets and can't tell whether the text holds private details.

**The fleet user holds everything.** Anyone who can act as `agents` (the fleet user) on the host can start runs, read the mounted credentials, read the GitHub tokens of active runs and use the host's SPIRE identity for the fleet. With [`agentIdentities`]({{< relref "/reference/fleet#agent-identities" >}}), they can also get the SPIFFE identity of every agent on the host, and use whatever trusts it. For [agents applied on their own]({{< relref "/reference/agent#deploy-an-agent-on-its-own" >}}), that's true even with the option off. The identities of the host's other services stay out of reach. Code that escapes a microVM would have that user's access.

**Issues and repositories can carry instructions.** An agent acts on what it reads. With a [`reconciler`]({{< relref "/reconcilers/github-issues" >}}), an issue's author can edit its title and body after you label it. Files in the repository and web pages can steer an agent too, and isolation doesn't prevent that.

**The image is trusted.** It's pulled again at each run if there's a newer one, so whoever can publish it decides what runs with the agent's credentials.
