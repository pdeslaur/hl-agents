---
title: What an agent can reach
weight: 5
aliases:
  - /security/
  - /security/security-model/
---

Running an agent in a microVM behind an egress proxy protects your host and your local network, not the credentials you give the agent. Before you give an agent a token, know what it can reach and what can go wrong if untrusted input steers it.

For example, this [octo-sts](https://github.com/octo-sts/app) trust policy in `example/.github` lets an agent open pull requests on one repository:

```yaml
issuer: https://spire.example.com
subject: spiffe://lab.example.com/host/srv01/agents

permissions:
  contents: write
  issues: read
  pull_requests: write

repositories:
  - app
```

See [Let an agent push]({{< relref "/guides/configure-agents/let-an-agent-push#turn-on-tokens" >}}) for how to set this up. Once a run has a token from this policy, the boundary around it works like this:

**The microVM isolates the host, not its own mounts.** Each run executes in its own rootless [microVM]({{< relref "/learn/how-a-run-works#microvm" >}}) with a fresh clone at `/work`. Host files, the SPIRE sockets, the `hl-agentd` and Rex sockets, and other runs' transcripts stay outside. Any credential file you mount with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}) is read only, so the agent can't edit it, but it can still read it.

**The proxy blocks your LAN, not the internet.** MicroVMs sit on an internal network that doesn't forward traffic, and reach the internet through `hl-agents-proxy`, which refuses private, loopback, link-local, multicast and Tailscale addresses. Public egress is open by default on any port, so an agent can send anything it can read — private code, its `oauth` file or its GitHub token — to any public host. [`allowHosts`]({{< relref "/reference/agent#agent" >}}) keeps a well-behaved agent on track, not a hostile one.

**The token covers everything the trust policy allows.** With [`stsIdentity`]({{< relref "/reference/agent#agent" >}}), `hl-agentd` exchanges a SPIRE identity, the host's or [the agent's own]({{< relref "/reference/fleet#agent-identities" >}}), for a one-hour GitHub token that isn't revoked when the run ends. That token works on every repository and permission in the policy above, not only the run's repository. Issues, repository files and web pages can steer an agent to push unwanted code or exfiltrate its credentials, and isolation doesn't stop that.

## Reduce the risk

1. Give each agent only the repositories and permissions it needs. Always list `repositories` in the trust policy.
2. Use credentials made for the agent, which you can revoke and which have a spending limit.
3. Protect your default branch, and review each pull request before you merge it.
4. Only label issues from people you trust.
5. Keep [`rateLimits`]({{< relref "/reference/agent#agent" >}}) low until you know how the agent behaves.
6. Set [`allowHosts`]({{< relref "/guides/configure-agents/limit-network-access" >}}) to catch mistakes, not to contain hostile code.

For the full access table, blocked address ranges and every limit of the isolation, see [Security limits]({{< relref "/reference/security-limits" >}}).
