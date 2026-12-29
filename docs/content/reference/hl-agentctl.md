---
title: hl-agentctl
weight: 6
---

`hl-agentctl` is the command line for `hl-agentd`. Use it on the host to list agents and runs, watch the runs of an issue, and start runs.

Run it as the fleet user, which owns the socket:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl agents
```

| Command | What it does |
|---|---|
| [`agents`](#agents) | List the agents |
| [`runs`](#runs) | List recent runs |
| [`watch <issue>`](#watch) | Show the runs of one issue, and keep the list up to date |
| [`run <agent>`](#run) | Start a run |
| [`reconcile <agent>`](#reconcile) | Look for work now, and start a run if there's some |

The other commands on this page leave out `sudo -u agents` and the path.

## Global option

```text
hl-agentctl [-sock PATH] <command>
```

| Option | Default | Description |
|---|---|---|
| `-sock PATH` | `HL_AGENTD_SOCK`, or `/var/lib/hl-agents/hl-agentd.sock` if it isn't set | The path to `hl-agentd`'s Unix socket |

**Put `-sock` before the command.** Options after the command belong to that command.

**You only need it if you changed the fleet's `home`.** The socket is always `<home>/hl-agentd.sock`.

`sudo` usually doesn't pass your environment on, so set `HL_AGENTD_SOCK` after it:

```bash
sudo -u agents env HL_AGENTD_SOCK=/srv/agents/hl-agentd.sock \
  /srv/agents/bin/hl-agentctl agents
```

## `agents`

List the agents, sorted by name. It has no options.

```bash
hl-agentctl agents
```

```text
AGENT   CLI     MODEL   QUOTA                     RUNNING  PAUSED        SCHEDULE  REPOS
claude  claude  -       2/10 per 24h              false    -             -         example/app
issues  claude  sonnet  2/3 per 1h, 5/10 per 24h  false    until 09:20Z  -         example/app,example/api

issues is paused until 2026-12-20T09:20:00Z, after 2 run(s) in a row failed before it started. Last: issue-16: mint github token: octo-sts 403
```

| Column | Value |
|---|---|
| `AGENT` | The agent's name |
| `CLI` | The `cli` of each of the agent's [CLIs]({{< relref "/reference/agent#cli" >}}), separated by commas |
| `MODEL` | The `model` of each of those CLIs, separated by commas, with `-` for one that uses its default |
| `QUOTA` | For each of the agent's [`rateLimits`]({{< relref "/learn/what-limits-a-run#rate-limits" >}}), the runs that count toward it, its `limit` and its `per`, or `-` without any |
| `RUNNING` | `true` if `hl-agentd` is waiting for a run of this agent |
| `PAUSED` | When the agent's [pause](#pauses) ends, in UTC, or `-`. A line after the table says why. |
| `SCHEDULE` | The agent's `schedule`, or `-` without one, as for an agent with a `reconciler` |
| `REPOS` | The agent's `repos`, separated by commas |

### Pauses

A run that fails before the agent starts [pauses]({{< relref "/learn/what-limits-a-run#pause" >}}) the agent. That happens when:

- `hl-agentd` can't mint a GitHub token, clone the repository or create the run's folders.
- Rex can't open the tab.
- Podman exits with `125`, `126` or `127`, such as for a missing `oauth` file.

**A pause lasts 10 minutes, and doubles with each failure in a row, up to 2 hours.** When it expires by itself, the failure count stays, so another failure in a row pauses for longer.

**It only holds back runs that `hl-agentd` starts on its own**, for a `schedule` or a `reconciler`. [`run`](#run) and [`reconcile`](#reconcile) ignore it, and other agents keep running.

**A run that starts clears the pause and the failure count.** So does restarting `hl-agentd`, because they aren't saved on disk.

## `runs`

List recent runs, newest first. It has no options.

```bash
hl-agentctl runs
```

```text
LABEL      AGENT   CLI     MODEL   REPO         STATUS     EXIT  SESSION                                       ERROR
issue-16   issues  claude  sonnet  example/app  running    0
fix-login  claude  claude  -       example/app  succeeded  0     session:01a29138-c2e8-75c9-8cd0-1ff9ca643bf1
```

| Column | Value |
|---|---|
| `LABEL` | The name of the run |
| `AGENT` | The agent's name |
| `CLI` | The `cli` that the run uses, or `-` if the run started before `hl-agentd` recorded it |
| `MODEL` | The `model` of that CLI when the run started, or `-` when it had none. |
| `REPO` | The repository, or `-` |
| `STATUS` | `running`, `succeeded` or `failed` |
| `EXIT` | The exit code. It's `0` while the run is going. |
| `SESSION` | The ID of the run's [Rex session]({{< relref "/learn/how-a-run-works#session" >}}), which runs for the same issue or pull request share. It's empty until the run's tab is open. |
| `ERROR` | Why `hl-agentd` couldn't complete the run. It's empty when the agent itself exits with an error. |

**The list has the last 100 runs, since `hl-agentd` started.** Restarting `hl-agentd` clears it, except for the runs it [picks up]({{< relref "/reference/agent#after-a-restart" >}}).

## `watch`

Show the runs that reconcilers started for an issue and its pull request, oldest first. The list updates every 2 seconds, until you press Ctrl+C. It has no options.

```bash
hl-agentctl watch "example/app #118"
```

```text
example/app #118  Imports skip the last row
https://github.com/example/app/issues/118
Pull request  #156

