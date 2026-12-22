---
title: Why hl-agents
weight: 1
aliases:
  - /getting-started/what-is-hl-agents/
---

Running AI coding agents directly on your workstation or a shared server gives them your shell, your credentials and your LAN. hl-agents runs each agent task in its own short-lived KVM microVM on hardware you own, so agents can work on your repositories unattended without reaching your host or local network.

It's a host module for [`hl`](https://github.com/pdeslaur/hl), called `agents.fleet`. You declare your agents in CUE, and `hl` installs and runs everything as one dedicated rootless user (`agents` by default) on a systemd host with KVM:

```cue
modules: "fleet": fleet.#Fleet & {
	agents: "claude": {
		clis: [{
			image:   "ghcr.io/example/agent-claude:latest"
			command: ["claude"]
		}]
		repos: ["example/app"]
	}
}
```

## What hl-agents does

**Each run gets its own microVM and clone.** A run is one execution of an agent in an ephemeral microVM with a fresh repository clone at `/work`. See [How a run works]({{< relref "/learn/how-a-run-works" >}}).

**Agents can't reach your LAN.** Every microVM routes traffic through a proxy that refuses private, loopback, link-local, multicast and Tailscale addresses. The public internet is open by default, so an agent can send anything it reads there, including its credentials. See [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}).

**GitHub tokens are minted per run.** By default, a run gets no GitHub token. With [`stsIdentity`]({{< relref "/reference/configuration#agent" >}}) on an agent and `spiffe: true` on the fleet, `hl-agentd` exchanges the host's SPIRE identity for a short-lived token at [octo-sts](https://github.com/octo-sts/app) instead of storing a personal access token. See [Let an agent push]({{< relref "/guides/let-an-agent-push" >}}).

**Runs are capped and scheduled.** Each agent can start 10 runs per UTC day by default ([`dailyCap`]({{< relref "/reference/configuration#agent" >}})). Start runs by hand, on a [`schedule`]({{< relref "/reference/configuration#agent" >}}), or with a **reconciler** — a loop selected by [`trigger`]({{< relref "/reference/configuration#agent" >}}) that finds work, checks limits, runs the agent and follows up. See [What starts a run]({{< relref "/learn/what-starts-a-run" >}}) and [What limits a run]({{< relref "/learn/what-limits-a-run" >}}).

## The parts

Everything runs on the host as one dedicated user, `agents` by default.

| Part | What it does |
|---|---|
| `hl-agentd` | The dispatcher. It checks quotas, clones repositories, mints GitHub tokens, starts runs and records how they ended. |
| `hl-agentctl` | The command line for `hl-agentd`. It lists agents and runs, and starts runs, over a Unix socket. |
| `hl-agents-proxy` | The egress proxy. It carries all traffic between the microVMs and the internet. |
| Rex server | The [Rex](https://www.superlogical.com/rex/docs/what-is-rex) terminal server. It holds one session per issue or pull request, with a tab per run, so you can watch an agent work, over Tailscale by default. |

```text
 host (rootless "agents" user)
┌───────────────────────────────────────────────────────────────┐
│ hl-agentctl ──unix socket──▶ hl-agentd                        │
│                               │ quota, git clone, GitHub token│
│                               ▼                               │
│                    Rex tab (one per run)                      │
│                    ┌─────────────────────┐                    │
│                    │ krun microVM        │                    │
│                    │ agent image + /work │                    │
│                    └──────────┬──────────┘                    │
│                               │ internal network, no gateway  │
│                               ▼                               │
│                        hl-agents-proxy ───────────────────────┼──▶ internet
└───────────────────────────────────────────────────────────────┘    (no LAN, no tailnet)
```

Next, read [How a run works]({{< relref "/learn/how-a-run-works" >}}) to follow one run from start to end, or follow [Run your first agent]({{< relref "/quick-start/run-your-first-agent" >}}) to try one on a host.
