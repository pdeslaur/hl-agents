---
title: Start work from GitHub events
weight: 4
---

Queue work seconds after something changes on GitHub, instead of at the next poll. You deploy two small services and point a GitHub webhook at them.

Each event passes through three programs:

1. `github-events` gets the webhook through a Cloudflare Tunnel. It checks the signature and passes on only what changed.
2. `events-relay` accepts that over mTLS, and forwards it to a socket that can't start runs. It must run on the fleet's host, because it mounts the socket's folder.
3. `hl-agentd` reads what changed from GitHub and queues the work. It never faces the internet.

## Before you start

- **A fleet with a [`reconciler`]({{< relref "/reconcilers/how-reconcilers-work" >}}) that finds work**, and so with an `observerIdentity`.
- **SPIRE in your lab**, which [`observerIdentity` needs]({{< relref "/guides/configure-agents/let-an-agent-push#before-you-start" >}}) too. The two services prove who they are with it.
- **Two macvlan networks.** The one of `github-events` must reach the internet, and port 8443 of `events-relay` on the other.
- **A DNS name for the relay.** `events-relay.<domain>` must resolve to the address that it gets by DHCP, where `<domain>` is your lab's `identity.domain`.
- **A domain on Cloudflare**, and admin access to the GitHub repository or organization.

## Steps

1. **Create a tunnel.** In Cloudflare, create a tunnel that you manage from the dashboard, and copy its token. Give it a public hostname, such as `events.example.com`, that points to `http://localhost:8080`.

2. **Store two secrets.** Save the tunnel's token and a random webhook secret where `hl` can read them. The example uses 1Password. Create the webhook secret with:

   ```bash
   openssl rand -hex 32
   ```

3. **Add the services to your spec.** Set `events` on the fleet, and add `events-relay` and `github-events` as in the [complete example](#complete-example). Then check it:

   ```bash
   hl check
   ```

4. **Apply the host, then the services.** The host comes first, because the relay mounts a folder that the fleet creates. `spire-server` gives the two services their identities:

   ```bash
   hl host apply srv01
   hl apply spire-server
   hl apply events-relay github-events
   ```

5. **Add the webhook.** In the settings of the repository or organization on GitHub, add a webhook:

   | Setting | Value |
   |---|---|
   | Payload URL | `https://events.example.com` |
   | Content type | `application/json` |
   | Secret | The webhook secret |
   | Events | Issues, Issue comments, Pull requests, Pull request reviews, Check runs, Check suites, Pushes |

6. **Check a delivery.** GitHub sends a `ping` right away. Under **Recent Deliveries**, its response must be `202`. A `401` means that the secrets differ.

7. **Queue some work.** Add the GitHub label `agent` to an issue, then look at what `github-events` sent:

   ```bash
   hl logs github-events
   ```

   `sent event` means that `hl-agentd` accepted it. The run shows up on the host once the agent is free and within its [limits]({{< relref "/learn/what-limits-a-run" >}}):

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl runs
   ```

**GitHub shows `202` even when an event is lost later.** `github-events` answers before it sends the event. If it logs `dropped an event that couldn't be sent`, read `hl logs events-relay` and check that `hl-agentd` is running. The next poll finds the work.

## Complete example

This lab has one host and an agent that works on issues labeled `agent`. You already have most of it: `events`, `pollInterval` and the last two services are what this guide adds. Keep your own `identity`, hosts and networks.

```cue
package lab

import (
	"github.com/pdeslaur/hl"
	"github.com/pdeslaur/hl/schema"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

hl.#Lab

networks: {
	identity: macvlan: vlan: 30
	internal: macvlan: vlan: 40
	dmz: macvlan: vlan: 50
}

identity: {
	trustDomain: "lab.example.com"
	domain:      "example.com"
	version:     "1.14.0"
	server: jwtIssuer: "https://spire.example.com"
	agent: {
		sha256: amd64: "1111111111111111111111111111111111111111111111111111111111111111"
		trustBundleURL: "https://bundle.example.com/bundle"
	}
}

hosts: srv01: {
	platform: schema.#MicroOS & {arch: "amd64"}
	link: "enp1s0"
	ssh: host: "srv01.example.com"
	identity: attest: "x509pop"
	modules: "fleet": fleet.#Fleet & {
		spiffe: true
		sources: github: {
			observerIdentity: "hl-agents-reader"
			pollInterval:     "15m"
		}
		events: {
			relayHost: services["events-relay"].host
			relayGID:  services["events-relay"].uid
		}
		agents: "issues": {
			clis: [{
				image:   "ghcr.io/example/agent-claude:latest"
				command: ["claude", "--dangerously-skip-permissions", "-p"]
				oauth: {
					hostPath:  "/var/lib/hl-agents/oauth/claude.json"
					guestPath: "/root/.claude/.credentials.json"
				}
			}]
			repos:       ["example/app"]
			stsIdentity: "agents"
			reconciler: githubIssues: label: "agent"
			prompt: "Fix issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}"
		}
	}
}

services: [string]: {
	workloadidentity?: spire: {}
	mtls?: ghostunnel: {}
}

services: "spire-server": {
	host:    "srv01"
	uid:     2010
	network: "identity"
}

services: "events-relay": {
	host:    "srv01"
	uid:     2012
	network: "internal"
	mtls: {
		port:   8443
		target: 8081
		callers: "github-events": {}
	}
	containers: forwarder: {
		image:      "docker.io/alpine/socat:latest"
		entrypoint: "socat"
		exec:       "TCP-LISTEN:8081,bind=127.0.0.1,fork,reuseaddr UNIX-CONNECT:/events/events.sock"
		user:       "0"
		group:      "0"
		relabel:    false
		volumes: "/events": "/var/lib/hl-agents-events:ro"
	}
}

services: "github-events": {
	host:    "srv01"
	uid:     2013
	network: "dmz"
	mtls: calls: "events-relay": {}
	edge: cloudflared: token: op: "op://Lab/github-events/tunnel-token"
	secrets: WEBHOOK_SECRET: op: "op://Lab/github-events/webhook-secret"
	containers: receiver: {
		image: "ghcr.io/pdeslaur/hl-agents/github-events:latest"
		env: {
			LISTEN_ADDR:   "127.0.0.1:8080"
			EVENTS_URL:    "http://events-relay:8081/events"
			ALLOWED_REPOS: "example/app"
		}
		secrets: ["WEBHOOK_SECRET,type=env"]
		quadlet: Container: ReadOnly: "true"
	}
}
```

- **`relayHost` must be the fleet's own host.** If you move `events-relay` to another one, `hl check` fails. `github-events` can run on any host.
- **`relayGID` is the relay's `uid`**, which is also its group ID. Only that group, the fleet's user and root can enter the socket's folder.
- **The forwarder runs as `0`, which isn't root on the host.** It's the relay's own unprivileged user there, the one that may enter the folder.
- **`relabel: false` is required.** The relay doesn't own the folder, so Podman can't relabel it.
- **Don't mount anything else in the relay**, and never `hl-agentd.sock`, which can start runs.
- **Only list `github-events` in `callers`.** Whoever can call the relay can send any event.

## How often to poll

**A slower [`pollInterval`]({{< relref "/reference/fleet#githubsource" >}}) saves calls to GitHub, but delays what no event reports.** For example, an issue whose blocker closed waits for the next poll, and so does the work of a lost event. Without events, keep the default.

See [`POST /events`]({{< relref "/reference/http-api#post-events" >}}) for what `hl-agentd` does with each event, and [Security limits]({{< relref "/reference/security-limits#event-socket" >}}) for what a caller of the socket can do.
