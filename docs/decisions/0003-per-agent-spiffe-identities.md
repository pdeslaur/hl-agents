# ADR-003: Give Each Agent Its Own SPIFFE ID, through SPIRE's Workload API

## Status

Accepted

## Date

2026-12-25

## Context

With `spiffe: true` on the fleet, SPIRE knows one workload: the fleet's user, as `spiffe://<trust domain>/host/<host>/agents`. `hl-agentd` trades that identity for GitHub tokens at octo-sts.

1. **Trust policies can't tell agents apart.** Every policy trusts the same subject. Only the policy's name says which agent it's for, and `hl-agentd` picks that name. SPIRE and octo-sts can't check it, and their logs show one subject for all agents.
2. **A microVM has no identity.** It can't prove to an internal service, or to an STS, which agent it runs.
3. **SPIRE can't attest a microVM itself.** Its agent identifies the process at the other end of a Unix socket, and the guest's processes aren't processes of the host. On the host, everything of the fleet's user is in `user@<uid>.service`, the only unit that SPIRE's `systemd` attestor sees for it.

## Decision

Each configured agent gets the SPIFFE ID `spiffe://<trust domain>/agent/<name>`, from a static entry in the SPIRE server. Each entry selects the fleet user's systemd unit, as the fleet's own entry does. `hl-agentd` gets the agents' SVIDs from the host's SPIRE agent, through the same Workload API socket as its own, and asks for each one by its SPIFFE ID. The fleet turns this on with an option that's off by default.

```mermaid
flowchart LR
    S[SPIRE server] -->|one static entry per agent| A[SPIRE agent on the host]
    A -->|"Workload API: SVID of /agent/claude, by name"| D[hl-agentd]
    A -->|"Workload API: hl-agentd's own SVID, by name"| D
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
| Selector | `systemd:id:user@<uid>.service`, the unit of the fleet's user |
| Admin, downstream | Not set |

- **Entries follow the config, not runs.** A run adds nothing to the SPIRE server, so a microVM that disappears leaves nothing behind.
- **Every process of the fleet's user can get every agent's SVID.** SPIRE sees the same unit for all of them. [Security Boundaries](#security-boundaries) says why we accept that.
- **The name must be valid in a SPIFFE ID:** letters, digits, `.`, `_` and `-`, and not `.` or `..`. `hl check` refuses others when the option is on, and always for agents applied on their own.
- **Agents applied on their own need an entry too.** `hl agent apply` doesn't apply the SPIRE server. The entry has to be there before the agent's first run with the option on. Such an agent can't see the fleet's option, so it always gets an entry. It can't see the fleet's `uid` either, which the selector needs, so it has to be told.

**Agents of the same name on two hosts share an ID.** There's one entry per host, both with the same SPIFFE ID, so an agent can move or run on both without a change to its policies. The cost is that either host can act as that agent. Give agents different names when a policy must tell them apart. We don't put the host in the ID, because a policy is about what the agent may do, not where it runs.

### 2. The Workload API

SPIRE gives a process the SVIDs of every entry that matches it. The fleet user's unit matches its own entry and one for each agent on the host, so `hl-agentd` always chooses:

- **A JWT-SVID is requested by name.** `FetchJWTSVID` takes a `spiffe_id`, and then returns only the SVID of that ID. `hl-agentd` makes one request, with one audience, for each token that has to be minted.
- **`hl-agentd` chooses its own identity by name too.** Without a `spiffe_id`, SPIRE returns an SVID for every matching entry, and the first one can be an agent's.
- **It does so before any agent's entry selects its unit.** A host can get its new entries before its new `hl-agentd`, and one that takes the first SVID could then use the wrong identity. This also affects fleets with the option off, because of agents applied on their own.
- **`hl-agentd` checks what it gets.** It only uses an SVID with the SPIFFE ID that it asked for. Anything else is an error.
- **X.509-SVIDs can't be requested by name.** `FetchX509SVID` streams those of all matching entries, with their rotations and the trust bundle, and `hl-agentd` picks one by its SPIFFE ID. It's only needed once an agent uses X.509, such as in its microVM.

No container of the fleet mounts the socket, so a microVM can't ask for an SVID.

### 3. Delivery on the Host

`hl-agentd` uses the agent's identity only for the token that the agent gets. Everything it does in its own name keeps its own identity:

| octo-sts identity | Subject that its policy trusts |
|---|---|
| `stsIdentity` | `spiffe://<trust domain>/agent/<name>` |
| `observerIdentity`, `questionIdentity`, `issuesIdentity`, `checksIdentity` | `spiffe://<trust domain>/host/<host>/agents`, as today |

