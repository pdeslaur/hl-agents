---
title: Network Access
weight: 2
---

A microVM reaches the internet through `hl-agents-proxy`, which blocks your private network. See [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) for the overview and [Security limits]({{< relref "/reference/security-limits#network" >}}) for what's blocked, what's open and how the proxy routes traffic.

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

`allowHosts` is [not a hard boundary]({{< relref "/reference/security-limits#open-egress-and-allowhosts" >}}); use it to keep a well-behaved agent on track, not to contain a hostile one.

**Changes take effect without a restart.** The proxy reads `allowHosts` from `fleet.json` and from the files that `hl agent apply` writes, and checks them for changes every 5 seconds. A change applies to new connections. A tunnel that is already open stays open until it closes. If a changed file can't be read, the proxy keeps the last list that worked and logs the error.

## See what agents connect to

The proxy logs the host of each connection it allows or refuses. `CONNECT` entries include the port. The log doesn't say which agent made the connection:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  podman logs hl-agents-proxy
```
