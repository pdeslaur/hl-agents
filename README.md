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
  <a href="#quick-start">Quick Start</a> &middot;
  <a href="#configuration">Configuration</a> &middot;
  <a href="#dispatching-runs">Dispatching Runs</a> &middot;
  <a href="#security-model">Security Model</a> &middot;
  <a href="#development">Development</a>
</p>

---

`hl-agents` is a third-party [`hl`](https://github.com/pdeslaur/hl) host module, `agents.fleet`. It turns a systemd host into a runner for AI coding agents: a small dispatcher (`hl-agentd`) clones a repository, boots a `libkrun` microVM with the clone at `/work`, and runs the agent inside a persistent [Rex](https://superlogical.com) terminal session that can be reached over Tailscale.

```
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

## Highlights

- **One microVM per run**: agents run in rootless Podman with the `crun-krun` runtime, so each has its own kernel. The VM is removed when the agent exits.
- **No route to your LAN**: microVMs sit on an internal network whose way out is a proxy that refuses private, loopback, link-local, multicast and Tailscale addresses.
- **Fresh clone every time**: each run gets a self-contained clone on its own `agent/<label>` branch.
- **Short-lived GitHub tokens**: optionally exchange the host's SPIRE identity at [octo-sts](https://github.com/octo-sts/app) for a token per run, with no personal access token to store.
- **Quotas and schedules**: cap each agent's runs per day, and run agents at an interval without overlapping themselves.
- **Sessions you can watch**: runs live in named Rex sessions, which can stay open after the agent exits.

## Quick Start

### Requirements

- [Go](https://go.dev), at the version in [`go.mod`](go.mod), to build the `hl` binary.
- An amd64 systemd host with KVM, managed by `hl`, whose package manager provides `podman`, `crun-krun` and `git-core`. The [example](example/lab.cue) targets openSUSE MicroOS.
- A container image with your agent and its tools, such as `git` and `gh`.

### Build `hl` with the fleet module

`hl` modules are compiled in, so you need a custom `hl` binary. This repository includes one with every standard module plus `hl-agents`:

```bash
git clone https://github.com/pdeslaur/hl-agents.git
cd hl-agents
go generate ./cmd/hl     # cross-compile the on-host hl binaries it embeds
go build -o hl ./cmd/hl  # then put it on your PATH
```

If you already have a custom `hl` binary, import the module there instead:

```go
import _ "github.com/pdeslaur/hl-agents/standard"
```

### Write a spec

Create a `lab.cue` in an empty directory:

```cue
package lab

import (
	"github.com/pdeslaur/hl"
	"github.com/pdeslaur/hl/schema"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

hl.#Lab

hosts: srv01: {
	platform: schema.#MicroOS & {arch: "amd64"}
	ssh: host: "srv01.example.com"
	modules: "fleet": fleet.#Fleet & {
		// Installs hl-agentd and hl-agentctl.
		dispatcher: {
			url:     "https://github.com/pdeslaur/hl-agents/releases/download/v0.1.1/hl-agents-linux-amd64.tar.gz"
			sha256:  "9472925426bb2e2377f3ecebaa0158809bedafc6e1e0d6202c8b2836b06d733e"
			extract: "hl-agentd"
		}
		agents: "claude": {
			image:    "ghcr.io/example/agent-claude:latest"
			command:  ["claude"]
			repos:    ["example/app"]
			dailyCap: 5
		}
	}
}
```

Newer releases list their checksum in `checksums.txt`.

### Apply and run

```bash
hl check             # validate the spec and compile every bundle, offline
hl host plan srv01   # show what would change
hl host apply srv01  # install and start the fleet
```

Then, on the host:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude -async
```

## Configuration

[`modules/fleet/fleet.cue`](modules/fleet/fleet.cue) is the full schema. These are the main options.

### Agents

| Field | Default | Description |
|---|---|---|
| `image` | *required* | Fully qualified image reference, pulled again when a newer one exists |
| `command` | `[]` | Command to run, or the image's default when empty |
| `repos` | `[]` | GitHub repositories (`owner/name`) the agent may be dispatched on |
| `ttl` | `"30m"` | How long the dispatcher waits for a run to finish |
| `dailyCap` | `10` | Maximum runs per UTC day |
| `keepOpen` | `true` | Keep the Rex session open after the agent exits |
| `schedule` | | Interval between automatic runs, as a Go duration such as `"6h"` |
| `allowHosts` | | Hosts the agent should be limited to, exact or `*.suffix` ([limits](#security-model)) |
| `oauth` | | Credential file mounted read-only, from `hostPath` to `guestPath` |
| `stsIdentity` | | octo-sts identity used to mint a GitHub token for each run |

### Fleet

| Field | Default | Description |
|---|---|---|
| `dispatcher` | | Release archive that provides `hl-agentd` and `hl-agentctl` |
| `user`, `uid` | `"agents"`, `3000` | Dedicated user that runs everything, with lingering enabled |
| `home` | `"/var/lib/hl-agents"` | Binaries, configuration, state and clones |
| `tailscale` | `true` | Serve Rex on your tailnet |
| `tailscaleHostname` | `"<host>-agents"` | Device name on the tailnet |
| `proxyImage` | `ghcr.io/pdeslaur/hl-agents/proxy:latest` | Egress proxy image |
| `spiffe` | `false` | Register the user as a SPIRE workload; needed by `stsIdentity` |

### GitHub tokens

Set `spiffe: true` on the fleet and `stsIdentity` on an agent, then add a matching [octo-sts trust policy](https://github.com/octo-sts/app) to the owner's `.github` repository. For each run on a repository, `hl-agentd` exchanges a SPIRE JWT-SVID for a GitHub token and passes it to the microVM as `GH_TOKEN`. The trust policy decides which repositories and permissions the token covers.

This is newer than v0.1.1, so it needs an `hl-agentd` built from `main` until the next release.

## Dispatching Runs

`hl-agentctl` talks to `hl-agentd` over a Unix socket. Run it as the fleet user.

| Command | Description |
|---|---|
| `hl-agentctl agents` | List agents with their quota, schedule and repositories |
| `hl-agentctl runs` | List recent runs, newest first |
| `hl-agentctl run <agent>` | Run an agent and wait for it to finish |

`run` accepts these options:

| Option | Description |
|---|---|
| `-repo owner/name` | Repository to clone; optional if the agent has exactly one |
| `-label name` | Name for the session and branch |
| `-async` | Return immediately |
| `-- command...` | Replace the agent's command |

The same operations are available over HTTP on the socket: `GET /healthz`, `GET /agents`, `GET /runs` and `POST /runs`.

> [!IMPORTANT]
> The clone is deleted when a run ends or reaches its `ttl`. Have agents push their work before they exit.

## Security Model

The microVM and the egress proxy are the isolation boundary. Know their limits before giving an agent credentials:

- **`allowHosts` is not a hard boundary.** The proxy identifies an agent by the username in its proxy URL, which code in the microVM can change or omit. Private addresses are blocked either way.
- **Public egress is open by default.** An agent can send anything it can read to the internet, including its credentials.
- **`ttl` does not stop the microVM.** It limits how long the dispatcher waits, so an agent that hangs can outlive it.
- **The SPIRE socket stays on the host.** Only `hl-agentd` uses it; the microVM receives just the resulting GitHub token.

## Development

```bash
go vet ./...
go test -race ./...
cd example && HL_SPEC=. go run ../cmd/hl check
```

| Path | Contents |
|---|---|
| [`modules/fleet`](modules/fleet) | The `agents.fleet` host module: CUE schema, Go renderer and unit templates |
| [`cmd/hl`](cmd/hl) | `hl` with the standard modules plus `hl-agents` |
| [`cmd/hl-agentd`](cmd/hl-agentd) | Dispatcher daemon |
| [`cmd/hl-agentctl`](cmd/hl-agentctl) | Dispatcher CLI |
| [`cmd/hl-agents-proxy`](cmd/hl-agents-proxy) | Egress proxy, published as a signed container image |
| [`internal`](internal) | Dispatching, quotas, clones, token minting, the proxy and the Rex runner |
| [`example`](example) | A complete lab spec, checked in CI |

## Contributing

Issues and pull requests are welcome. Please run the checks above first, and use [Conventional Commits](https://www.conventionalcommits.org) for commit messages: [release-please](https://github.com/googleapis/release-please) builds the [changelog](CHANGELOG.md) and releases from them.

## License

Licensed under the [Apache License 2.0](LICENSE).