- **Why the split:** The microVM may one day hold something that proves the agent's ID. If a host-only policy trusted that ID, the guest could get the token that we keep from it. This holds for every host-only identity, also one that's added later.
- **The caller says whose token it wants.** Each request to `Minter` names the agent, or no agent for a host-only identity, and `CachedMinter` only reuses a token for the same agent. Without that, two agents with the same `stsIdentity` would share a token, and the second one's subject would never be checked.
- **One policy per agent.** Agents that share an `stsIdentity` today need a policy each, or one with a `subject_pattern` that names them all.

**`hl-agentd` never falls back.** If the SPIRE agent is down, the entry is missing or the SVID is for another ID, minting fails, and the run doesn't start. Falling back to the host's identity would hide the error, and only work if the policy still trusted every agent. `FetchJWTSVID` answers `PermissionDenied` when no entry has both the ID and the caller's unit, so the error message has to name the entry to check.

### 4. Delivery to the MicroVM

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
| A microVM | Use the GitHub token of its run. With delivery to the microVM, also act as its own agent's SPIFFE ID until the SVID expires. | Reach the SPIRE socket, get the SVID of `hl-agentd` or another agent, or use a host-only policy |
| `hl-agentd`, or any process of the fleet's user | Act as the fleet's user and as **every agent registered on the host**, and use the policies that trust them, host-only ones included | Act as another service on the host, or as an agent that's only registered on other hosts |
| The SPIRE agent, or root on the host | Act as every workload registered on the host, as without the option | Act as workloads that are only registered on other hosts |

**What this design gives up: any process of the fleet's user can get any agent's identity.** The entries select `user@<uid>.service`, so SPIRE can't tell `hl-agentd` from Rex, or from the process on the host that runs a microVM. Code that escapes a microVM can therefore act as every agent on the host, not only its own.

**Why we accept it:** It adds little. Without the option, the same processes can use the fleet's identity, which every agent's policy trusts, to get every agent's GitHub token. What's added is whatever else trusts an agent's ID, such as an internal service later. The identities of the host's other services stay out of reach, so the option doesn't need a host of its own.

**An agent applied on its own has an entry even with the option off.** Processes of the fleet's user can then get that agent's identity, although `hl-agentd` doesn't use it. A policy that trusts the agent's ID trusts them too.

