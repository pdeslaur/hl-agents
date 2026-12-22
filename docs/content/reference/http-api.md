---
title: HTTP API
weight: 3
---

`hl-agentd` serves an HTTP API on a Unix socket on the host. `hl-agentctl` uses it, and you can too when you want to start runs from your own scripts.

```bash
sudo -u agents curl --unix-socket /var/lib/hl-agents/hl-agentd.sock \
  http://localhost/healthz
```

| Endpoint | What it does |
|---|---|
| [`GET /healthz`](#get-healthz) | Check that `hl-agentd` is up |
| [`GET /agents`](#get-agents) | List the agents |
| [`GET /runs`](#get-runs) | List recent runs |
| [`POST /runs`](#post-runs) | Start a run |
| [`POST /reconcile`](#post-reconcile) | Look for work now, and start a run if there's some |

**The socket is `<home>/hl-agentd.sock`.** With the fleet's default `home`, that's `/var/lib/hl-agents/hl-agentd.sock`. The host name in the URL doesn't matter.

**There's no authentication.** Access depends on the socket's directory, which only the fleet user and root can open. Anyone who can open the socket can start runs.

**Requests and responses are JSON, except errors and `GET /healthz`.** Those are plain text. Unknown fields in a request are ignored, so check your spelling.

## `GET /healthz`

Check that `hl-agentd` is up. It doesn't check Rex, Podman or the proxy.

```bash
sudo -u agents curl --unix-socket /var/lib/hl-agents/hl-agentd.sock \
  http://localhost/healthz
```

```text
ok
```

| Status | Meaning |
|---|---|
| `200` | `hl-agentd` is up |

## `GET /agents`

List the agents. The response is an object with an entry for each agent, by name.

```bash
sudo -u agents curl --unix-socket /var/lib/hl-agents/hl-agentd.sock \
  http://localhost/agents
```

```json
{
  "claude": {
    "image": "ghcr.io/example/agent-claude:latest",
    "command": ["claude"],
    "repos": ["example/app"],
    "ttl": "30m",
    "dailyCap": 10,
    "keepOpen": true,
    "usedToday": 2,
    "running": false
  }
}
```

| Field | Type | Description |
|---|---|---|
| `image`, `command`, `repos`, `ttl`, `dailyCap`, `keepOpen` | As in [`#Agent`]({{< relref "/reference/configuration#agent" >}}) | The agent's settings |
| `cli` | string | The agent's `cli`. |
| `model`, `dailyAttempts`, `usageLimit`, `oauth`, `stsIdentity`, `questionIdentity`, `allowHosts`, `schedule`, `trigger`, `prompt` | As in [`#Agent`]({{< relref "/reference/configuration#agent" >}}) | The agent's optional settings. Those that aren't set are left out. |
| `usedToday` | int | The runs started this UTC day |
| `running` | bool | Whether `hl-agentd` is waiting for a run of this agent |
| `paused` | object | Set while the agent is [paused]({{< relref "/guides/schedules-and-quotas#runs-that-fail-before-the-agent-starts" >}}), left out otherwise: `until`, when the pause ends; `reason`, the last run's label and error; `failures`, the runs in a row that failed before the agent started. |

| Status | Meaning |
|---|---|
| `200` | The list of agents |

## `GET /runs`

List recent runs, newest first. The response is an array of [run records](#run-record), or `[]` if there are none.

```bash
sudo -u agents curl --unix-socket /var/lib/hl-agents/hl-agentd.sock \
  http://localhost/runs
```

```json
[
  {
    "label": "fix-login",
    "agent": "claude",
    "repo": "example/app",
    "status": "succeeded",
    "sessionId": "session:01a29138-c2e8-75c9-8cd0-1ff9ca643bf1",
    "blockId": "block:01a29138-c2e8-75c9-8cd0-2a0be1d7c5f4",
    "exitCode": 0,
    "startedAt": "2026-12-20T04:44:40.912435983Z",
    "finishedAt": "2026-12-20T04:52:07.927572724Z",
    "transcriptDir": "/var/lib/hl-agents/state/transcripts/claude/fix-login_20261220T044440Z-3f2a",
    "containerName": "hl-agents_claude_fix-login_20261220T044440Z-3f2a"
  }
]
```

**The list has the last 100 runs, since `hl-agentd` started.** Restarting `hl-agentd` clears it.

| Status | Meaning |
|---|---|
| `200` | The list of runs |

### Run record

| Field | Type | Description |
|---|---|---|
| `label` | string | The name of the run and its Rex session |
| `agent` | string | The agent's name |
| `repo` | string | The repository. Left out if the run has none. |
| `status` | string | `running`, `succeeded` or `failed` |
| `sessionId` | string | The Rex session's ID. Left out until the session is open. |
| `blockId` | string | The ID of the agent's terminal in that session. Left out like `sessionId`. |
| `exitCode` | int | The exit code. It's `0` while the run is going. |
| `error` | string | Why `hl-agentd` couldn't complete the run. Left out otherwise, even if the agent itself exits with an error. |
| `startedAt` | string, a UTC time | When `hl-agentd` accepted the run |
| `model` | string | The agent's `model` when the run started. Left out if it had none. |
| `finishedAt` | string, a UTC time | When the run ended. Left out while it's going. |
| `transcriptDir` | string | The host folder that keeps the run's [transcripts]({{< relref "/guides/transcripts" >}}). |
| `containerName` | string | The name of the run's container, which its [terminal logs]({{< relref "/guides/transcripts#find-a-runs-terminal-logs" >}}) are tagged with in the journal. |

**Use `status`, not `exitCode`, to tell whether a run worked.** If the Rex session can't start, the run is `failed` but its `exitCode` is `0`.

## `POST /runs`

Start a run. By default, the response comes when the run is finished.

```bash
sudo -u agents curl --unix-socket /var/lib/hl-agents/hl-agentd.sock \
  http://localhost/runs \
  -d '{"agent": "claude", "repo": "example/app", "label": "fix-login", "async": true}'
```

```json
{
  "label": "fix-login",
  "agent": "claude",
  "repo": "example/app",
  "status": "running",
  "exitCode": 0,
  "startedAt": "2026-12-20T04:44:40.912435983Z"
}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `agent` | string | *required* | The agent's name |
| `repo` | string | The agent's repository if it has exactly one, or none | The repository to clone, as `owner/name`. It must be in the agent's `repos`. |
| `label` | string | `<agent>-<Unix timestamp>` | The name of the run, its Rex session and its branch, `agent/<label>` |
| `command` | list of strings | The agent's `command` | The command to run instead |
| `async` | bool | `false` | Respond once the run is accepted, instead of when it finishes |
| `interactive` | bool | `false` | Start an [interactive run](#interactive-runs) |
| `resume` | string | None | The label of the interactive run to [resume](#interactive-runs) |
| `workDir` | string, an absolute path | None | A directory on the host to mount at `/work`, instead of a clone. `hl-agentctl` has no option for it. |

The response is a [run record](#run-record).

**With `workDir`, the agent changes your directory directly.** `hl-agentd` doesn't clone the repository or create a branch, and doesn't delete the directory afterwards. The fleet user must have access to it. `hl-agentd` doesn't restrict the path, and on a host with SELinux, Podman relabels the directory.

**Closing the connection doesn't stop the agent.** Without `async`, it marks the run as failed and deletes its clone, but the microVM keeps running.

| Status | Meaning |
|---|---|
| `200` | The run is finished. It can have failed, so read `status`. |
| `202` | The run is accepted, with `async` |
| `400` | The body isn't valid JSON, the agent can't use this `repo`, or the label belongs to an interactive run |
| `404` | The agent doesn't exist |
| `429` | The agent reached its `dailyCap`, or its plan is over its `usageLimit` |
| `500` | `hl-agentd` couldn't save the agent's quota |

**With `202`, the run can still fail before the agent starts.** Minting a token and cloning the repository come after the response. Look for the run in [`GET /runs`](#get-runs).

### Interactive runs

An interactive run is a session for you to work in. It ends when you exit the agent, and you can resume it later.

```bash
sudo -u agents curl --unix-socket /var/lib/hl-agents/hl-agentd.sock \
  http://localhost/runs \
  -d '{"agent": "claude", "repo": "app", "label": "fix-login", "interactive": true}'
```

**The response comes once the Rex session is open.** Read `status`: it's `failed` if the session couldn't start, and `error` says why.

**The clone is kept when the run ends.** `{"agent": "claude", "resume": "fix-login"}` starts a new microVM with the same files and conversation, and a new GitHub token. If the session is still open, the response is its record and nothing starts.

**A session is deleted 7 days after you last used it**, with its clone. Its [transcripts]({{< relref "/guides/transcripts" >}}) are kept as long as any other run's.

**`closeAfter` and `keepOpen` don't apply.** An interactive run still ends at the agent's `ttl`, and counts towards its `dailyCap` each time it starts.

| Field | With `interactive` |
|---|---|
| `repo` | Can leave out the owner. Required if the agent has several repositories. |
| `label` | Can only have letters, digits, `.`, `_` and `-`. Not with `resume`. |
| `command`, `workDir`, `async` | `command` and `workDir` are refused, and `async` is ignored |

**The agent has to run Claude Code without `-p`.** Other agents are refused with `400`.

## `POST /reconcile`

Do what the agent's `schedule` does, without waiting for the next interval. With a `trigger`, `hl-agentd` looks for work first. Without one, it starts a run right away, with the agent's `prompt` if it has one.

```bash
sudo -u agents curl -i --unix-socket /var/lib/hl-agents/hl-agentd.sock \
  http://localhost/reconcile \
  -d '{"agent": "issues", "async": true}'
```

```text
HTTP/1.1 202 Accepted
Content-Type: application/json

{"label":"issue-16","agent":"issues","repo":"example/app","status":"running","exitCode":0,"startedAt":"2026-12-20T04:44:40.912435983Z"}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `agent` | string | *required* | The agent's name |
| `async` | bool | `false` | Respond once a run is accepted, instead of when it finishes. `hl-agentd` still looks for work before it responds. |

The response is a [run record](#run-record), or empty with `204`.

| Status | Meaning |
|---|---|
| `200` | The run is finished. It can have failed, so read `status`. |
| `202` | A run is accepted, with `async` |
| `204` | No run started. There's no work, the agent is already running, or `hl-agentd` [couldn't look for work]({{< relref "/guides/github-issues#sweep-now" >}}). |
| `400` | The body isn't valid JSON |
| `404` | The agent doesn't exist |
| `429` | There's work, but the agent reached its `dailyCap`, or its plan is over its `usageLimit` |
| `500` | `hl-agentd` couldn't fill in the `prompt` or save the agent's quota |

## Errors

An error response has the reason as plain text:

```text
daily quota exceeded: agent "claude" reached dailyCap 10
```

A path that doesn't exist returns `404`, and a method that an endpoint doesn't support returns `405`.