AGENT     WORK     STARTED  TOOK   RESULT
triage    #118     16:30    3m02s  succeeded
worker    #118     16:44    3m27s  succeeded
pr-fixer  PR #156  16:58    1m10s  running
```

**Put the issue in quotes.** Without them, your shell reads `#` as the start of a comment. For a pull request that doesn't come from an issue's branch, use `"example/app PR #156"`, and for path audits, `"example/app audits"`.

| Column | Value |
|---|---|
| `AGENT` | The agent's name |
| `WORK` | What the run worked on: an issue, such as `#118`, a pull request, such as `PR #156`, or the folder of a path audit, `.` for the whole repository. It's `-` if `hl-agentd` didn't record it. |
| `STARTED` | When the run started, in the host's time zone, with the date if it wasn't today |
| `TOOK` | How long the run took, or has taken so far. It's `-` when a restart interrupted the run. |
| `RESULT` | `running`, `succeeded` or `failed`, with the reason |

**A pull request shows up when the run that opened it ends.** `hl-agentd` looks it up by the issue's branch, with the agent's [`stsIdentity`]({{< relref "/reference/agent#agent" >}}). Without one, the pull request shows up when an agent works on it.

**The list has the last 100 runs.** Over that, the oldest finished runs are dropped. A run in progress is always listed.

**The list is kept when `hl-agentd` restarts.** A run that it can't [pick up]({{< relref "/reference/agent#after-a-restart" >}}) becomes `failed`. While `hl-agentd` is down, `watch` keeps the last list on screen and tries again. The list is deleted when `hl-agentd` [closes the session]({{< relref "/reference/agent#when-a-shared-session-closes" >}}) of finished work.

**Runs that you start by hand aren't listed.** Use [`runs`](#runs) for those. For each run's transcript folder, see [`GET /groups/{key}`]({{< relref "/reference/http-api#get-groupskey" >}}).

## `run`

Start a run, wait for it to finish and print its [record]({{< relref "/reference/http-api#run-record" >}}) as JSON.

```text
hl-agentctl run <agent> [-repo owner/name] [-label name] [-async] [-- command...]
```

```bash
hl-agentctl run claude -repo example/app -label fix-login -async
```

| Option | Default | Description |
|---|---|---|
| `-repo owner/name` | The agent's repository if it has exactly one, or none | The repository to clone. It must be in the agent's `repos`. |
| `-label name` | `<agent>-<Unix timestamp>` | The name of the run, its Rex session and its branch, `agent/<label>` |
| `-async` | `false` | Print the record and return once the run is accepted |
| `-- command...` | The `command` of the CLI that the run uses | The command to run instead, always with the first entry of the agent's `clis`. That entry's `model` still applies, so if it has one, the command can't have `--model`. |

**Put the options after the agent's name, and the command last.**

**`run` ignores the agent's `reconciler` and `prompt`.** Use [`reconcile`](#reconcile) to start a run with them.

**Interrupting the command doesn't stop the agent.** See [Stop a stuck agent]({{< relref "/guides/fix-problems/stop-a-stuck-agent#what-else-to-watch-for" >}}).

See [How a run works]({{< relref "/learn/how-a-run-works" >}}) for labels, branches and sessions, and [Start a run by hand]({{< relref "/guides/give-agents-work/start-a-run-by-hand" >}}) for an example and how to choose a repository.

## `reconcile`

Start a run on the agent's next work, without waiting for its `schedule`, a poll or a pause.

```text
hl-agentctl reconcile <agent> [-async]
```

```bash
hl-agentctl reconcile issues -async
```

| Option | Default | Description |
|---|---|---|
| `-async` | `false` | Print the record and return once a run is accepted |

**With a `reconciler`, it looks for work first.** It starts a run if there's some, and prints `no actionable work` if not. See [Sweep now]({{< relref "/reconcilers/how-reconcilers-work#sweep-now" >}}).

**Without a `reconciler`, it starts a run right away.** The run uses the agent's `prompt`, if it has one.

**It doesn't start a run while the agent is already running.** It prints `no actionable work` then too.

**It runs while the agent is paused.** That way you can test a fix to the setup right away. See [Pause]({{< relref "/learn/what-limits-a-run#pause" >}}).

## Exit codes

| Code | Meaning |
|---|---|
| `0` | `hl-agentd` accepted the request. For `reconcile`, that includes finding no work. |
| `1` | The request failed, for example because the agent doesn't exist, it reached one of its `rateLimits`, every plan it can use is over its `usageLimit`, or `hl-agentd` isn't running. A missing agent name or issue, or a wrong option after the command also exits with `1`. |
| `2` | The command is missing or unknown, or a global option is wrong |

**A run that fails still exits with `0`.** Read `status` in the output.
