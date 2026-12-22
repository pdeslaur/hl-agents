---
title: Stop a stuck agent
weight: 12
---

End a hanging agent's Rex session and remove its microVM so it stops using compute, credentials and network access. This guide assumes [How a run works]({{< relref "/learn/how-a-run-works" >}}) and [Time limit]({{< relref "/learn/what-limits-a-run#time-limit" >}}).

Run these commands on the host (`3000` is the default [`uid`]({{< relref "/reference/configuration#fleet" >}})):

1. Find the run's session ID with [`hl-agentctl runs`]({{< relref "/reference/hl-agentctl#runs" >}}):

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl runs
   ```

2. End its Rex session:

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     /usr/local/bin/rex kill fix-login
   ```

   If several sessions share a label, pass the session ID from the `SESSION` column instead.

3. If the run already passed its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}) or `hl-agentd` restarted, remove its microVM too. Read `containerName` from [`GET /runs`]({{< relref "/reference/http-api#get-runs" >}}) or list running containers:

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 podman ps
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     podman rm --force --time 0 <containerName>
   ```

## When you also need `podman rm`

**Ending an active session removes its microVM.** While `hl-agentd` is still waiting on the run, `rex kill` stops the session and `hl-agentd` removes the microVM for you.

**Runs past `ttl` or across a restart need `podman rm`.** With [`keepOpen: true`]({{< relref "/reference/configuration#agent" >}}) (the default), a hanging agent can outlive `ttl`, and `hl-agentd` stops watching it. Restarting `hl-agentd` also stops watching running microVMs and clears `GET /runs`. Find the container in `podman ps`; container names contain the agent name and run label.

**Set `keepOpen: false` to clean up on `ttl` automatically.** With [`keepOpen`]({{< relref "/reference/configuration#agent" >}})`: false`, `hl-agentd` closes the session and removes the microVM when the agent exits or hits `ttl`.

## What else to watch for

**Interrupting `hl-agentctl` doesn't stop the agent.** Pressing Ctrl+C on [`hl-agentctl run`]({{< relref "/reference/hl-agentctl#run" >}}) or [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) marks the run `failed` and deletes its clone, but the Rex session and microVM keep running.

**Reconcilers retry stopped work.** An issue, pull request or path whose run you stopped is picked again at a later sweep until it reaches [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}), unless you remove its label or stop it matching [`trigger`]({{< relref "/reference/configuration#trigger" >}}).
