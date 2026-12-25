# ADR-002: Receive Events as CloudEvents, with One Receiver per Source

## Status

Accepted. Only the `github-events` receiver, and the event listener on `hl-agentd` for issues, pull requests and reviews, are built ([#292](https://github.com/pdeslaur/hl-agents/issues/292)). The socket and its SELinux rules haven't been tried on a host: see [What to check on a host](#what-to-check-on-a-host).

## Date

2026-12-25

## Context

[ADR-001](0001-workqueue-and-shared-discovery.md) put a queue between finding work and doing it, so that events could feed the same pipeline as the poller. It left open how events reach `hl-agentd`:

1. **`hl-agentd` has no safe place to receive them.** It only listens on its control socket, `hl-agentd.sock`. The handler behind that socket also starts runs (`POST /runs`, `POST /interactive`), so it can't sit behind an internet ingress.
2. **The host is private.** GitHub can't reach it without a tunnel or a relay. Building one into `hl-agentd` would tie every fleet to that choice.
3. **GitHub is only the first source.** Each vendor signs its webhooks in its own way. `hl-agentd` would collect a secret and a check for each.
4. **`hl-agentd` holds what an attacker wants.** It mints GitHub tokens, builds prompts, and controls Podman and Rex.

## Decision

Each external source gets a small receiver, which checks its webhooks and passes them on as [CloudEvents](https://cloudevents.io). `hl-agentd` accepts only CloudEvents, on a Unix socket that does nothing else. A relay in front of that socket accepts mTLS:

```mermaid
flowchart TD
    G[GitHub] -->|webhook, through Cloudflare Tunnel| RG["github-events: checks the signature (hl service, DMZ)"]
    O[Future source] -->|webhook| RO["source-events (hl service)"]
    I[Internal source] -->|CloudEvent over mTLS| L
    RG -->|"CloudEvent over mTLS, later through a broker"| L["Relay (hl service)"]
    RO -->|CloudEvent over mTLS| L
    L -->|Unix socket for events only| D[hl-agentd]
    D --> R[Router, by event type] --> Q[(Queue)] --> W[Look the item up, then run]
    C[hl-agentctl] -->|control socket, never mounted in the relay| D
```

### 1. The `github-events` Receiver

A stateless program that ships as a binary and an image of its own in this repository, like `hl-agents-proxy`. For each delivery, it:

1. Reads the body, up to the 25 MB that GitHub sends at most, with a limit on how many deliveries it reads at once.
2. Checks `X-Hub-Signature-256` against its webhook secret, in constant time. Without a valid signature, it answers `401` and emits nothing.
3. Drops repositories outside its allowlist of organizations and repositories, if it has one, and event types that no agent can use.
4. Answers `202 Accepted`, without waiting for the next step. GitHub gives up after 10 seconds.
5. Sends one CloudEvent to the URL in its settings. It may try again for a few seconds, but it stores nothing.

It's deployed with the standard parts of `hl`:

| Setting | Value |
|---|---|
| User | An `hl` `service` with its own UID |
| Container | `caps: drop: ["ALL"]`, the default, and `quadlet: Container: ReadOnly: "true"`, because `hl` has no option for it |
| Way in | `edge: cloudflared`, which needs no open port. Another ingress works too, because the receiver only sees HTTP. |
| Way out | `mtls: ghostunnel`, with the relay in `calls` |
| Secrets | Its webhook secret. The `cloudflared` sidecar has its own credentials. |

It never gets a GitHub token or an identity that can mint one (`observerIdentity`, `questionIdentity`, `issuesIdentity`, `stsIdentity`), OAuth credentials, or access to `podman` or `rex`.

A future source gets a receiver of its own, with the same shape and its own secret.

### 2. The Event Format

Receivers send CloudEvents 1.0 over HTTP in [binary mode](https://github.com/cloudevents/spec/blob/main/cloudevents/bindings/http-protocol-binding.md): `POST /events`, with the attributes in headers and `data` in the body.

| Attribute | For GitHub | Example |
|---|---|---|
| `ce-specversion` | Always `1.0` | `1.0` |
| `ce-type` | `github.` and the value of `X-GitHub-Event`. Decides which router gets the event. | `github.issues` |
| `ce-source` | The GitHub server that sent the delivery | `https://github.com` |
| `ce-subject` | The repository | `example/app` |
| `ce-id` | The value of `X-GitHub-Delivery`. A redelivery keeps it. | A GUID |

**`ce-subject` doesn't name the item, so `data` does.** `data` is a small JSON object that the receiver makes from the payload:

| `ce-type` | Fields in `data` |
|---|---|
| `github.issues` | `action`, `number` |
| `github.issue_comment` | `action`, `number` |
| `github.pull_request`, `github.pull_request_review` | `action`, `number` |
| `github.check_run`, `github.check_suite` | `action`, `sha`, and `numbers`: the pull requests that GitHub names. It names none for a fork, so the commit is what counts. |
| `github.push` | `ref`, `sha` |

The receiver doesn't pass on the payload itself. `hl-agentd` wouldn't trust it, and brokers only have to forward events of up to 64 KiB. Titles, comments and code therefore stop at the receiver.

The CloudEvents project has [its own names for GitHub's events](https://github.com/cloudevents/spec/blob/main/cloudevents/adapters/github.md), such as `com.github.issues.opened`. Ours leave out the action, so that a router or a subscription matches one type instead of one per action.

### 3. The Event Listener on `hl-agentd`

A second HTTP server in `hl-agentd`, on a Unix socket of its own. Its only route is `POST /events`, and it shares no handler with the control socket.

- **Limits:** It accepts bodies up to 64 KiB and has a read timeout.
- **Answers:** `202` for an event that it accepts, and also for a type it doesn't know, so that a broker doesn't send that one again. `400` for a malformed event, `413` for one that's too large, and `503` when it can't take the event now. It answers before it calls GitHub.
- **Routing:** `ce-type` selects the router of the source, which queues a `WorkKey{Agent, Source, Key}` for each agent that wants the item.
- **An event is a hint.** The router takes only the repository and the number or commit from it, and reads the rest from GitHub with the `observerIdentity`. `Resolver.Resolve(key)` checks the item again before a microVM starts.
- **An event gets around no limit.** `rateLimits`, `dailyAttempts`, `usageLimit` and `pause` apply as they do to polled work.

`hl-agentd` never faces the internet. It doesn't check vendors' signatures, keep their webhook secrets, or contain a tunnel.

### 4. The Relay

An `hl` service that accepts mTLS on the internal network and forwards to the event socket. Its pod has two containers:

- **The `ghostunnel` sidecar** that `mtls` adds. It only accepts the services in `mtls.callers`, by SPIFFE ID. It can forward to `127.0.0.1` in the pod, or to a socket in a named volume of the service, but not to a socket in a folder of the host.
- **A forwarder**, which bridges that gap. It listens on `127.0.0.1` in the pod and copies each connection to the event socket. It has no secrets and makes no decisions, so an existing tool such as `socat` is enough.

`mtls` needs a macvlan network, so the relay does too. The forwarder mounts the event socket's folder and nothing else of the host. The control socket is never mounted.

### 5. The Socket's Permissions

The relay runs as another user than `hl-agentd`, whose home has mode `0700`. The socket therefore gets a folder outside that home:

| Path | Owner | Mode | Created by |
|---|---|---|---|
| `/var/lib/hl-agents-events/` | User `agents`, group of the relay | `0750` | `hl`, from the `agents.fleet` module |
| `/var/lib/hl-agents-events/events.sock` | `agents:agents` | `0666` | `hl-agentd`, at each start |

- **The folder is the lock.** Only root, `agents` and the relay's group can enter it. The socket itself can then be open to all, which spares `agents` from joining the relay's group.
- **The module needs the relay's GID**, which is the `uid` of its service. The module should set the folder's owner by number: `hl` may create the relay's user after the folder.
- **`/var/lib`, not `/run`:** `hl` creates folders when it applies a config, and `/run` is empty after a reboot.
- **The forwarder runs as user and group `0` in its container.** In rootless Podman, that's the relay's own unprivileged user on the host. The default of `hl`, `10001`, is a subordinate UID on the host, which isn't in the relay's group. The forwarder still drops all capabilities.
- **The relay mounts the folder, not the socket.** `hl-agentd` removes and recreates its socket at each start, and a container that mounted the file would keep the old one.
- **The mount is read-only.** Connecting to a socket doesn't need a writable mount.

### 6. SELinux

This applies to hosts that enforce SELinux, such as those with `schema.#MicroOS`. Containers run as `container_t`, which needs three things:

1. **A label on the folder.** A policy module labels `/var/lib/hl-agents-events` and what's in it as `container_file_t`, without categories, and `restorecon` applies it. The socket takes the label of its folder. `container_t` may write to a socket with this label, so no rule is needed for the file.
2. **No relabeling by Podman.** The forwarder sets `relabel: false`. By default, `hl` adds `:z` to each volume. The relay's user doesn't own the folder, so we expect relabeling to fail.
3. **A rule to connect to `hl-agentd`.** SELinux also checks the domain of the process that listens. `hl` already lets `container_t` connect to `unconfined_service_t`, for the SPIRE agent. `hl-agentd` is a systemd *user* service, so it may run in `unconfined_t` instead. It then needs a rule of its own:

```lisp
(allow container_t unconfined_t (unix_stream_socket (connectto)))
```

That rule covers every container on the host and every process in `unconfined_t`. Mounts and file permissions still decide which sockets a container can reach. The `agents.fleet` module installs the policy, as the modules of `hl` install theirs.

### 7. Without a Broker Now, With One Later

- **Now:** `github-events` sends each event to the relay over mTLS. If the relay or `hl-agentd` is down, the event is lost after GitHub got its `202`, and the next poll finds the work.
- **Later:** `github-events` sends to a broker instead, which keeps events and delivers those with a matching `ce-type` to the same listener. The broker replaces `github-events` in the relay's `mtls.callers`. This changes the config, not the code of `hl-agentd` or `github-events`.
- **What the broker must do:** accept CloudEvents over HTTP and deliver them over HTTP in binary mode. One that doesn't, such as plain NATS, needs a bridge beside it.
- **Internal sources** send CloudEvents to the relay or the broker over internal mTLS, and never touch the DMZ. A source that can't send CloudEvents needs a small adapter. `vmalert` is one: it only sends its alerts to the API of Alertmanager (`/api/v2/alerts`).

### 8. What Changes in the Queue

Events break some assumptions that hold for the poller. [#292](https://github.com/pdeslaur/hl-agents/issues/292) has to build these changes:

| Today | With events |
|---|---|
| `Router.Route` uses `Queue.Add`, which ignores a key that's being processed. An event during a run on its item would be lost until a later poll. | Events use `Queue.Enqueue`, which gives the key another turn. It also ends the key's delay, which is harmless: `cantStart` checks the pause and the limits again before any call to GitHub. |
| Routine work on an item is looked up at most once per `pollInterval`. With a slow poll, that would hold back an event for an item that was just looked up. | Events don't wait for `pollInterval`. A short minimum time between lookups of one item still applies, so that a burst or a hostile caller can't cause endless lookups. #292 chooses it. |
| `urgent` is the only priority above routine work. | Answers still go first. Events get a priority below them. |
| `pollInterval` also sets how often `followUpAll` reads answers and publishes reviews. | Follow-ups get an interval of their own, so that a slower poll doesn't slow them. |
| `githubIssues` doesn't match an issue that waits for an answer. | `github.issue_comment` starts a follow-up, which reads the answer from GitHub and checks who wrote it. |

The poller stays as the safety net. It also finds what no event names, such as an issue whose blocker just closed.

## Security Boundaries

| If this is compromised | The attacker can | The attacker can't |
|---|---|---|
| The tunnel or its provider | Read webhook payloads, and drop or replay deliveries | Forge a delivery, without the webhook secret |
| `github-events` | Read payloads, and send any event to the relay | Get a GitHub token, start a run directly, or reach Podman or Rex |
| The relay | Send any event to `hl-agentd`, and drop events | Reach the control socket |
| A broker | Send any event of any source that it carries, and drop events | Reach the control socket |

- **The relay's list of callers is the boundary.** `hl-agentd` can't see who the mTLS caller was. A caller can therefore claim another source's `ce-type` or `ce-source`, and `hl-agentd` must not decide on trust by them. Only list services that may send events of every source.
- **A forged event only causes a lookup.** GitHub must still show that the item needs work, and the limits still apply. The worst case is wasted lookups, and work that starts sooner than a poll would find it.
- **A replayed delivery does the same.** GitHub's signature has no expiry, so neither the receiver nor `hl-agentd` rejects old deliveries.

## What to Check on a Host

None of this was tested. #292 checks it on a host that enforces SELinux, before it relies on it:

- The domain of `hl-agentd` (`ps -eZ`), and so which rule it needs
- That the forwarder, as user `0` with `relabel: false` and a read-only mount, can connect to the socket
- That it still can after `hl-agentd` restarts, and after a reboot
- That another user on the host can't connect
- That a new socket gets the label `container_file_t`

## Alternatives Considered

### All of `hl-agentd` in Podman, or as an `hl` service
- **Pros:** One deployment model. `hl` could put mTLS in front of `hl-agentd` without a relay.
- **Cons:** `hl-agentd` controls the host's `rex-server` and `podman.sock`, so its container would need both, across UIDs and SELinux domains. If it were compromised, the attacker would control every agent, and be closer to the internet.
- **Rejected:** It has more of the friction that the event socket has, and protects less.

### The dispatcher as an internet-facing `hl` service, with a runner on the host
- **Pros:** The runner on the host would be small, and wouldn't know about sources.
- **Cons:** `observerIdentity`, `questionIdentity`, `issuesIdentity` and the code that builds prompts would sit in the tier that faces the internet. Moving them back to the runner gives us `hl-agentd` again.
- **Rejected:** The receiver is the part that has to face the internet, and it needs none of these.

### Signature checks, Tailscale Funnel or Cloudflare Tunnel in `hl-agentd`
- **Pros:** No extra services. An event passes through fewer parts.
- **Cons:** `hl-agentd` would face the internet, hold a secret per vendor, and need a release for each new source. Every fleet would get the same tunnel.
- **Rejected:** It puts the least trusted input in the most privileged process.

### A loopback TCP port instead of a Unix socket
- **Pros:** No shared folder, and no SELinux rule for a socket.
- **Cons:** Any process on the host could connect. `mtls: ghostunnel` runs in a network namespace of its own, so it can't reach the host's `127.0.0.1`.
- **Rejected:** It would need an ingress in the host's network, or a change to `hl`.

### A broker, such as NATS, from the start
- **Pros:** Events survive a restart of `hl-agentd`, and one event can go to several consumers.
- **Cons:** Every fleet would have to run and secure one more service. The poller already recovers lost events, and there's only one consumer.
- **Deferred:** The event format is the contract, so a broker can be added without changing code.

## Consequences

### Positive
- **Small target:** The part that faces the internet holds one webhook secret, and no way to start a run.
- **New sources don't touch `hl-agentd`'s security:** Each needs a receiver, and a router for its types.
- **Free choice of ingress and broker:** Neither is known to `hl-agentd`.
- **Optional:** A fleet without events keeps polling, and doesn't need the relay or the receiver.

### Negative / Trade-offs
- **Two more services** to deploy, `github-events` and the relay, each with its own user and SPIFFE ID.
- **Events can be lost.** Work from one that's lost waits for the next poll, and GitHub shows the delivery as successful.
- **More to configure on SELinux hosts:** a label, and probably a rule that covers more than this one socket.
- **The fleet has to know the relay's GID**, although they're separate modules.
- **The tunnel's provider sees payloads.** Cloudflare ends the public TLS connection, so it can read what GitHub sends about private repositories.
