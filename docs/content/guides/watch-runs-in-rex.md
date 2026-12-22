---
title: Watch runs in Rex
weight: 3
---

Connect Rex to a host's Rex server, open a run's session to watch or type into an agent, and close sessions when you don't need them. This guide assumes [How a run works]({{< relref "/learn/how-a-run-works#session" >}}).

## Connect to the Rex server

By default, [`tailscale`]({{< relref "/reference/configuration#fleet" >}}) is `true`, so the host's Rex server joins your tailnet as its own device named `<host>-agents` (set with [`tailscaleHostname`]({{< relref "/reference/configuration#fleet" >}})). Your tailnet needs MagicDNS and HTTPS certificates turned on. You connect once, after applying the host:

1. On the host, get a Tailscale sign-in link and open it in your browser:

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     /usr/local/bin/rex server tailscale login
   ```

   `3000` is the fleet's [`uid`]({{< relref "/reference/configuration#fleet" >}}). `XDG_RUNTIME_DIR` tells `rex` which server holds your runs; without it, `rex` starts a separate empty server.

2. In Rex for Mac, choose **Add Remote Host…** and enter `https://srv01-agents.<tailnet>.ts.net`, with your tailnet's name.

**Only the Tailscale user who signed the device in can connect.** See [Remote Access](https://www.superlogical.com/rex/docs/linux/remote-access) in the Rex docs for other clients.

**To use `hl agent run` from your own machine**, give the server the label `hl-agents` in `rex hosts`, or set `HL_AGENTS_REX_HOST`. See [Work With an Agent Yourself]({{< relref "/guides/interactive-runs" >}}).

## Open a session

Open the run's [Rex session]({{< relref "/learn/how-a-run-works#session" >}}) on `<host>-agents` in Rex. The session is named after the run's [label]({{< relref "/learn/how-a-run-works#label" >}}).

**Interactive Claude Code sessions close after idle output.** Leaving Claude Code idle for [`closeAfter`]({{< relref "/reference/configuration#agent" >}}) (2 minutes by default) after it answers closes the session, output included, and marks the run `succeeded`. See [Closing finished sessions]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}).

## Close a session

By default, [`keepOpen`]({{< relref "/reference/configuration#agent" >}}) is `true`, so sessions stay open after the agent exits. End one on the host when you don't need it any more:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  /usr/local/bin/rex kill fix-login
```

If several sessions have the same label, pass the session ID from the `SESSION` column of [`hl-agentctl runs`]({{< relref "/reference/hl-agentctl#runs" >}}) instead.

**Ending an active session stops the agent.** While `hl-agentd` is waiting for the run, `rex kill` also stops the agent and removes its microVM.

**After a run reaches [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}), remove its microVM too.** With `keepOpen: true`, a hanging agent can outlive `ttl`. Find its `containerName` from [`GET /runs`]({{< relref "/reference/http-api" >}}) and remove it on the host:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  podman rm --force --time 0 <containerName>
```

To close sessions automatically when the agent exits or hits `ttl`, set [`keepOpen: false`]({{< relref "/reference/configuration#agent" >}}).