**What the per-agent ID does and doesn't add.** It limits what a policy grants to a compromised microVM, and shows the agent in logs. It doesn't isolate agents from each other on the host: `hl-agentd` can still act as all of them. [A user per agent](#a-uid-or-system-unit-per-agent) would be tighter.

What keeps the risk small:

- **Off by default.** A fleet that doesn't need separate subjects uses one identity.
- **Keep the way in narrow:** no container of the fleet mounts the SPIRE socket.

## Moving an Existing Fleet

The subject in the policy of each `stsIdentity` changes. For each agent:

1. Apply the entries, once the host runs an `hl-agentd` that chooses its own identity by name.
2. Let the policy trust both subjects:

   ```yaml
   subject_pattern: spiffe://lab\.example\.com/(host/srv01/agents|agent/claude)
   ```

3. Turn the option on, and check that a run gets its token.
4. Change the policy to `subject: spiffe://lab.example.com/agent/claude`. Until then, it still trusts every agent of the host.

The policies of host-only identities don't change. octo-sts caches policies for some minutes, so wait between the steps. To go back, repeat step 2 and turn the option off.

A fleet that already gets its agents' identities through the admin socket keeps its policies, because the SPIFFE IDs are the same. Its entries and its `hl-agentd` have to change together: between the two applies, minting fails for its agents.

## What `hl` Provides

A module exports its agents' identities, each with the unit that may get it. `hl` renders an entry for each, from both the fleet and the lab's `workloads`. The SPIRE agent's config doesn't change.

**This isn't built yet.** `hl` and `hl-agentd` still use [the admin socket](#spires-admin-socket). [#534](https://github.com/pdeslaur/hl-agents/issues/534) lists the steps to replace it.

One thing is open: **a lifetime per entry,** which delivery to a microVM needs.

## What to Check on a Host

What this record says about SPIRE comes from its documentation and source, and wasn't tried on a host. Check:

- That SPIRE accepts several entries with the same unit as selector, and `FetchJWTSVID` with a `spiffe_id` returns exactly that SVID
- That `hl-agentd` uses its own identity for host-only policies while its unit also matches agents' entries
- That a process of another user doesn't get an agent's SVID
- That a policy that trusts only one agent's ID gives a token to that agent, and not to another one
- Before delivery to the microVM: that a `krun` guest sees renamed files in a mounted folder, and which SELinux label files get that are written after Podman relabeled the folder

## Alternatives Considered

### One identity for all agents, as today
- **Pros:** Nothing to build, and the fleet's user has only one identity to choose.
- **Cons:** Trust policies and logs can't tell agents apart, and a microVM can't have an identity.
- **Kept as the default:** It's enough for a fleet whose policies don't have to tell agents apart.

### SPIRE's admin socket
The entries have a selector that no SPIRE attestor produces, `hl-agents:agent:<name>`. `hl-agentd` is an authorized delegate, and gets the agents' SVIDs by that selector from the [DelegatedIdentity API](https://github.com/spiffe/spire/blob/main/doc/spire_agent.md#delegated-identity-api), on the SPIRE agent's admin socket.
- **Pros:** No process can get an agent's SVID from the Workload API socket. The fleet's user keeps one identity there, so a program can't use the wrong one by mistake.
- **Cons:** SPIRE trusts the selectors that a delegate sends, so a delegate can act as every workload on the host, except admin and downstream ones. That includes `hl`'s services and the secrets that their IDs unlock. SPIRE attests the delegate by the same unit, so every process of the fleet's user is one. The option would only be safe on a host without sensitive services. It also needs a second socket, with a folder, group and mode of its own, and SPIRE 1.15.2 or later.
- **Replaced:** We first chose it because an entry for the fleet user's unit lets every process of that user get the agents' SVIDs. But the admin socket gives the same processes those SVIDs and every other service's too. We had missed that a process can ask the Workload API for one of several identities by name, which makes a delegate unnecessary. A small separate delegate that only hands out agents' SVIDs would remove the extra power, but is one more privileged program, and gives `hl-agentd` no less than the Workload API does.

### A UID or system unit per agent
SPIRE attests a process per agent itself, such as a small helper in `hl-agent-identity@claude.service`, which hands `hl-agentd` that agent's SVIDs. A systemd *user* unit isn't enough, because SPIRE only sees `user@<uid>.service`.
- **Pros:** SPIRE can tell agents apart on the host. If each agent's Podman and Rex also ran under its own user, code that escapes a microVM could only act as its own agent.
- **Cons:** A user or system unit, a socket and its permissions for each agent. `hl agent apply` would have to create them as root, and today it doesn't apply the host. A helper alone adds little, because `hl-agentd` still gets every agent's SVIDs, and runs as the same user as the microVMs. Running each agent's Podman and Rex under its own user multiplies the images, networks, proxies and sign-ins.
- **Rejected:** Too many parts per agent. It's still the tighter choice, for agents that must be isolated from each other on one host.

### Mounting the Workload API socket in the microVM
This would bind-mount `/run/spire/agent/public/api.sock` into each `krun` guest.
- **Pros:** The standard way for a container to get an SVID.
- **Cons:** A Unix socket and the caller's credentials (`SO_PEERCRED`) don't cross the VM boundary. A bridge on the host would make each guest look like the bridge's own process, so SPIRE couldn't tell microVMs apart. If it did work, SPIRE would see the fleet's user and give the guest the SVIDs of `hl-agentd` and every agent.
- **Rejected:** It can't work without a bridge, and isn't safe with one.

### A SPIRE agent in each microVM
Each guest would join with a one-time join token.
- **Pros:** The guest gets a full Workload API, with only its own agent's identity.
- **Cons:** Each run starts more slowly. `hl-agentd` needs access to the SPIRE server's API to create tokens and entries, which is more power than the identities of one host's agents. Each run leaves a node to clean up, and the guest has to reach the SPIRE server.
- **Rejected:** It moves the trust from one host to the whole trust domain.

### SPIFFE's Broker API
The SPIRE agent also has the newer [SPIFFE Broker API](https://github.com/spiffe/spire/blob/main/doc/spire_agent.md#spiffe-broker-api), where its own attestors, not the caller, find the selectors.
- **Pros:** Unlike with the admin socket, the caller can't make up selectors.
- **Cons:** It's experimental. It takes a PID or a Kubernetes object, and the PID of any process of the fleet's user gives the same unit.
- **Rejected:** It can't tell our agents apart any better than the Workload API, which is stable and already in use.

## Consequences

### Positive
- **A policy can trust one agent,** and logs of SPIRE and octo-sts show which one asked.
- **No state per run in SPIRE:** entries change only with the config.
- **No new access to the host's other services:** the option works on any host that runs agents.
- **Ready for microVMs:** the same ID works for mTLS once egress allows it.

### Negative / Trade-offs
- **Any process of the fleet's user can get any agent's identity,** and for agents applied on their own, even with the option off.
- **Every program of the fleet's user that uses SPIRE has to choose its identity.** One that takes the first SVID can act as the wrong one.
- **More policies to maintain:** at least one subject per agent, and a careful move for existing fleets.
- **One more way for a run to fail:** a missing entry stops the agents with an `stsIdentity`.
- **It depends on `hl`:** both repositories have to agree on the ID and the unit.
- **Two hosts with an agent of the same name share its identity.**
