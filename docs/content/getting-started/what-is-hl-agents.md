---
title: What's hl-agents
weight: 1
---

hl-agents runs AI coding agents on your own hardware, each task in its own short-lived microVM. Use it when you want agents to work on your repositories unattended, without giving them a shell on your host or a route to your network.

It's a host module for [`hl`](https://github.com/pdeslaur/hl), called `agents.fleet`. You describe your agents in CUE, and `hl` installs and starts everything on a systemd host that has KVM.

## What hl-agents does

**Each run gets its own microVM.** A run is one execution of an agent. It starts from the agent's container image in rootless Podman, with the `crun-krun` runtime, so it has its own kernel. The microVM is removed when the agent exits.

**Each run on a repository gets a fresh clone.** The clone is mounted at `/work`, on a new branch named `agent/<label>`. It's deleted when the run ends or reaches its `ttl`, 30 minutes by default, so your agent has to push its work before then.

**Agents can't reach your LAN.** A microVM's only way out is a proxy that refuses private, loopback, link-local, multicast and Tailscale addresses. The public internet is open by default, so an agent can send anything it can read there, including its credentials.

**GitHub tokens can be minted for each run.** By default, a run gets no GitHub token. When you set `stsIdentity` on an agent and `spiffe` on the fleet, the host exchanges its SPIRE identity for a short-lived token at [octo-sts](https://github.com/octo-sts/app). You don't store a personal access token.

**Runs are capped.** Each agent can start 10 runs per UTC day unless you change its `dailyCap`.

**Runs start when you ask, or on a schedule.** An agent with a `schedule` runs at that interval, and skips a turn if it's still running. Add a `trigger` and it only runs when there's a GitHub issue with the label you chose and no open pull request for it yet.

## The parts

Everything runs on the host as one dedicated user, `agents` by default.

| Part | What it does |
|---|---|
| `hl-agentd` | The dispatcher. It checks quotas, clones repositories, mints GitHub tokens, starts runs and records how they ended. |
| `hl-agentctl` | The command line for `hl-agentd`. It lists agents and runs, and starts runs, over a Unix socket. |
| `hl-agents-proxy` | The egress proxy. It carries all traffic between the microVMs and the internet. |
| Rex server | The [Rex](https://www.superlogical.com/rex/docs/what-is-rex) terminal server. It holds one session per run, so you can watch an agent work, over Tailscale by default. |

```text
 host (rootless "agents" user)
┌───────────────────────────────────────────────────────────────┐
│ hl-agentctl ──unix socket──▶ hl-agentd                        │
│                               │ quota, git clone, GitHub token│
│                               ▼                               │
│                    Rex session (one per run)                  │
│                    ┌─────────────────────┐                    │
│                    │ krun microVM        │                    │
│                    │ agent image + /work │                    │
│                    └──────────┬──────────┘                    │
│                               │ internal network, no gateway  │
│                               ▼                               │
│                        hl-agents-proxy ───────────────────────┼──▶ internet
└───────────────────────────────────────────────────────────────┘    (no LAN, no tailnet)
```

## What happens during a run

Start a run from the host, as the fleet user:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude -repo example/app
```

1. `hl-agentctl` sends the request to `hl-agentd` over the Unix socket.
2. `hl-agentd` checks that the agent may work on `example/app`, then counts the run against its daily cap. It refuses the run if the cap is reached.
3. If the agent has an `stsIdentity`, `hl-agentd` mints a GitHub token for the repository.
4. `hl-agentd` clones the repository and checks out `agent/<label>`. The label is the agent's name and a timestamp, unless you pass `-label`.
5. `hl-agentd` opens a Rex session named after the label. The session starts the microVM with the clone at `/work`, the proxy settings and the GitHub token, if there is one.
6. The agent works and pushes its branch. `hl-agentd` waits for it to exit, up to the agent's `ttl`.
7. `hl-agentd` records the run as succeeded or failed and deletes the clone. The Rex session stays open so you can read the output, unless you set `keepOpen: false`.

**Reaching the `ttl` doesn't stop the microVM.** `hl-agentd` stops waiting and deletes the clone, but an agent that hangs keeps running until you end it.
