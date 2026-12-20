---
title: Dispatching Runs
weight: 1
---

`hl-agentctl run` starts an agent by hand. Use it for one-off tasks, and to try an agent before you put it on a schedule.

Run it on the host, as the fleet user:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude \
  -repo example/app -label fix-login -async
```

This clones `example/app`, creates the branch `agent/fix-login` and starts the `claude` agent in a Rex session named `fix-login`. The other commands on this page leave out `sudo -u agents` and the path.

## Options

| Option | What it does |
|---|---|
| `-repo owner/name` | The repository to clone. It must be in the agent's `repos`. |
| `-label name` | The name of the run, its Rex session and its branch |
| `-async` | Return once the run is accepted, instead of when it finishes |
| `-- command...` | Replace the agent's command for this run |

Put the options after the agent's name, and the command last.

## Choose a repository

**You can leave out `-repo` if the agent has exactly one repository.** The run uses that one.

**With several repositories, a run without `-repo` gets none.** It isn't refused. `/work` starts as an empty directory, and the run gets no GitHub token. The same happens for an agent without `repos`. Unlike a clone, this directory isn't deleted when the run ends. It stays in `/var/lib/hl-agents/worktrees/<label>`, and another run with the same label gets the files in it.

**A private repository needs a GitHub token.** Without one, `hl-agentd` can only clone public repositories. See [GitHub Tokens]({{< relref "/guides/github-tokens" >}}).

## Labels and branches

By default, the label is the agent's name and a Unix timestamp, such as `claude-1797729120`. A label for a run on a repository can't contain spaces, `/` or `\`.

**Each run starts from the repository's default branch.** That's true even if `agent/<label>` already exists on GitHub. If you reuse a label, the new branch doesn't include the earlier commits, so GitHub can reject a normal push.

**Two runs on repositories can't use the same label at the same time.** The second one fails, because the first one's clone is in the way.

> [!WARNING]
> The clone is deleted when the run ends or reaches its `ttl`. Have your agent commit and push before then.

## Wait for a run

By default, `hl-agentctl run` waits for the run to finish, then prints its record as JSON. With `-async`, it prints the record right away, with the status `running`.

**`hl-agentctl` exits with 0 even if the agent failed.** Read `status` and `exitCode` in the output. It only exits with an error if the run wasn't accepted, for example because the agent reached its daily cap.

**With `-async`, look for later errors in `hl-agentctl runs`.** Cloning and minting a token happen after the command returns, so if they fail, the reason is in the `ERROR` column.

**Interrupting the command doesn't stop the agent.** Without `-async`, pressing Ctrl+C marks the run as failed and deletes its clone, but the microVM keeps running.

## Replace the command

Everything after `--` replaces the agent's `command` for one run. The image and the rest of the agent's settings stay the same:

```bash
hl-agentctl run claude -label tests -- claude -p "Run the tests and explain any failure."
```

**`run` ignores the agent's `prompt` and `trigger`.** It starts the agent's `command` as it is. To start a run with the prompt, use [`hl-agentctl reconcile`]({{< relref "/guides/github-issues#sweep-now" >}}).

## Watch a run in Rex

Each run has its own Rex session, named after its label. Open it to watch the agent or to type into it. [Your First Agent]({{< relref "/getting-started/your-first-agent#connect-to-the-rex-server" >}}) shows how to connect.

**Sessions stay open after the agent exits.** This lets you read the output later, but they add up. End one when you don't need it any more:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  /usr/local/bin/rex kill fix-login
```

If several sessions have the same label, use the ID from the `SESSION` column of `hl-agentctl runs`.

**Set `keepOpen: false` to close sessions automatically.** The session then closes when the agent exits, and its output goes with it:

```cue
agents: "claude": {
	image:    "ghcr.io/example/agent-claude:latest"
	command:  ["claude"]
	repos:    ["example/app"]
	keepOpen: false
}
```

**`keepOpen` only keeps the terminal.** The microVM and the clone are removed either way.

**A finished agent's session is closed, whatever `keepOpen` says.** An interactive agent that's done its work is closed after [`closeAfter`]({{< relref "/guides/schedules-and-quotas#finished-runs" >}}), and its output goes with it.
