---
title: Network Access
weight: 2
---

A microVM reaches the internet through `hl-agents-proxy`, which blocks your private network. Read this when an agent can't connect to something, or when you want to limit where it can go.

## How egress works

1. A program in the microVM sends its request to the proxy. Each run gets the proxy's address in the `HTTP_PROXY` and `HTTPS_PROXY` variables.
2. The proxy checks the host against the agent's `allowHosts`, if it has any.
3. The proxy looks up the host's addresses. If any of them is blocked, it refuses the request.
4. The proxy connects to one of the addresses it checked, and passes the traffic along.

**Programs must use the proxy.** The microVM's network has no gateway, so a program that ignores the proxy variables can't connect. The proxy handles HTTP requests and `CONNECT` tunnels. It doesn't carry UDP.

**Cloning doesn't use the proxy.** `hl-agentd` clones the repository and mints the GitHub token on the host, before the microVM starts. Pushing happens in the microVM, so it does use the proxy.

## What's blocked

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

**A public name doesn't get around this.** The proxy checks the addresses that a name points to, so a public DNS name for a private address is refused too.

**The proxy blocks addresses, not devices.** Something in your home with a public address isn't covered, such as a port you forward from your router. The agent can reach it like anyone on the internet can.

## What's open

**Public egress is open by default.** An agent can connect to any public host, and can send anything it can read there, including its credentials.

**Any port is allowed.** A `CONNECT` tunnel isn't limited to HTTPS, so an agent can also reach services such as SSH on public hosts. `allowHosts` doesn't limit ports either.

## Limit an agent to some hosts

Set `allowHosts` to list the hosts an agent should use:

```cue
agents: "claude": {
	image:   "ghcr.io/example/agent-claude:latest"
	command: ["claude"]
	repos:   ["example/app"]
	allowHosts: [
		"api.anthropic.com",
		"github.com",
		"api.github.com",
		"*.githubusercontent.com",
	]
}
```

An entry is an exact name or `*.` and a suffix. `*.example.com` matches `api.example.com` and `a.b.example.com`, but not `example.com`, so add that separately. Uppercase and lowercase are the same. An empty list allows every public host.

Include everything the agent needs, such as its model's API, its sign-in pages and your package registries. The proxy answers other requests with `403 Forbidden`. It sends the same status when it can't look up or connect to a host, so read the message or the log for the reason.

**`allowHosts` is not a hard boundary.** The proxy identifies an agent by the username in its proxy URL, which code in the microVM can change or omit. Without a username it knows, the proxy allows every public host. Use `allowHosts` to keep a well-behaved agent on track, not to contain a hostile one. Private addresses are blocked either way.

**An allowed host can still receive your data.** An agent that can reach `github.com` can send what it reads to any repository its credentials can write to.

**Restart the proxy after you change `allowHosts`.** It reads the list only when it starts, and `hl host apply` doesn't restart it for this change. This interrupts the connections of running agents. On the host:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  systemctl --user restart hl-agents-proxy.service
```

**`allowHosts` only works for agents in the fleet module.** Agents that you deploy on their own with `hl agent apply`, which is newer than v0.2.0, the latest release, are in files that the proxy doesn't read. Their `allowHosts` has no effect, so they can reach every public host.

## See what agents connect to

The proxy logs the host of each connection it allows or refuses. `CONNECT` entries include the port. The log doesn't say which agent made the connection:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  podman logs hl-agents-proxy
```
