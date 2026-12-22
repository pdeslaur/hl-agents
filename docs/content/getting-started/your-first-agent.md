---
title: Your First Agent
weight: 3
---

This page takes you from an empty directory to a finished agent run. You start an interactive Claude Code agent, sign in to it from its Rex session and give it a task.

You need an `hl` binary that includes hl-agents, a host and an agent image. See [Installation]({{< relref "/getting-started/installation" >}}). You also need Rex for Mac and a [Tailscale](https://tailscale.com) account, to open the session from your own machine.

## Write a spec

Create a `lab.cue` in an empty directory:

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
			image:   "ghcr.io/example/agent-claude:latest"
			command: ["claude"]
			repos:   ["example/app"]
		}
	}
}
```

Replace these values with your own:

| Field | Value |
|---|---|
| `srv01` | A name for the host, used in `hl` commands |
| `ssh.host` | The address you reach the host at over SSH |
| `image` | A container image with Claude Code, including its registry |
| `repos` | The GitHub repositories the agent may work on. Use one public repository for now. |

**The agent can send anything it can read to the internet.** That includes the credentials you sign in with, so only use images and repositories you trust.

## Check, plan and apply

1. Validate the spec. This runs offline:

   ```bash
   hl check
   ```

   It prints what it would deploy to each host:

   ```text
   srv01: 9 files, 5 units
   ```

   If it says `7 files`, your `hl` binary doesn't include `hl-agentd` and `hl-agentctl`. Build it again as shown in [Installation]({{< relref "/getting-started/installation" >}}).

2. See what would change on the host:

   ```bash
   hl host plan srv01
   ```

3. Apply it. `hl` shows the plan again and asks before it changes anything:

   ```bash
   hl host apply srv01
   ```

**MicroOS needs a reboot to install packages.** If any are missing, `hl` asks to reboot the host, waits for it to come back and continues. If you answer no, reboot it yourself and run `hl host apply srv01` again.

## Connect to the Rex server

Each run has a session on the host's Rex server. By default, the server joins your tailnet as its own device, named `<host>-agents`. Your tailnet needs MagicDNS and HTTPS certificates turned on. You connect once, before your first run:

1. On the host, get a Tailscale sign-in link and open it in your browser:

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     /usr/local/bin/rex server tailscale login
   ```

   `3000` is the user ID of `agents`. `XDG_RUNTIME_DIR` is how `rex` finds the server that holds your runs. Without it, `rex` looks for another server and starts an empty one.

2. In Rex for Mac, choose **Add Remote Host…** and enter `https://srv01-agents.<tailnet>.ts.net`, with your tailnet's name.

Only the Tailscale user who signed the device in can connect. See [Remote Access](https://www.superlogical.com/rex/docs/linux/remote-access) in the Rex docs for other clients.

## Start a run

On the host, list your agents as the `agents` user:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl agents
```

```text
AGENT   CLI     MODEL  QUOTA  RUNNING  PAUSED  SCHEDULE  REPOS
claude  claude  -      0/10   false    -       -         example/app
```

Then start a run:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude -label first-run -async
```

The label names the run, its Rex session and its branch, `agent/first-run`. Use a new label for each run. Without `-label`, it's the agent's name and a timestamp. You don't need `-repo`, because the agent has only one repository.

**Use `-async` for runs you don't want to wait for.** Without it, `hl-agentctl` waits for the run to finish. If you interrupt it, the run is recorded as failed and its clone is deleted, but the microVM keeps running.

> [!WARNING]
> The clone at `/work` is deleted when the run ends or reaches its `ttl`, 30 minutes by default. The time you spend signing in counts. An agent must commit and push its work before then, or the work is lost.

## Find the run

List recent runs, newest first:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl runs
```

```text
LABEL      AGENT   MODEL  REPO         STATUS   EXIT  SESSION  ERROR
first-run  claude  -      example/app  running  0
```

The `SESSION` column stays empty until the run is finished. Use the label to find the session.

**The list doesn't survive a restart.** `hl-agentd` keeps the last 100 runs in memory, so restarting it clears them.

## Sign in and give the agent a task

1. In Rex, open the `first-run` session on `srv01-agents`. Claude Code is running in it.
2. Follow its prompts to sign in. Open the link it shows in your browser, then paste the code you get back into the session.
3. Ask for something that doesn't change the repository, such as `Summarize what this repository does.`
4. Enter `/exit` when you're done. This ends the run.

**The sign-in lasts for one run.** It's stored in the microVM, which is removed when the agent exits, so the next run asks again. An agent that runs unattended needs its credentials another way, such as a file on the host that you mount with the agent's [`oauth` option]({{< relref "/reference/configuration#oauthmount" >}}).

**This agent can't push.** A run gets no GitHub token by default. See [What's hl-agents]({{< relref "/getting-started/what-is-hl-agents" >}}) for how tokens are minted for each run.

## Check the result

List the runs again. The status is now `succeeded`, or `failed` if the agent exited with an error:

```text
LABEL      AGENT   MODEL  REPO         STATUS     EXIT  SESSION                                       ERROR
first-run  claude  -      example/app  succeeded  0     session:01a29138-c2e8-75c9-8cd0-1ff9ca643bf1
```

The session stays open after the agent exits, so you can still read its output in Rex. When you don't need it any more, end it on the host:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  /usr/local/bin/rex kill first-run
```
