---
title: Give each agent its own identity
weight: 6
---

Move a running fleet to [`agentIdentities`]({{< relref "/reference/fleet#agent-identities" >}}), so that a trust policy can trust one agent instead of every agent on the host. In this order, the agents keep getting their GitHub tokens.

**The option doesn't isolate agents from each other on the host.** Any process of the fleet's user, such as a compromised `hl-agentd` or code that escapes a microVM, can get the identity of every agent on the host. See [Security limits]({{< relref "/reference/security-limits#files-runs-and-host" >}}).

This guide assumes a fleet that gets its tokens as in [Let an agent push]({{< relref "/guides/configure-agents/let-an-agent-push" >}}). The examples move the agent `claude` on `srv01`, in a lab whose SPIRE server is the service `spire-server` on another host.

## Steps

1. **Let the policies trust both identities.** Change every policy that an agent on the host names in `stsIdentity`, in the `.github` repository of each owner in its `repos`. Replace `subject` with a `subject_pattern`, because octo-sts refuses a policy with both:

   ```yaml
   subject_pattern: spiffe://lab\.example\.com/(host/srv01/agents|agent/claude)
   ```

   If agents share a policy, see [When agents share a policy](#when-agents-share-a-policy). Don't change the policies for `observerIdentity`, `questionIdentity`, `issuesIdentity` and `checksIdentity`: `hl-agentd` still uses the host's identity for those.

2. **Wait 65 minutes.** octo-sts caches a policy for 5 minutes, and can use an old copy for up to an hour more while GitHub limits its requests.

3. **Turn the option on** in your lab, and check the spec:

   ```cue
   package lab

   import "github.com/pdeslaur/hl-agents/modules/fleet"

   hosts: srv01: modules: "fleet": fleet.#Fleet & {
   	spiffe:          true
   	agentIdentities: true
   }
   ```

   ```bash
   hl check
   ```

   It refuses agent names that [can't be in a SPIFFE ID]({{< relref "/reference/agent#names-in-spiffe-ids" >}}). If you changed the fleet's `uid`, set the same one on [agents applied on their own]({{< relref "/reference/agent#deploy-an-agent-on-its-own" >}}).

4. **Pick a quiet time.** The next two steps restart the SPIRE server, then `hl-agentd`. For a short time, agents can't get a token. Apply when no scheduled run is about to start, and don't start one by hand. The SPIRE server's restart affects every host in the lab.

   Runs in progress already have their token and go on. Work that a `reconciler` finds in that time stays queued, and `hl-agentd` tries it again after 10 minutes.

5. **Apply the SPIRE server,** which registers the agents' identities, including those of agents applied on their own:

   ```bash
   hl apply spire-server
   ```

6. **Then apply the host:**

   ```bash
   hl host apply srv01
   ```

7. **Check that a run gets its token,** on the host. Repeat this for each agent with an `stsIdentity`, and for each owner in its `repos`:

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude -repo example/app -- true
   ```

   `true` replaces the agent's command, so the run ends without using the model. It still counts toward `rateLimits`. In the record that it prints, `status` must be `succeeded`. `hl-agentd` never falls back to the host's identity, so the token came from the agent's own.

   If `error` mentions the token, see [If minting fails]({{< relref "/guides/configure-agents/let-an-agent-push#if-minting-fails" >}}), or [go back](#go-back).

8. **Let the policies trust only the agent.** Until you do, each policy still trusts every agent on the host. Replace `subject_pattern`:

   ```yaml
   subject: spiffe://lab.example.com/agent/claude
   ```

   Wait 65 minutes, then repeat step 7 to test the final policy. If it fails, put the `subject_pattern` of step 1 back.

## When agents share a policy

Name them all in step 1:

```yaml
subject_pattern: spiffe://lab\.example\.com/(host/srv01/agents|agent/(claude|codex))
```

In step 8, leave out only the host:

```yaml
subject_pattern: spiffe://lab\.example\.com/agent/(claude|codex)
```

**If fleets on several hosts use the policy, keep trusting each host until it has moved.** In step 1, name them all, such as `host/(srv01|srv02)/agents`, and all their agents. Leave a host out once its agents pass step 7.

**To give the agents different permissions, give each its own policy.** Once they've moved, add a policy with the agent's `subject` for each one. Then set each agent's `stsIdentity` to its policy, and apply.

## Go back

1. If you did step 8, repeat steps 1 and 2, so that the policies trust both identities again.
2. Set `agentIdentities: false`, and keep `spiffe: true`.
3. At a quiet time, apply the host **before** the SPIRE server. `hl-agentd` needs the agents' identities until the host is applied, and applying the server deletes them:

   ```bash
   hl host apply srv01
   hl apply spire-server
   ```

4. Check a run as in step 7.
5. Let the policies trust only the host, with the `subject` that they had before, such as `spiffe://lab.example.com/host/srv01/agents`.
