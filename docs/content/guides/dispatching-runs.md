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
| `-label name` | The [label]({{< relref "/learn/how-a-run-works#label" >}}) of the run, its Rex session and its branch |
| `-async` | Return once the run is accepted, instead of when it finishes |
| `-- command...` | Replace the agent's command for this run |

Put the options after the agent's name, and the command last.

## Choose a repository

**You can leave out `-repo` if the agent has exactly one repository.** The run uses that one.

**With several repositories, a run without `-repo` gets none.** It isn't refused. `/work` starts as an empty directory, and the run gets no GitHub token. The same happens for an agent without `repos`. Unlike a clone, this directory isn't deleted when the run ends. It stays in `/var/lib/hl-agents/worktrees/<label>`, and another run with the same label gets the files in it.

**A private repository needs a GitHub token.** Without one, `hl-agentd` can only clone public repositories. See [GitHub Tokens]({{< relref "/guides/github-tokens" >}}).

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

**`run` ignores the agent's `prompt` and `trigger`.** It starts the agent's `command` as it is. To start a run with the prompt, use [`hl-agentctl reconcile`]({{< relref "/reconcilers/how-reconcilers-work#sweep-now" >}}).

## Watch a run in Rex

Open a run's [Rex session]({{< relref "/learn/how-a-run-works#session" >}}), named after its label, to watch the agent or type into it. [Your First Agent]({{< relref "/getting-started/your-first-agent#connect-to-the-rex-server" >}}) shows how to connect.

Sessions stay open after the agent exits by default. End one when you don't need it any more:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  /usr/local/bin/rex kill fix-login
```

If several sessions have the same label, use the ID from the `SESSION` column of `hl-agentctl runs`.

While `hl-agentd` is waiting for the run, ending its session also stops the agent and removes its microVM. After the run has reached its `ttl`, remove the microVM too, with the `containerName` that [`GET /runs`]({{< relref "/reference/http-api" >}}) returns:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  podman rm --force --time 0 <containerName>
```

To close sessions automatically when the agent exits, set [`keepOpen: false`]({{< relref "/reference/configuration#agent" >}}). See [How a run works]({{< relref "/learn/how-a-run-works#session" >}}) for how `keepOpen` and `closeAfter` interact.
