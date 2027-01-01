---
title: Fleet
weight: 1
---

A fleet is the part of a host that runs agents. You add it to the host's modules in your `hl` spec, as `fleet.#Fleet`. Look up here the settings that all agents on the host share, and in [Agent]({{< relref "/reference/agent" >}}) those of each one.

This host keeps transcripts for 30 days and has one agent:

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
		tailscaleHostname:       "srv01-rex"
		transcriptRetentionDays: 30
		agents: "readme-check": {
			clis: [{
				image:   "ghcr.io/example/agent-claude:latest"
				command: ["claude", "-p"]
				oauth: {
					hostPath:  "/var/lib/hl-agents/oauth/claude.json"
					guestPath: "/root/.claude/.credentials.json"
				}
			}]
			repos:  ["example/app"]
			prompt: "Compare the README with the code. Print what is out of date."
		}
	}
}
```

Run `hl check` to validate a spec. It rejects fields that don't exist and values of the wrong type.

## `#Fleet`

The settings for a host. All of them are optional, except that `sources` is required when an agent has a [`reconciler`]({{< relref "/reference/reconcilers#reconciler" >}}).

| Field | Type | Default | Description |
|---|---|---|---|
| `agents` | Map of name to [`#Agent`]({{< relref "/reference/agent#agent" >}}) | `{}` | The agents on this host |
| `user` | string | `"agents"` | The dedicated user that runs everything, with lingering enabled. `hl` creates it. |
| `uid` | int, 1000 or more | `3000` | The user ID and group ID of `user` |
| `home` | string, an absolute path | `"/var/lib/hl-agents"` | The home of `user`. It holds the binaries, configuration, state, clones and the `hl-agentd.sock` socket. |
| `network` | string | `"hl-agents"` | The name of the Podman network that the microVMs are on. Its subnet is `10.87.89.0/24`. The proxy's way out is a second network, `<network>-egress`. |
| `proxyPort` | int, 1024 to 65535 | `3128` | The port that the egress proxy listens on, inside `network` |
| `proxyImage` | [image](#images) | `"ghcr.io/pdeslaur/hl-agents/proxy:latest"` | The egress proxy's container image |
| `tailscale` | bool | `true` | Serve Rex on your tailnet |
| `tailscaleHostname` | string | `"<host>-agents"` | The name of the Rex server's device on your tailnet. It has no effect when `tailscale` is `false`. |
| `spiffe` | bool | `false` | Register `user` as a SPIRE workload, and let `hl-agentd` use the host's SPIRE agent. [`stsIdentity`]({{< relref "/reference/agent#agent" >}}) needs it. |
| `agentIdentities` | bool | `false` | Mint each agent's `stsIdentity` token with [the agent's own SPIFFE identity](#agent-identities). Any process of `user` can then get the identity of every agent on the host. |
| `rex` | [artifact](#artifacts) | A pinned amd64 release | The Rex release to install as `/usr/local/bin/rex` |
| `sources` | [`#Sources`](#sources) | None | The settings of each source of work, shared by all agents. An agent with a `reconciler` needs [`github.observerIdentity`](#githubsource). |
| `events` | [`#Events`](#events) | None | Accept [events]({{< relref "/reference/http-api#post-events" >}}) from a relay. Off when it's not set. |
| `transcriptRetentionDays` | int, 1 or more | `90` | How many days to keep each run's [transcripts]({{< relref "/guides/fix-problems/read-a-past-run" >}}), counted from when the run started. |

`#Fleet` also sets `module` to `"agents.fleet"`, which tells `hl` which module to use. You can't change it.

**`hl-agentd` and `hl-agentctl` come from your `hl` binary.** If it doesn't include them, `hl check` succeeds but `hl` doesn't install them. See [Install hl-agents]({{< relref "/guides/set-up/install-hl-agents" >}}).

**Some commands depend on `user`, `uid` and `home`.** The examples in these docs use the defaults. If you change `home`, also [tell `hl-agentctl` where the socket is]({{< relref "/reference/hl-agentctl#global-option" >}}).

### Agent identities

With `agentIdentities: true`, each agent on the host gets the SPIFFE ID `spiffe://<trust domain>/agent/<name>`, and `hl-agentd` uses it to mint the agent's [`stsIdentity`]({{< relref "/reference/agent#agent" >}}) token. A trust policy can then trust one agent. Without the option, every policy has to trust the fleet's `user`. To turn it on for a running fleet, see [Give each agent its own identity]({{< relref "/guides/configure-agents/give-each-agent-its-own-identity" >}}).

**Any process of `user` can get the identity of every agent on the host.** That includes a compromised `hl-agentd` and code that escapes a microVM. They can't get the identities of the host's other services. See [Security limits]({{< relref "/reference/security-limits#files-runs-and-host" >}}).

**It turns on `spiffe`.** `hl check` fails if you also set `spiffe: false`.

**Agents need a name that's valid in a SPIFFE ID.** `hl check` refuses [other names]({{< relref "/reference/agent#names-in-spiffe-ids" >}}).

**`hl-agentd` never falls back to the host's identity.** If it can't get the agent's, [minting fails]({{< relref "/guides/configure-agents/let-an-agent-push#if-minting-fails" >}}). Apply the SPIRE server's service, which registers the identities, before an agent's first run with the option on.

**Other identities don't change.** `hl-agentd` still uses the identity of `user` for `observerIdentity`, `questionIdentity`, `issuesIdentity` and `checksIdentity`.

**Agents of the same name on two hosts share an identity.** Give them different names if a policy must tell them apart.

### Images

An image is a container image reference that includes its registry, such as `ghcr.io/example/agent-claude:latest`. `hl check` rejects short names such as `agent-claude:latest`.

### Artifacts

`rex` is a file that `hl` downloads and checks:

| Field | Type | Default | Description |
|---|---|---|---|
| `url` | string | *required* | Where to download the file |
| `sha256` | string, 64 lowercase hex digits | *required* | The checksum of the download |
| `extract` | string | None | The path of the file to install, inside a `.tar.gz` |

The default `rex` is:

```cue
rex: {
	url:     "https://blob.superlogical.com/download/rex/stable/fd6318a2a8b1aeb29f554dc25d55aaaa8febbdb0/rex-linux-amd64.tar.gz"
	sha256:  "5edbd023e837b88cc376b547ac0c8408091930ba61cb941e5b429da1e22a19ac"
	extract: "rex"
}
```

## `#Sources`

The settings of the places that agents' work comes from, grouped by source.

| Field | Type | Default | Description |
|---|---|---|---|
| `github` | [`#GitHubSource`](#githubsource) | None | The settings for GitHub |

## `#GitHubSource`

The settings to poll GitHub once for all agents, with an identity that can only read:

```cue
sources: github: {
	observerIdentity: "hl-agents-reader"
	pollInterval:     "2m"
}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `observerIdentity` | string, not the same as any agent's `stsIdentity` | None. *Required* when an agent has a `reconciler`. | The name of the octo-sts [trust policy]({{< relref "/guides/configure-agents/let-an-agent-push#add-a-read-only-identity-for-triggers" >}}) to poll with. The policy needs `issues: read`, `pull_requests: read` and `contents: read`. The identity and its token stay on the host. |
| `pollInterval` | string, a Go duration above zero | `"2m"` | The time between polls. A value under 2 minutes also shortens the time between checks for [answers]({{< relref "/reconcilers/questions-and-answers#answer-a-question" >}}), and between lookups of a pull request that isn't ready. A value under 30 seconds also shortens the time between other lookups of one item. |

**Agents that watch the same repository share one poll.** `hl-agentd` polls the repositories of every agent with a [`reconciler`]({{< relref "/reference/reconcilers" >}}), and queues what each reconciler matches. Each agent [works on its queue]({{< relref "/reconcilers/how-reconcilers-work#how-the-loop-runs" >}}) as soon as it's free and its limits allow.

**`hl check` and `hl apply` refuse a fleet that has an agent with a `reconciler` and no `observerIdentity`.** `hl agent apply` can't check this for an agent that's [deployed on its own]({{< relref "/reference/agent#deploy-an-agent-on-its-own" >}}), so set `observerIdentity` on its host's fleet yourself. Without it, `hl-agentd` logs an error that names the agent and doesn't look for its work.

**`hl check` can't compare the identities of an agent that's deployed on its own.** `hl-agentd` refuses to start its runs when its `stsIdentity` is the fleet's `observerIdentity`. When one agent's `stsIdentity` is another agent's `questionIdentity`, `issuesIdentity` or `checksIdentity`, it refuses to start runs of both.

## `#Events`

The settings to accept events on a socket of its own, `/var/lib/hl-agents-events/events.sock`:

```cue
events: {
	relayHost: "srv01"
	relayGID:  2012
}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `relayHost` | string | *required* | The host that the relay runs on, which must be the fleet's own. For an `hl` service, it's the service's `host`. |
| `relayGID` | int, 1000 to 9999, not the same as `uid` | *required* | The group ID of the relay that may send events. For an `hl` service, it's the service's `uid`. |

**The relay must run on the fleet's host.** It mounts the socket's folder, which other hosts can't reach. `hl check` and `hl apply` refuse a fleet whose `relayHost` is another host. Take both fields from the relay's service, as in the [guide's example]({{< relref "/guides/set-up/start-work-from-github-events#complete-example" >}}), so that moving the relay fails the check.

**The folder is the lock.** `hl` creates `/var/lib/hl-agents-events` with mode `0750`, so only the relay's group, the fleet's `user` and root can reach the socket. On a host with SELinux, `hl` also installs a [policy]({{< relref "/reference/security-limits#event-socket" >}}) that lets containers connect to it.

[Start work from GitHub events]({{< relref "/guides/set-up/start-work-from-github-events" >}}) sets up the relay and the rest.
