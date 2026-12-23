---
title: Limit network access
weight: 5
aliases:
  - /guides/limit-network-access/
  - /security/network-access/
---

Give an agent a list of hosts, so that it only uses those, and find the ones you forgot in the proxy's log. By default, an agent can connect to every public host.

> [!WARNING]
> The list isn't a security boundary. It keeps a well-behaved agent on track, but code in the microVM can get around it. See [why]({{< relref "/reference/security-limits#open-egress-and-allowhosts" >}}).

This guide assumes [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}).

## Before you start

- **A host with a fleet.** See [Run your first agent]({{< relref "/quick-start/run-your-first-agent" >}}).
- **`npm` in the agent's image.** The agent in this guide installs packages with it.
- **Model credentials on the host.** The agent works unattended, so it needs a file to mount with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}).

## Limit an agent to some hosts

1. In your spec, list the hosts in [`allowHosts`]({{< relref "/reference/agent#agent" >}}). Include everything the agent needs, such as its model's API, its sign-in pages and your package registries:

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
   		agents: "test-runner": {
   			clis: [{
   				cli:     "claude"
   				image:   "ghcr.io/example/agent-claude:latest"
   				command: ["claude", "--dangerously-skip-permissions", "-p"]
   				oauth: {
   					hostPath:  "/var/lib/hl-agents/oauth/claude.json"
   					guestPath: "/root/.claude/.credentials.json"
   				}
   			}]
   			prompt: "Run `npm ci` and `npm test`. Print a summary of the failures."
   			repos:  ["example/app"]
   			allowHosts: [
   				"api.anthropic.com",
   				"registry.npmjs.org",
   			]
   		}
   	}
   }
   ```

2. Check the spec and apply the host:

   ```bash
   hl check
   hl host apply srv01
   ```

3. Start a run with the agent's `prompt`, on the host:

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile test-runner
   ```

4. When the command returns, look for refused hosts in the proxy's log (`3000` is the default [`uid`]({{< relref "/reference/fleet#fleet" >}})):

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     podman logs hl-agents-proxy 2>&1 | grep "not in allowlist"
   ```

   If you forgot `registry.npmjs.org`, it prints:

   ```text
   2030/01/15 09:30:00 WARN egress connect denied host=registry.npmjs.org port=443 err="host \"registry.npmjs.org\" not in allowlist"
   ```

   The log doesn't say which agent made the connection.

5. Add each host the agent needs to `allowHosts`, then repeat steps 2 to 4 until the log shows no other host you need.

## Match a host's subdomains

An entry is an exact name, or `*.` and a suffix. `*.example.com` matches `api.example.com` and `a.b.example.com`, but not `example.com`, so add that separately. Uppercase and lowercase are the same.

## If a listed host fails

The proxy answers `403 Forbidden` both when a host isn't listed and when it can't connect to one that is. To see the reason, search the log for `denied` instead of `not in allowlist`, and read `err`. Listing a private address [doesn't unblock it]({{< relref "/reference/security-limits#blocked-addresses" >}}).

**A change applies to new requests, without a restart.** The proxy checks for changes every 5 seconds. An open tunnel keeps working until it closes. If a changed file isn't valid JSON or its `allowHosts` has the wrong type, the proxy keeps the last lists that worked and logs `reload proxy policy failed`. If another setting has the wrong type, the proxy still applies the agent's `allowHosts`.
