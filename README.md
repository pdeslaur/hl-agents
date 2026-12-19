# hl-agents

Declarative agentic microVM fleets for [`hl`](https://github.com/pdeslaur/hl).

`hl-agents` is a third-party `hl` host module (`agents.fleet`) plus a lightweight Go dispatcher (`hl-agentd`) and containerized egress proxy (`hl-agents-proxy`) that run ephemeral `libkrun` (`crun-krun`) KVM microVMs inside a host-side [Rex](https://superlogical.com) Server over Tailscale.

## Packages

| Package | Kind | What it does |
|---|---|---|
| `modules/fleet` | `hl` host module (`agents.fleet`) | Installs `podman`, `crun-krun`, and `rex`, creates a lingering `agents` user, compiles CUE agent specs to `fleet.json`, renders the `--internal` Podman network and `hl-agents-proxy` Quadlets, and configures `rex-server.service` and `hl-agentd.service`. |
| `internal/proxy` | Go library | HTTP/CONNECT egress proxy with per-agent `allowHosts` support (via `Proxy-Authorization`) that allows public HTTP/HTTPS while blocking RFC1918, loopback, link-local, multicast, and Tailscale/CGNAT (`100.64.0.0/10`) destinations. |
| `internal/runner` | Go library | Spawns rootless `podman run --rm -it --runtime /usr/bin/krun` inside named Rex sessions (`rex new --shell=none --keep-open --json`) and waits for exit status (`rex wait --for <ttl>`). |
| `internal/quota` | Go library | Persistent UTC daily per-agent run counter (`quota.json`) enforcing `dailyCap`. |
| `internal/worktree` | Go library | Bare mirror clones and ephemeral per-run `agent/<label>` git worktrees. |
| `internal/dispatcher` | Go library | Coordinates run validation, quotas, worktrees, sync/async dispatch, run history, and non-overlapping interval schedules. |
| `cmd/hl-agentd` | Daemon | Loads `fleet.json`, runs the scheduler, and exposes the local Unix-socket API (`GET /healthz`, `GET /agents`, `GET /runs`, `POST /runs`). |
| `cmd/hl-agentctl` | CLI | Talks to `hl-agentd.sock` to list agents, inspect runs, and dispatch microVM tasks. |
| `cmd/hl-agents-proxy` | Container (`ko`) | Standalone egress proxy container bridging `hl-agents.network` (`Internal=true`) to public internet destinations. |
| `cmd/hl` | Custom CLI | `hl` binary with standard modules plus `hl-agents`. |

## Try it

```bash
go test -race ./...
cd example && HL_SPEC=. go run ../cmd/hl check
```
