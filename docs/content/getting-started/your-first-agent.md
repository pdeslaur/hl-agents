---
title: Your First Agent
weight: 3
---

This page takes you from an empty directory to a finished agent run. The agent reads a repository and prints a summary of it, so it doesn't need a GitHub token.

You need an `hl` binary that includes hl-agents, a host and an agent image. See [Installation]({{< relref "/getting-started/installation" >}}). The examples use Claude Code as the agent.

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
		// Installs hl-agentd and hl-agentctl.
		dispatcher: {
			url:     "https://github.com/pdeslaur/hl-agents/releases/download/v0.2.0/hl-agents-linux-amd64.tar.gz"
			sha256:  "4bfd8feea54621e68a44bc65bdac523dd548d45a123914abe30dd40bf879069e"
			extract: "hl-agentd"
		}
		agents: "claude": {
			image:   "ghcr.io/example/agent-claude:latest"
			command: ["claude", "-p", "Summarize what this repository does."]
			repos:   ["example/app"]
			oauth: {
				hostPath:  "/var/lib/hl-agents/oauth/claude/.credentials.json"
				guestPath: "/root/.claude/.credentials.json"
			}
		}
	}
}
```

Replace these values with your own:

| Field | Value |
|---|---|
| `srv01` | A name for the host, used in `hl` commands |
| `ssh.host` | The address you reach the host at over SSH |
| `image` | Your agent's container image, with its registry |
| `repos` | The GitHub repositories the agent may work on. Use one public repository for now. |

`dispatcher` is the hl-agents release to install on the host. To use a newer one, change both the URL and the checksum, which is in the `checksums.txt` of each [release](https://github.com/pdeslaur/hl-agents/releases).

`oauth` mounts a credential file from the host into the microVM, read-only. You create that file after the host is set up. Remove `oauth` if your image gets its credentials another way.

**The agent can read its credentials and send them anywhere.** Public internet access is open by default, so only use images and repositories you trust.

## Check, plan and apply

1. Validate the spec. This runs offline:

   ```bash
   hl check
   ```

   It prints what it would deploy to each host:

   ```text
   srv01: 9 files, 5 units
   ```

2. See what would change on the host:

   ```bash
   hl host plan srv01
   ```

3. Apply it. `hl` shows the plan again and asks before it changes anything:

   ```bash
   hl host apply srv01
   ```

**MicroOS needs a reboot to install packages.** If any are missing, `hl` asks to reboot the host, waits for it to come back and continues. If you answer no, reboot it yourself and run `hl host apply srv01` again.

## Add the agent's credentials

On a Linux machine where you're signed in to Claude Code, copy the credential file to the host:

```bash
scp ~/.claude/.credentials.json srv01.example.com:claude-credentials.json
```

Then, on the host, move it to the `hostPath` in your spec. The `agents` user must own it:

```bash
sudo install -D -o agents -g agents -m 600 claude-credentials.json \
  /var/lib/hl-agents/oauth/claude/.credentials.json
rm claude-credentials.json
```

## Start a run

Run the remaining commands on the host, as the `agents` user. First, list your agents:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl agents
```

```text
AGENT   QUOTA  RUNNING  SCHEDULE  REPOS
claude  0/10   false    -         example/app
```

Then start a run:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude -label first-run -async
```

The label names the run, its Rex session and its branch, `agent/first-run`. Use a new label for each run. Without `-label`, it's the agent's name and a timestamp. You don't need `-repo`, because the agent has only one repository.

**Use `-async` for runs you don't want to wait for.** Without it, `hl-agentctl` waits for the run to finish. If you interrupt it, the run is recorded as failed and its clone is deleted, but the microVM keeps running.

> [!WARNING]
> The clone at `/work` is deleted when the run ends or reaches its `ttl`, 30 minutes by default. An agent must commit and push its work before then, or the work is lost.

The agent on this page changes nothing, so it has nothing to push. One that does needs credentials to push with, and a run gets no GitHub token by default. See [What's hl-agents]({{< relref "/getting-started/what-is-hl-agents" >}}) for how tokens are minted for each run.

## Find the run

List recent runs, newest first:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl runs
```

When the run is finished, its status is `succeeded` or `failed`:

```text
LABEL      AGENT   REPO         STATUS     EXIT  SESSION                                       ERROR
first-run  claude  example/app  succeeded  0     session:01a29138-c2e8-75c9-8cd0-1ff9ca643bf1
```

While it's `running`, the `SESSION` column is empty and `EXIT` is `0`. You can open the session by its label in the meantime.

**The list doesn't survive a restart.** `hl-agentd` keeps the last 100 runs in memory, so restarting it clears them.

## Open the Rex session

The session holds the agent's terminal. It stays open after the agent exits, so you can open it during the run or afterwards.

### On the host

Print the session's output with the `rex` command:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  /usr/local/bin/rex capture -s first-run --trim
```

`3000` is the user ID of `agents`. `XDG_RUNTIME_DIR` is how `rex` finds the server that holds your runs. Without it, `rex` looks for another server and starts an empty one.

### From another device

By default, the Rex server joins your tailnet as its own device, named `<host>-agents`. Your tailnet needs MagicDNS and HTTPS certificates turned on.

1. The first time, get a Tailscale sign-in link on the host and open it in your browser:

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     /usr/local/bin/rex server tailscale login
   ```

2. In Rex for Mac, choose **Add Remote Host…** and enter `https://srv01-agents.<tailnet>.ts.net`, with your tailnet's name.
3. Open the `first-run` session.

Only the Tailscale user who signed the device in can connect. See [Remote Access](https://www.superlogical.com/rex/docs/linux/remote-access) in the Rex docs for other clients.

### Close the session

When the run is finished and you've read the output, end the session on the host:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  /usr/local/bin/rex kill first-run
```
