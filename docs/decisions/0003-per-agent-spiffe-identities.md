# ADR-003: Give Each Agent Its Own SPIFFE ID, through SPIRE's DelegatedIdentity API

## Status

Proposed. Nothing is built, and [`hl`](https://github.com/pdeslaur/hl) has to change first: see [What `hl` Has to Change First](#what-hl-has-to-change-first). What this record says about SPIRE comes from its documentation and source, and wasn't tried on a host: see [What to Check on a Host](#what-to-check-on-a-host).

## Date

2026-12-25

## Context

With `spiffe: true` on the fleet, SPIRE knows one workload: the fleet's user, as `spiffe://<trust domain>/host/<host>/agents`. `hl-agentd` trades that identity for GitHub tokens at octo-sts.

1. **Trust policies can't tell agents apart.** Every policy trusts the same subject. Only the policy's name says which agent it's for, and `hl-agentd` picks that name. SPIRE and octo-sts can't check it, and their logs show one subject for all agents.
2. **A microVM has no identity.** It can't prove to an internal service, or to an STS, which agent it runs.
3. **SPIRE can't attest a microVM itself.** Its agent identifies the process at the other end of a Unix socket, and the guest's processes aren't processes of the host. On the host, everything of the fleet's user is in `user@<uid>.service`, the only unit that SPIRE's `systemd` attestor sees for it.

## Decision

Each configured agent gets the SPIFFE ID `spiffe://<trust domain>/agent/<name>`, from a static entry in the SPIRE server. `hl-agentd` gets the agents' SVIDs from the host's SPIRE agent, through the [DelegatedIdentity API](https://github.com/spiffe/spire/blob/main/doc/spire_agent.md#delegated-identity-api). The fleet turns this on with an option that's off by default.

```mermaid
flowchart LR
    S[SPIRE server] -->|one static entry per agent| A[SPIRE agent on the host]
    A -->|"admin socket: SVID of agent claude"| D[hl-agentd]
    A -->|"Workload API: hl-agentd's own SVID"| D
    D -->|JWT-SVID of agent claude| O1["octo-sts: policy for stsIdentity"]
    D -->|hl-agentd's own JWT-SVID| O2["octo-sts: policies for host-only identities"]
    D -.->|"later: X.509-SVID of agent claude only"| V[microVM of agent claude]
```

### 1. Registration

`hl` renders the entries from the lab's config, as it does for services:

| Field | Value for the agent `claude` on `srv01` |
|---|---|
| SPIFFE ID | `spiffe://<trust domain>/agent/claude` |
| Parent | The SPIRE agent of `srv01`. Only that host can get the SVID. |
| Selector | `hl-agents:agent:claude`, and no other |
| Admin, downstream | Not set. The API doesn't return the SVIDs of such entries. |

- **Entries follow the config, not runs.** A run adds nothing to the SPIRE server, so a microVM that disappears leaves nothing behind.
- **The selector's type, `hl-agents`, belongs to no SPIRE attestor.** No process can therefore get an agent's SVID from the public Workload API socket. With a selector such as `unix:uid:3000`, every process of that user could.
- **`hl-agentd` sends that one selector.** SPIRE returns the SVID of every entry whose selectors are all in the request, so extra selectors could match other entries.
- **The name must be valid in a SPIFFE ID:** letters, digits, `.`, `_` and `-`, and not `.` or `..`. `#Agent` names have no such rule today, so `hl check` has to refuse others when the option is on.
- **Agents applied on their own need an entry too.** `hl agent apply` doesn't apply the SPIRE server. The entry has to be there before the agent's first run.

**Agents of the same name on two hosts share an ID.** There's one entry per host, both with the same SPIFFE ID, so an agent can move or run on both without a change to its policies. The cost is that either host can act as that agent. Give agents different names when a policy must tell them apart. We don't put the host in the ID, because a policy is about what the agent may do, not where it runs.

### 2. The DelegatedIdentity API

- **Who may call:** The SPIRE agent's `authorized_delegates` lists `hl-agentd`'s own ID, `spiffe://<trust domain>/host/<host>/agents`. SPIRE attests the caller, as on the Workload API.
- **`FetchJWTSVIDs`** gets a JWT-SVID for the agent's selector and one audience, for each token that has to be minted.
- **`SubscribeToX509SVIDs`** streams the X.509-SVID and its rotations. It's only needed once an agent uses X.509, such as in its microVM. The trust bundle comes from `SubscribeToX509Bundles`.
- **`hl-agentd` checks what it gets.** It expects exactly one SVID, with the SPIFFE ID of the agent it asked for. Anything else is an error, and it uses none of the SVIDs.
- **SPIRE 1.15.2 or later.** Older releases also give a delegate the JWT-SVIDs of admin and downstream entries.
- **It sends selectors, not a PID.** With a PID, SPIRE would attest a process of the fleet's user, and find the same unit for every agent.

### 3. The Admin Socket

The API is on the SPIRE agent's admin socket, which is off by default. SPIRE refuses to put it in the folder of the Workload API socket, or below it. It sets the socket's mode to `0770`, so only the owner and group can connect. The SPIRE agent runs as `spire-agent`, and `hl-agentd` as `agents`:

| Path | Owner | Mode | Created by |
|---|---|---|---|
| `/run/spire/admin/` | User `spire-agent`, group of the fleet's user | `2750` | `systemd-tmpfiles`, at each boot |
| `/run/spire/admin/api.sock` | The same, because of the folder's setgid bit | `0770` | The SPIRE agent, at each start |

- **The setgid bit gives the socket its group.** `agents` then doesn't have to join the group `spire-agent`, which would also open whatever else that group gets.
- **The folder isn't a `RuntimeDirectory`,** because systemd would give it the group and mode of the public folder. The SPIRE agent's unit has `ProtectSystem=strict`, so it needs the folder in `ReadWritePaths`.
- **No container mounts it.** Services mount `/run/spire/agent/public`, which doesn't contain it.
- **The socket has more on it.** A caller that can connect can also read debug information and change the SPIRE agent's log level. SPIRE only checks `authorized_delegates` for the DelegatedIdentity API.

**SELinux doesn't add a barrier here.** On a host that enforces it, `hl` already lets `container_t` write to sockets in `/run` and connect to `unconfined_service_t`, so that containers reach the Workload API. The same rules would allow the admin socket. What keeps containers out is that it isn't mounted, and its folder's mode. `hl-agentd` itself isn't in a container, so we expect it to need no rule.

### 4. Delivery on the Host

`hl-agentd` uses the agent's identity only for the token that the agent gets. Everything it does in its own name keeps its own identity:

| octo-sts identity | Subject that its policy trusts |
|---|---|
| `stsIdentity` | `spiffe://<trust domain>/agent/<name>` |
| `observerIdentity`, `questionIdentity`, `issuesIdentity`, `checksIdentity` | `spiffe://<trust domain>/host/<host>/agents`, as today |

- **Why the split:** The microVM may one day hold something that proves the agent's ID. If a host-only policy trusted that ID, the guest could get the token that we keep from it. This holds for every host-only identity, also one that's added later.
- **The caller has to say whose token it wants.** `Minter.Token(ctx, repo, identity)` doesn't know the agent. It needs the subject as well, and so does the key of `CachedMinter`, which reuses tokens by owner and identity. Without it, two agents with the same `stsIdentity` would share a token, and the second one's subject would never be checked.
- **One policy per agent.** Agents that share an `stsIdentity` today need a policy each, or one with a `subject_pattern` that names them all.

**`hl-agentd` never falls back.** If the admin socket is down, the entry is missing or the SVID is for another ID, minting fails, and the run doesn't start. Falling back to the host's identity would hide the error, and only work if the policy still trusted every agent. `FetchJWTSVIDs` answers `PermissionDenied` both when no entry matches and when the caller isn't an authorized delegate, so the error message has to name both causes.

### 5. Delivery to the MicroVM

This part is optional, and **we leave it for later**: a guest can't reach an internal service today, so it couldn't use an SVID. The two ways to do it:

| | Files in a folder of the run | A Workload API proxy per microVM |
|---|---|---|
| How | `hl-agentd` writes the certificate, key and bundle to a folder that's mounted read-only | `hl-agentd` serves the Workload API with that one SVID |
| Scope | The mount belongs to one container | A Unix socket doesn't cross into the guest. Over TCP on the shared network, the proxy can't tell which microVM calls, so each run needs a network or a secret of its own. |
| Rotation | The program in the guest has to read the files again | Built into SPIFFE libraries |
| Works with | Anything that reads PEM files | Programs that use the Workload API |
| New attack surface | None that listens | A server on the host that untrusted code talks to |

**When it's built, use files.** They need no listener and no way to tell guests apart. The rules for them:

- **Only that agent's X.509-SVID, never a JWT-SVID.** octo-sts takes a JWT, so a guest with a JWT-SVID for its audience could use every policy that trusts the agent, without `hl-agentd` and its limits. An X.509-SVID can't be traded there.
- **The folder is on a tmpfs**, such as `/run/user/<uid>`, with mode `0700`. The key never reaches a disk, and the folder is deleted with the run.
- **Mount the folder, not the files.** `hl-agentd` replaces files by renaming, and a mounted file would stay the old one. The certificate and its key have to change together, so they go in one file, or in a subfolder behind a symlink that's switched.
- **The guest has to poll.** We don't expect a change on the host to cause a file event in the guest.
- **A short lifetime.** `hl`'s SPIRE server issues X.509-SVIDs for 36 hours, which would outlive the run by far. The entries of agents need a lifetime of their own, such as one hour.
- **Rotation stops while `hl-agentd` is down,** although runs go on. After a restart, it has to subscribe again for the runs that it picks up.

**What egress needs before mTLS works.** The microVMs' network is internal, and `hl-agents-proxy` refuses private and Tailscale addresses, whatever `allowHosts` says. Its `CONNECT` tunnels do pass mTLS through unchanged. Two things are missing:

1. An allowlist of internal hosts and ports per agent, as an exception to the blocked addresses, and a route from the proxy to them.
2. A way to know which agent calls. The proxy takes the agent's name from the proxy URL and checks no password, so a guest can use another agent's name. Until that changes, the internal service's own check of the SPIFFE ID is the only boundary.

## Security Boundaries

| If this is compromised | The attacker can | The attacker can't |
|---|---|---|
| A microVM | Use the GitHub token of its run. With delivery to the microVM, also act as its own agent's SPIFFE ID until the SVID expires. | Reach either SPIRE socket, get the SVID of `hl-agentd` or another agent, or use a host-only policy |
| `hl-agentd`, or any process of the fleet's user | Act as **every workload registered on the host**, except admin and downstream ones | Act as workloads that are only registered on other hosts |
| The SPIRE agent, or root on the host | The same, as today | The same |

**This makes `hl-agentd` a more valuable target.** SPIRE trusts the selectors that a delegate sends. `authorized_delegates` limits who may call, not which identities they get. Today, a compromised `hl-agentd` can only act as `agents`. As a delegate, it could also act as each `hl` service on the host, as `spiffe://<trust domain>/svc/<service>`, and as the host's `hlet`, if it has one. That includes what those IDs unlock: other services over mTLS, and the secrets that `hl`'s key broker derives for each service.

**It isn't only `hl-agentd`.** The delegate's own entry selects `user@<uid>.service`, so SPIRE can't tell `hl-agentd` from Rex, or from the process on the host that runs a microVM. Code that escapes a microVM would be a delegate as well.

**What the per-agent ID does and doesn't add.** It limits what a policy grants to a compromised microVM, and shows the agent in logs. It doesn't isolate agents from each other on the host: `hl-agentd` can still act as all of them.

What reduces the risk:

- **Turn it on only on a host without sensitive services.** On a host that only runs agents, the delegate gains little: the other agents, which it controls anyway. Never use it on the host of the SPIRE server or of a service whose secrets matter more than the agents.
- **Off by default.** A fleet that doesn't need separate subjects keeps today's boundary.
- **Keep the way in narrow:** no mount of the admin folder, and no other member of the fleet user's group.
- **Later, a small delegate of its own:** see [the alternative](#a-separate-process-as-the-delegate). It wouldn't change any SPIFFE ID or policy.

**Why we accept it:** The option is for hosts dedicated to agents, where the added identities are few. The [alternative without a delegate](#a-uid-or-system-unit-per-agent) keeps the boundary tighter, but needs a user or unit for each agent.

## Moving an Existing Fleet

The subject in the policy of each `stsIdentity` changes. For each agent:

1. Apply the entries and the SPIRE agent's new config.
2. Let the policy trust both subjects:

   ```yaml
   subject_pattern: spiffe://lab\.example\.com/(host/srv01/agents|agent/claude)
   ```

3. Turn the option on, and check that a run gets its token.
4. Change the policy to `subject: spiffe://lab.example.com/agent/claude`. Until then, it still trusts every agent of the host.

The policies of host-only identities don't change. octo-sts caches policies for some minutes, so wait between the steps. To go back, repeat step 2 and turn the option off.

## What `hl` Has to Change First

In the version that `go.mod` pins, `hl` has none of this:

- **The SPIRE agent's config:** `admin_socket_path` and `authorized_delegates`, only on hosts whose fleet asks for it, and a way for a host module to ask.
- **SPIRE's version:** the lab chooses it, so `hl check` has to refuse one before 1.15.2 when a fleet uses a delegate.
- **The admin folder:** the `tmpfiles.d` entry, with the group by number, and `ReadWritePaths` in the SPIRE agent's unit.
- **Entries for agents:** `#Entries` knows services, their units and host units. It needs the path `/agent/<name>`, a selector that isn't `systemd:id`, and agents from both the fleet and the lab's `workloads`. Before delivery to a microVM, it also needs a lifetime per entry.
- **The reconciler that applies the entries,** `spire-entries`, has to accept the new selector type. It lives outside this repository, and we didn't check it.

## What to Check on a Host

- That `hl-agentd` can connect to the admin socket, also after a reboot and a restart of the SPIRE agent, and another user can't
- That the socket gets the fleet user's group from its folder
- That SPIRE accepts an entry with the selector `hl-agents:agent:<name>`, and `FetchJWTSVIDs` returns exactly that SVID
- That a process of the fleet's user doesn't get an agent's SVID from the Workload API
- On a host that enforces SELinux: the domain of `hl-agentd` (`ps -eZ`), and that it needs no rule
- Before delivery to the microVM: that a `krun` guest sees renamed files in a mounted folder, and which SELinux label files get that are written after Podman relabeled the folder

## Alternatives Considered

### One identity for all agents, as today
- **Pros:** Nothing to build. A compromised `hl-agentd` can only act as `agents`.
- **Cons:** Trust policies and logs can't tell agents apart, and a microVM can't have an identity.
- **Kept as the default:** It's the right choice for a host that also runs sensitive services.

### A UID or system unit per agent
SPIRE attests a process per agent itself, such as a small helper in `hl-agent-identity@claude.service`, which hands `hl-agentd` that agent's SVIDs. A systemd *user* unit isn't enough, because SPIRE only sees `user@<uid>.service`.
- **Pros:** No delegate and no admin socket. A compromised `hl-agentd` could act as its agents, but not as other services.
- **Cons:** A user or system unit, a socket and its permissions for each agent. `hl agent apply` would have to create them as root, and today it doesn't apply the host. Running each agent's Podman and Rex under its own user would isolate more, but multiplies the images, networks, proxies and sign-ins.
- **Rejected:** Too many parts per agent for hosts that only run agents. It's the better choice if agents must share a host with sensitive services and still need IDs of their own.

### A separate process as the delegate
A small service with its own user and unit is the authorized delegate, and only gives `hl-agentd` the SVIDs of configured agents.
- **Pros:** The same IDs and entries, but a compromised `hl-agentd`, or an escaped microVM, could only act as the agents.
- **Cons:** One more privileged program, with a socket and an API of its own.
- **Deferred:** It only changes where `hl-agentd` gets its SVIDs, so it can be added later. Do it before anyone needs the option on a host with other services.

### Mounting the Workload API socket in the microVM
This would bind-mount `/run/spire/agent/public/api.sock` into each `krun` guest.
- **Pros:** The standard way for a container to get an SVID.
- **Cons:** A Unix socket and the caller's credentials (`SO_PEERCRED`) don't cross the VM boundary. A bridge on the host would make each guest look like the bridge's own process, so SPIRE couldn't tell microVMs apart. If it did work, SPIRE would see the fleet's user and give the guest `hl-agentd`'s own SVID.
- **Rejected:** It can't work without a bridge, and isn't safe with one.

### A SPIRE agent in each microVM
Each guest would join with a one-time join token.
- **Pros:** The guest gets a full Workload API, and no delegate is needed.
- **Cons:** Each run starts more slowly. `hl-agentd` needs access to the SPIRE server's API to create tokens and entries, which is more power than a delegate has. Each run leaves a node to clean up, and the guest has to reach the SPIRE server.
- **Rejected:** It moves the trust from one host to the whole trust domain.

### SPIFFE's Broker API
The SPIRE agent also has the newer [SPIFFE Broker API](https://github.com/spiffe/spire/blob/main/doc/spire_agent.md#spiffe-broker-api), where its own attestors, not the caller, find the selectors.
- **Pros:** The caller can't make up selectors.
- **Cons:** It's experimental. It takes a PID or a Kubernetes object, and the PID of any process of the fleet's user gives the same unit.
- **Rejected:** It can't tell our agents apart.

## Consequences

### Positive
- **A policy can trust one agent,** and logs of SPIRE and octo-sts show which one asked.
- **No state per run in SPIRE:** entries change only with the config.
- **Ready for microVMs:** the same ID works for mTLS once egress allows it.

### Negative / Trade-offs
- **A compromised `hl-agentd` gains every identity on its host.** Hosts that use the option should only run agents.
- **More policies to maintain:** at least one subject per agent, and a careful move for existing fleets.
- **One more way for a run to fail:** a missing entry or a closed admin socket stops the agents with an `stsIdentity`.
- **`hl` has to change first,** and both repositories have to agree on the ID and the selector.
- **Two hosts with an agent of the same name share its identity.**
