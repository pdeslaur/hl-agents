---
title: Run your first agent
weight: 1
aliases:
  - /getting-started/your-first-agent/
---

Go from an empty directory to a finished Claude Code run on a host, watched from Rex on your machine.

## Prerequisites

- An `hl` binary that includes hl-agents, a host and a container image with Claude Code. See [Install hl-agents]({{< relref "/guides/set-up/install-hl-agents" >}}).
- Rex for Mac and a [Tailscale](https://tailscale.com) account with MagicDNS and HTTPS certificates enabled.

## Steps

1. **Write a spec.** Create `lab.cue` in an empty directory:

   ```cue
   package lab

   import (
   	"github.com/pdeslaur/hl"
   	"github.com/pdeslaur/hl/schema"
   	"github.com/pdeslaur/hl-agents/modules/fleet"
   )

   hl.#Lab

   hosts: srv01: {
   	platform: schema.#MicroOS & {arch: "amd64"}
   	ssh: host: "srv01.example.com"
   	modules: "fleet": fleet.#Fleet & {
   		agents: "claude": {
   			clis: [{
   				image:   "ghcr.io/example/agent-claude:latest"
   				command: ["claude"]
   			}]
   			repos: ["example/app"]
   		}
   	}
   }
   ```

   Replace `srv01` (host name), `ssh.host` (SSH address), [`image`]({{< relref "/reference/agent#cli" >}}) (container image with registry) and [`repos`]({{< relref "/reference/agent#agent" >}}) (one public GitHub repository). See [`#Fleet`]({{< relref "/reference/fleet#fleet" >}}) for all options.

2. **Validate the spec.**

   ```bash
   hl check
   ```

   ```text
   srv01: 9 files, 5 units
   ```

   If it prints `7 files`, your `hl` binary doesn't embed `hl-agentd` and `hl-agentctl`; rebuild it as shown in [Install hl-agents]({{< relref "/guides/set-up/install-hl-agents" >}}).

3. **Plan and apply the host.**

   ```bash
   hl host plan srv01
   hl host apply srv01
   ```

   `hl` shows the plan and asks before changing the host. On MicroOS, it asks to reboot if packages are missing, waits for the host to return and finishes applying.

4. **Connect to the host's Rex server.** Run this on the host; it prints a Tailscale sign-in link. Open the link in your browser, then add `https://srv01-agents.<tailnet>.ts.net` in Rex for Mac (**Add Remote Host…**):

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     /usr/local/bin/rex server tailscale login
   ```

   See [Watch runs in Rex]({{< relref "/guides/set-up/watch-runs-in-rex#connect-to-the-rex-server" >}}) for other clients and `hl agent run` setup.

5. **Start a run on the host.** List your agents with [`hl-agentctl agents`]({{< relref "/reference/hl-agentctl#agents" >}}), then start a [run]({{< relref "/learn/how-a-run-works" >}}) with [`hl-agentctl run`]({{< relref "/reference/hl-agentctl#run" >}}):

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl agents
   ```

   ```text
   AGENT   CLI     MODEL  QUOTA         RUNNING  PAUSED  SCHEDULE  REPOS
   claude  claude  -      0/10 per 24h  false    -       -         example/app
   ```

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude -label first-run -async
   ```

   It prints the run's JSON record with `"status": "running"`. To start a session from your own machine instead, see [Work with an agent yourself]({{< relref "/guides/give-agents-work/interactive-runs" >}}).

6. **Check that it's running.**

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl runs
   ```

   ```text
   LABEL      AGENT   CLI     MODEL  REPO         STATUS   EXIT  SESSION  ERROR
   first-run  claude  claude  -      example/app  running  0
   ```

   See [`hl-agentctl runs`]({{< relref "/reference/hl-agentctl#runs" >}}) for each column.

7. **Sign in and give the agent a task.**

   > [!WARNING]
   > The agent can send anything it can read to the internet, including the credentials you sign in with. Only use images and repositories you trust. See [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}).

   Open the `first-run` session on `srv01-agents` in Rex, follow Claude Code's sign-in prompts, ask `Summarize what this repository does.` and enter `/exit` when it answers. Leaving Claude Code idle for 2 minutes also closes the session and marks the run `succeeded`; see [Closing finished sessions]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}).

   An interactive sign-in lasts for one [microVM]({{< relref "/learn/how-a-run-works#microvm" >}}). For unattended credentials, see [`#OAuthMount`]({{< relref "/reference/agent#oauthmount" >}}); for pushing to GitHub, see [Let an agent push]({{< relref "/guides/configure-agents/let-an-agent-push" >}}).

8. **Check the result and close the session.**

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl runs
   ```

   ```text
   LABEL      AGENT   CLI     MODEL  REPO         STATUS     EXIT  SESSION                                       ERROR
   first-run  claude  claude  -      example/app  succeeded  0     session:01a29138-c2e8-75c9-8cd0-1ff9ca643bf1
   ```

   If you exited with `/exit`, the [session]({{< relref "/learn/how-a-run-works#session" >}}) stays open for 2 more minutes. To close it sooner, end it on the host (see [Watch runs in Rex]({{< relref "/guides/set-up/watch-runs-in-rex#close-a-tab" >}})):

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     /usr/local/bin/rex kill first-run
   ```
