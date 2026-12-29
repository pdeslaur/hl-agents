---
title: Watch runs in Rex
weight: 3
aliases:
  - /guides/watch-runs-in-rex/
---

Connect Rex to a host's Rex server, open a run's tab to watch or type into an agent, and close tabs when you don't need them. This guide assumes [How a run works]({{< relref "/learn/how-a-run-works#session" >}}).

## Connect to the Rex server

By default, [`tailscale`]({{< relref "/reference/fleet#fleet" >}}) is `true`, so the host's Rex server joins your tailnet as its own device named `<host>-agents` (set with [`tailscaleHostname`]({{< relref "/reference/fleet#fleet" >}})). Your tailnet needs MagicDNS and HTTPS certificates turned on. You connect once, after applying the host:

1. On the host, get a Tailscale sign-in link and open it in your browser:

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     /usr/local/bin/rex server tailscale login
   ```

   `3000` is the fleet's [`uid`]({{< relref "/reference/fleet#fleet" >}}). `XDG_RUNTIME_DIR` tells `rex` which server holds your runs; without it, `rex` starts a separate empty server.

2. In Rex for Mac, choose **Add Remote Host…** and enter `https://srv01-agents.<tailnet>.ts.net`, with your tailnet's name.

**Only the Tailscale user who signed the device in can connect.** See [Remote Access](https://www.superlogical.com/rex/docs/linux/remote-access) in the Rex docs for other clients.

**To use `hl agent run` from your own machine**, give the server the label `hl-agents` in `rex hosts`, or set `HL_AGENTS_REX_HOST`. See [Work with an agent yourself]({{< relref "/guides/give-agents-work/interactive-runs" >}}).

## Open a session

Open the run's [Rex session]({{< relref "/learn/how-a-run-works#session" >}}) on `<host>-agents` in Rex, then the tab named after its agent and work, such as `issue-worker #118`. The session is named after the repository, such as `app` for `example/app`. Its first tab, **Overview**, lists the runs in the repository and their results. A run you started by hand has a session named after its [label]({{< relref "/learn/how-a-run-works#label" >}}).

**A tab closes once its agent has been finished for [`keepOpen`]({{< relref "/reference/agent#agent" >}})** (2 minutes by default), output included. To read the output later, set a longer time, such as `"1h"`. See [When a tab closes]({{< relref "/reference/agent#when-a-tab-closes" >}}).

**After the Rex server restarts, an open Overview is a plain shell.** To get the list back, [close the session](#close-a-tab) once its runs are done. The next run opens another one. Until then, use [`hl-agentctl watch`]({{< relref "/reference/hl-agentctl#watch" >}}).

## Close a tab

To close one run's tab before [`keepOpen`]({{< relref "/reference/agent#agent" >}}) has passed, pass its session ID, from the `SESSION` column of [`hl-agentctl runs`]({{< relref "/reference/hl-agentctl#runs" >}}), and the tab's name in quotes. `rex` calls a tab a window:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  /usr/local/bin/rex window close \
  -s session:01a29138-c2e8-75c9-8cd0-1ff9ca643bf1 "issue-worker #118"
```

If several tabs have that name, pass the run's `windowId` from [`GET /runs`]({{< relref "/reference/http-api#run-record" >}}) instead.

**`rex kill` ends every run in a session.** Use it for a run you started by hand, which has a session to itself, to stop all the work that reconcilers started in a repository, or to close a session without runs in progress before it [closes by itself]({{< relref "/reference/agent#when-a-shared-session-closes" >}}):

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  /usr/local/bin/rex kill fix-login
```

To close every tab as soon as its agent finishes, set `keepOpen: "0s"`. A run that reaches its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}) always loses its tab. To end a hanging agent sooner, see [Stop a stuck agent]({{< relref "/guides/fix-problems/stop-a-stuck-agent" >}}).
