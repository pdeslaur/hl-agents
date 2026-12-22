---
title: Stop a stuck agent
weight: 12
---

End a hanging agent's Rex session, which also removes its microVM, so it stops using compute, credentials and network access. This guide assumes [How a run works]({{< relref "/learn/how-a-run-works" >}}) and [Time limit]({{< relref "/learn/what-limits-a-run#time-limit" >}}).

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

`hl-agentd` then removes the microVM: at once if it's still waiting on the run, or within a minute if the run already passed its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}).

## If the microVM is still there

`hl-agentd` logs `clean up after run failed` when it can't close a session or remove a microVM, and tries again every minute. To remove a microVM yourself, read `containerName` from [`GET /runs`]({{< relref "/reference/http-api#get-runs" >}}) or list the containers, whose names contain the agent name and run label:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 podman ps
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  podman rm --force --time 0 <containerName>
```

## What else to watch for

**Restarting `hl-agentd` stops every agent**, except in open interactive runs. See [Restarts]({{< relref "/learn/how-a-run-works#restarts" >}}).

**Set `keepOpen: false` to clean up on `ttl` automatically.** With [`keepOpen`]({{< relref "/reference/configuration#agent" >}})`: false`, `hl-agentd` closes the session and removes the microVM when the agent exits or hits `ttl`.

**Interrupting `hl-agentctl` doesn't stop the agent.** Pressing Ctrl+C on [`hl-agentctl run`]({{< relref "/reference/hl-agentctl#run" >}}) or [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) marks the run `failed` and deletes its clone, but the Rex session and microVM keep running until you close the session.

**Reconcilers retry stopped work.** An issue, pull request or path whose run you stopped is picked again at a later sweep until it reaches [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}), unless you remove its label or stop it matching [`trigger`]({{< relref "/reference/configuration#trigger" >}}).
