---
title: Stop a stuck agent
weight: 2
aliases:
  - /guides/stop-a-stuck-agent/
---

Close a hanging agent's Rex tab before its `ttl` does, which also removes its microVM, so it stops using compute, credentials and network access. This guide assumes [How a run works]({{< relref "/learn/how-a-run-works" >}}) and [Time limit]({{< relref "/learn/what-limits-a-run#time-limit" >}}).

Run these commands on the host (`3000` is the default [`uid`]({{< relref "/reference/fleet#fleet" >}})):

1. Find the run's session ID with [`hl-agentctl runs`]({{< relref "/reference/hl-agentctl#runs" >}}):

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl runs
   ```

2. Close its tab, with the ID from the `SESSION` column and the tab's name in quotes, which is the agent's name and its [work]({{< relref "/reference/agent#session-names" >}}):

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     /usr/local/bin/rex window close \
     -s session:01a29138-c2e8-75c9-8cd0-1ff9ca643bf1 "issue-worker #118"
   ```

   If several tabs have that name, pass the run's `windowId` from [`GET /runs`]({{< relref "/reference/http-api#run-record" >}}) instead.

   A run you started by hand has a session to itself, so end that with `rex kill` and the session ID. For other runs, `rex kill` also stops every other run that reconcilers started in the repository.

`hl-agentd` then removes the microVM: at once if it's still waiting on the run, or within a minute if you interrupted `hl-agentctl`.

## If the microVM is still there

`hl-agentd` logs `clean up after run failed` when it can't close a tab or remove a microVM, and tries again every minute. To remove a microVM yourself, read `containerName` from [`GET /runs`]({{< relref "/reference/http-api#get-runs" >}}) or list the containers, whose names contain the agent name and run label:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 podman ps
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  podman rm --force --time 0 <containerName>
```

## What else to watch for

**Restarting `hl-agentd` doesn't stop agents.** It picks their runs up again. See [Restarts]({{< relref "/learn/how-a-run-works#restarts" >}}).

**A run you don't stop ends at its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}).** `hl-agentd` closes the tab and removes the microVM. Set a shorter `ttl` to end hanging agents sooner.

**Interrupting `hl-agentctl` doesn't stop the agent.** Pressing Ctrl+C on [`hl-agentctl run`]({{< relref "/reference/hl-agentctl#run" >}}) or [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) marks the run `failed` and deletes its clone, but the Rex tab and microVM keep running until the agent exits, the run reaches its `ttl` or you close the tab.

**Reconcilers retry stopped work.** An issue, pull request or path whose run you stopped is picked again later until it reaches [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}), unless you remove its label or stop it matching [`reconciler`]({{< relref "/reference/reconcilers#reconciler" >}}).
