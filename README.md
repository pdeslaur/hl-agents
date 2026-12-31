<p align="center">
  <img src="docs/static/icon.png" width="128" height="128" alt="hl-agents icon">
</p>

<h1 align="center">hl-agents</h1>

<p align="center">
  <strong>Declarative agentic microVM fleets for <a href="https://github.com/pdeslaur/hl"><code>hl</code></a>.</strong><br>
  Describe coding agents in CUE and run each task in its own ephemeral KVM microVM, on hardware you own.
</p>

<p align="center">
  <a href="https://github.com/pdeslaur/hl-agents/actions/workflows/build.yaml"><img src="https://github.com/pdeslaur/hl-agents/actions/workflows/build.yaml/badge.svg?branch=main" alt="Build status"></a>
  <a href="https://github.com/pdeslaur/hl-agents/releases/latest"><img src="https://img.shields.io/github/v/release/pdeslaur/hl-agents" alt="Latest release"></a>
  <a href="https://pkg.go.dev/github.com/pdeslaur/hl-agents"><img src="https://pkg.go.dev/badge/github.com/pdeslaur/hl-agents.svg" alt="Go reference"></a>
</p>

<p align="center">
  <a href="https://pdeslaur.github.io/hl-agents/">Docs</a> &middot;
  <a href="#quick-start">Quick Start</a> &middot;
  <a href="#security-model">Security Model</a> &middot;
  <a href="#development">Development</a> &middot;
  <a href="#contributing">Contributing</a>
</p>

---

`hl-agents` is a third-party [`hl`](https://github.com/pdeslaur/hl) host module, `agents.fleet`. It turns a systemd host into a runner for AI coding agents: a small dispatcher (`hl-agentd`) clones a repository, boots a `libkrun` microVM with the clone at `/work`, and runs the agent inside a persistent [Rex](https://superlogical.com) terminal session that can be reached over Tailscale.

```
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
│                               │ internal network              │
│                               ▼                               │
│                        hl-agents-proxy ───────────────────────┼──▶ internet
└───────────────────────────────────────────────────────────────┘    (no LAN, no tailnet)
```

## Highlights

- **One microVM per run**: agents run in rootless Podman with the `crun-krun` runtime, so each has its own kernel. The VM is removed when the agent exits.
- **No route to your LAN**: microVMs sit on an internal network whose way out is a proxy that refuses private, loopback, link-local, multicast and Tailscale addresses.
- **Fresh clone every time**: each run gets a self-contained clone on its own `agent/<label>` branch.
- **Short-lived GitHub tokens**: optionally exchange a SPIRE identity, the host's or the agent's own, at [octo-sts](https://github.com/octo-sts/app) for a token per run, with no personal access token to store.
- **Quotas and schedules**: cap each agent's runs per hour, day or any other period, and run agents at an interval without overlapping themselves.
- **Sessions you can watch**: runs live in named Rex sessions, one per repository for the work that agents find, with a tab per run, and can stay open after the agent exits.

## Quick Start

You need an amd64 systemd host with KVM, managed by `hl`, and a container image with your agent and its tools. See [Install hl-agents](https://pdeslaur.github.io/hl-agents/guides/set-up/install-hl-agents/) for the full requirements.

`hl` modules are compiled in, so build an `hl` binary that includes `hl-agents`:

```bash
git clone https://github.com/pdeslaur/hl-agents.git
cd hl-agents
go generate ./cmd/hl     # cross-compile the on-host binaries it embeds
go build -o hl ./cmd/hl  # then put it on your PATH
```

Add a fleet to a host in your spec:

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

Apply it with `hl host apply srv01`, then start a run on the host:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude -async
```

[Run your first agent](https://pdeslaur.github.io/hl-agents/quick-start/run-your-first-agent/) walks through a complete spec, and [Start a run by hand](https://pdeslaur.github.io/hl-agents/guides/give-agents-work/start-a-run-by-hand/) gives an agent one task. For every option and command, see [Fleet](https://pdeslaur.github.io/hl-agents/reference/fleet/), [Agent](https://pdeslaur.github.io/hl-agents/reference/agent/), [Reconcilers](https://pdeslaur.github.io/hl-agents/reference/reconcilers/) and the [`hl-agentctl` reference](https://pdeslaur.github.io/hl-agents/reference/hl-agentctl/).

## Security Model

The microVM and the egress proxy are the isolation boundary. Know their limits before giving an agent credentials:

- **Public egress is open by default**, so an agent can send anything it can read to the internet.
- **`allowHosts` is not a hard boundary**: code in the microVM can bypass it. Private addresses are blocked either way.

[What an agent can reach](https://pdeslaur.github.io/hl-agents/learn/what-an-agent-can-reach/) explains what an agent can reach and why.

## Development

[`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) follows a run through the code, lists the packages and defines the words we use. [`AGENTS.md`](AGENTS.md) has the checks to run and the rules for code, comments, tests and docs.

| Path | Contents |
|---|---|
| [`modules/fleet`](modules/fleet) | The `agents.fleet` host module: CUE schema, Go renderer and unit templates |
| [`cmd/hl`](cmd/hl) | `hl` with the standard modules plus `hl-agents` |
| [`cmd/hl-agentd`](cmd/hl-agentd) | Dispatcher daemon |
| [`cmd/hl-agentctl`](cmd/hl-agentctl) | Dispatcher CLI |
| [`cmd/hl-agents-proxy`](cmd/hl-agents-proxy) | Egress proxy, published as a signed container image |
| [`cmd/github-events`](cmd/github-events) | Receiver for GitHub's webhooks, published as a signed container image |
| [`internal`](internal) | Dispatching, quotas, clones, token minting, the proxy and the Rex runner |
| [`example`](example) | A complete lab spec, checked in CI |

## Contributing

Issues and pull requests are welcome. Please follow [`AGENTS.md`](AGENTS.md), and run its checks first.

## License

Licensed under the [Apache License 2.0](LICENSE).
