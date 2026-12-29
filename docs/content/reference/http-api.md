---
title: HTTP API
weight: 7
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
| [`GET /groups/{key}`](#get-groupskey) | List the runs of one issue |
| [`POST /runs`](#post-runs) | Start a run |
| [`POST /interactive`](#post-interactive) | Start or resume a session to work in |
| [`POST /reconcile`](#post-reconcile) | Look for work now, and start a run if there's some |
| [`POST /events`](#post-events) | Report a change on GitHub, on a socket of its own |

**The socket is `<home>/hl-agentd.sock`.** With the fleet's default `home`, that's `/var/lib/hl-agents/hl-agentd.sock`. The host name in the URL doesn't matter.

**Events have a socket of their own.** It only serves [`POST /events`](#post-events), which the main socket doesn't have.

**There's no authentication.** Access to the main socket depends on the socket's directory, which only the fleet user and root can open. Anyone who can open the socket can start runs.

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
    "clis": [
      {
        "image": "ghcr.io/example/agent-claude:latest",
        "cli": "claude",
        "command": ["claude"]
      }
    ],
    "repos": ["example/app"],
    "ttl": "30m",
    "rateLimits": [{"limit": 10, "per": "24h"}],
    "keepOpen": "2m",
    "rateLimitUse": [{"limit": 10, "per": "24h", "used": 2}],
    "running": false
  }
}
```

| Field | Type | Description |
|---|---|---|
| `clis` | list of objects | The agent's CLIs, in order of preference, with the fields of [`#CLI`]({{< relref "/reference/agent#cli" >}}). Those that aren't set are left out. |
| `repos`, `ttl`, `rateLimits`, `keepOpen` | As in [`#Agent`]({{< relref "/reference/agent#agent" >}}) | The agent's settings |
| `memory`, `dailyAttempts`, `stsIdentity`, `questionIdentity`, `allowHosts`, `schedule`, `reconciler`, `prompt` | As in [`#Agent`]({{< relref "/reference/agent#agent" >}}) | The agent's optional settings. Those that aren't set are left out. |
| `rateLimitUse` | list of objects | The use of each of the `rateLimits`, in the same order: its `limit` and `per`, and `used`, the runs that count toward it |
| `running` | bool | Whether `hl-agentd` is waiting for a run of this agent |
| `paused` | object | Set while the agent is [paused]({{< relref "/learn/what-limits-a-run#pause" >}}), left out otherwise: `until`, when the pause ends; `reason`, the last run's label and error; `failures`, the runs in a row that failed before the agent started. |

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
    "cli": "claude",
    "transcriptDir": "/var/lib/hl-agents/state/transcripts/claude/fix-login_20261220T044440Z-3f2a",
    "containerName": "hl-agents_claude_fix-login_20261220T044440Z-3f2a"
  }
]
```

**The list has the last 100 runs, since `hl-agentd` started.** Restarting `hl-agentd` clears it, except for the runs it [picks up]({{< relref "/reference/agent#after-a-restart" >}}).

| Status | Meaning |
|---|---|
| `200` | The list of runs |

### Run record

| Field | Type | Description |
|---|---|---|
| `label` | string | The name of the run |
| `agent` | string | The agent's name |
| `repo` | string | The repository. Left out if the run has none. |
| `work` | string | What a reconciler started the run for: an issue, such as `#118`, a pull request, such as `PR #156`, or the folder of a path audit, `.` for the whole repository. Control characters are removed, and it's cut at 200 bytes. Left out for other runs, and if the run started before `hl-agentd` recorded it. |
| `status` | string | `running`, `succeeded` or `failed` |
| `sessionId` | string | The ID of the run's [Rex session]({{< relref "/learn/how-a-run-works#session" >}}), which runs for the same issue or pull request share. Left out until the run's tab is open. |
| `windowId` | string | The ID of the run's tab in that session. Left out until the tab is open, and when the run has the session to itself. |
| `blockId` | string | The ID of the agent's terminal in that session. Left out like `sessionId`. |
| `exitCode` | int | The exit code. It's `0` while the run is going. |
| `error` | string | Why `hl-agentd` couldn't complete the run. Left out otherwise, even if the agent itself exits with an error. |
| `startedAt` | string, a UTC time | When `hl-agentd` accepted the run |
| `cli` | string | The `cli` of the entry in the agent's [`clis`]({{< relref "/reference/agent#agent" >}}) that the run uses. Left out if the run started before `hl-agentd` recorded it. |
| `model` | string | The `model` of that entry when the run started. Left out if it had none. |
| `finishedAt` | string, a UTC time | When the run ended. Left out while it's going, and for a run that a restart interrupted. |
| `transcriptDir` | string | The host folder that keeps the run's [transcripts]({{< relref "/guides/fix-problems/read-a-past-run" >}}). |
| `containerName` | string | The name of the run's container, which its [terminal logs]({{< relref "/guides/fix-problems/read-a-past-run#find-a-runs-terminal-logs" >}}) are tagged with in the journal. |

**Use `status`, not `exitCode`, to tell whether a run worked.** If the Rex session can't start, the run is `failed` but its `exitCode` is `0`.

## `GET /groups/{key}`

List the runs that reconcilers started for an issue and its pull request. `key` is `example/app #118`, `example/app PR #156` for a pull request that doesn't come from an issue's branch, or `example/app audits`. Escape it in the URL:

```bash
sudo -u agents curl --unix-socket /var/lib/hl-agents/hl-agentd.sock \
  http://localhost/groups/example%2Fapp%20%23118
```

```json
{
  "key": "example/app #118",
  "title": "Imports skip the last row",
  "url": "https://github.com/example/app/issues/118",
  "pullRequest": 156,
  "runs": [
    {
      "label": "issue-118",
      "agent": "worker",
      "repo": "example/app",
      "work": "#118",
      "status": "running",
      "exitCode": 0,
      "startedAt": "2026-12-20T04:44:40.912435983Z",
      "cli": "claude"
    }
  ]
}
```

| Field | Type | Description |
|---|---|---|
| `key` | string | The key from the URL |
| `title` | string | The title of the issue, or of the pull request when no run worked on the issue. Anyone who can open an issue can choose it, so clean it before you print it. Left out if there's none. |
| `url` | string | The link to that issue or pull request. Left out if there's none. |
| `pullRequest` | int | The number of the pull request. Left out while [none is known]({{< relref "/reference/hl-agentctl#watch" >}}). |
| `runs` | list of objects | The [run records](#run-record), oldest first, or `[]` if there are none |

**The list has the last 100 runs.** Over that, the oldest finished runs are dropped. A run in progress is always listed.

**The list is kept on disk, in `<home>/state/groups/`.** Restarting `hl-agentd` doesn't clear it. It's deleted when `hl-agentd` [closes the session]({{< relref "/reference/agent#when-a-shared-session-closes" >}}) of finished work.

| Status | Meaning |
|---|---|
| `200` | The runs. An issue that no agent worked on, or whose list was deleted, has an empty list. |
| `500` | `hl-agentd` couldn't read the saved list |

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
  "startedAt": "2026-12-20T04:44:40.912435983Z",
  "cli": "claude"
}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `agent` | string | *required* | The agent's name |
| `repo` | string | The agent's repository if it has exactly one, or none | The repository to clone, as `owner/name`. It must be in the agent's `repos`. |
| `label` | string | `<agent>-<Unix timestamp>` | The name of the run, its Rex session and its branch, `agent/<label>` |
| `command` | list of strings | The `command` of the CLI that the run uses | The command to run instead, always with the first entry of the agent's `clis` |
| `async` | bool | `false` | Respond once the run is accepted, instead of when it finishes |
| `workDir` | string, an absolute path | None | A directory on the host to mount at `/work`, instead of a clone. `hl-agentctl` has no option for it. |

The response is a [run record](#run-record).

**With `workDir`, the agent changes your directory directly.** `hl-agentd` doesn't clone the repository or create a branch, and doesn't delete the directory afterwards. The fleet user must have access to it. `hl-agentd` doesn't restrict the path, and on a host with SELinux, Podman relabels the directory.

**Closing the connection doesn't stop the agent.** Without `async`, it marks the run as failed and deletes its clone, but the microVM keeps running until the agent exits or the run reaches its `ttl`.

| Status | Meaning |
|---|---|
| `200` | The run is finished. It can have failed, so read `status`. |
| `202` | The run is accepted, with `async` |
| `400` | The body isn't valid JSON, the agent can't use this `repo`, one of its settings is invalid, or the label belongs to an interactive run |
| `404` | The agent doesn't exist |
| `429` | The agent reached one of its `rateLimits`, or every plan it can use is over its `usageLimit` |
| `500` | `hl-agentd` couldn't save the agent's quota |

**With `202`, the run can still fail before the agent starts.** Minting a token and cloning the repository come after the response. Look for the run in [`GET /runs`](#get-runs).

## `POST /interactive`

Start or resume an interactive run: a session for you to work in. It ends when you exit the agent, and you can resume it later.

```bash
sudo -u agents curl --unix-socket /var/lib/hl-agents/hl-agentd.sock \
  http://localhost/interactive \
  -d '{"agent": "claude", "repo": "app", "label": "fix-login"}'
```

| Field | Type | Default | Description |
|---|---|---|---|
| `agent` | string | *required* | The agent's name. It has to run Claude Code or `agy`, without `-p`. |
| `repo` | string | The agent's repository if it has exactly one | The repository to clone, with or without its owner. Required if the agent has several. |
| `label` | string | `<agent>-<Unix timestamp>` | The name of the session and its branch, `agent/<label>`. It can only have letters, digits, `.`, `_` and `-`. |
| `resume` | string | None | The label of the session to resume, instead of `repo` and `label`. It goes on with the `cli` it started with. |

The response is a [run record](#run-record), once the Rex session is open.

**The clone is kept when the run ends.** Resuming starts a new microVM with the same files and conversation, and a new GitHub token. If the session is still open, the response is its record and nothing starts.

**A session is deleted 7 days after you last used it**, with its clone. Its [transcripts]({{< relref "/guides/fix-problems/read-a-past-run" >}}) are kept as long as any other run's.

**`agy` resumes from a folder of its own.** `hl-agentd` keeps `/root/.gemini/antigravity-cli/conversations` in `/var/lib/hl-agents/state/conversations/`, and deletes it with the session. Claude Code resumes from its transcripts.

**`keepOpen` doesn't apply.** An interactive run still ends at the agent's `ttl`, and counts towards its `rateLimits` each time it starts.

| Status | Meaning |
|---|---|
| `200` | The session is open, or couldn't start. Read `status`: `failed` comes with an `error`. |
| `400` | The body isn't valid JSON, one of the agent's settings is invalid, or it can't start or resume this session |
| `404` | The agent doesn't exist |
| `429` | The agent reached one of its `rateLimits`, or every plan it can use is over its `usageLimit` |
| `500` | `hl-agentd` couldn't read its saved session, ask Rex about it, or save the agent's quota |

## `POST /reconcile`

Start a run on the agent's next work, without waiting for its `schedule`, a poll or a pause. With a `reconciler`, `hl-agentd` looks for work first. Without one, it starts a run right away, with the agent's `prompt` if it has one.

```bash
sudo -u agents curl -i --unix-socket /var/lib/hl-agents/hl-agentd.sock \
  http://localhost/reconcile \
  -d '{"agent": "issues", "async": true}'
```

```text
HTTP/1.1 202 Accepted
Content-Type: application/json

{"label":"issue-16","agent":"issues","repo":"example/app","work":"#16","status":"running","exitCode":0,"startedAt":"2026-12-20T04:44:40.912435983Z","cli":"claude"}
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
| `204` | No run started. There's no work, the agent is already running, or `hl-agentd` [couldn't read one of the repositories]({{< relref "/reconcilers/how-reconcilers-work#sweep-now" >}}) while another succeeded. |
| `400` | The body isn't valid JSON, or there's work, but one of the agent's settings is invalid |
| `404` | The agent doesn't exist |
| `429` | There's work, but the agent reached one of its `rateLimits`, or every plan it can use is over its `usageLimit` |
| `500` | `hl-agentd` couldn't fill in the `prompt` or save the agent's quota |

## `POST /events`

Report that something changed in a repository, so that `hl-agentd` looks at it without waiting for the next poll. The request is a [CloudEvent](https://cloudevents.io) 1.0 in HTTP binary mode: attributes in headers, data in the body.

```bash
curl -i --unix-socket /var/lib/hl-agents-events/events.sock \
  http://localhost/events \
  -H 'ce-specversion: 1.0' \
  -H 'ce-type: github.issues' \
  -H 'ce-source: https://github.com' \
  -H 'ce-subject: example/app' \
  -H 'ce-id: 0b1f6a52-6a5c-4d0e-9a55-5f3f0f0d8c11' \
  -H 'Content-Type: application/json' \
  -d '{"action": "opened", "number": 42}'
```

```text
HTTP/1.1 202 Accepted
```

**The event socket is off by default.** Turn it on with the fleet's [`events`]({{< relref "/reference/fleet#events" >}}), which sets the `EVENTS_SOCK` environment variable of `hl-agentd` to the socket's path. Any user who can enter the socket's folder can send events, so its permissions are the lock.

| Header | Description |
|---|---|
| `ce-specversion` | Always `1.0` |
| `ce-type` | One of the types below. Others are accepted and ignored. |
| `ce-source` | Where the event comes from. Required, but not used. |
| `ce-subject` | The repository, as `owner/name`. Events about one that no agent watches are ignored. |
| `ce-id` | The ID of the event. Required, but not used. |

| `ce-type` | What `hl-agentd` does | Required fields |
|---|---|---|
| `github.issues` | Queues the issue | `number` |
| `github.pull_request`, `github.pull_request_review` | Queues the pull request | `number` |
| `github.issue_comment` | Looks for an [answer]({{< relref "/reconcilers/questions-and-answers#answer-a-question" >}}) if an agent has an open question on the issue. If the comment is on a pull request, queues that. | `number` |
| `github.check_run`, `github.check_suite` | Queues the open pull requests whose latest commit is `sha`, once the check is completed | `action`, `sha` |
| `github.push` | Polls the repository if `ref` is its default branch | `ref` |

| Field | Type | Description |
|---|---|---|
| `number` | int | The number of the issue or pull request |
| `action` | string | What happened, such as `opened`. Only used for checks: any other than `completed` is ignored. |
| `sha` | string, up to 512 bytes | The commit that was checked. Not used for a push. |
| `ref` | string, up to 512 bytes | The full name of what was pushed, such as `refs/heads/main` |

**An event is only a hint.** `hl-agentd` reads what it names from GitHub with the [`observerIdentity`]({{< relref "/reference/fleet#githubsource" >}}), and queues it for each agent whose `reconciler` wants it. It reads answers with the agent's `questionIdentity`, and [checks who wrote them]({{< relref "/reference/guest-files-and-variables#how-answers-are-read" >}}). The agents' [limits]({{< relref "/learn/what-limits-a-run" >}}) apply as to polled work.

**A push doesn't change the order of the queue.** What it finds goes behind work from other events, as [polled work]({{< relref "/reconcilers/how-reconcilers-work#how-the-loop-runs" >}}) does.

**Events about the same thing are merged.** `hl-agentd` reads an item, a commit or a branch at most once per 30 seconds, or per `pollInterval` if that's shorter. A later event waits until then. While an agent is idle, the same limit applies to its checks for answers.

**Accepted events aren't saved.** If `hl-agentd` stops or can't read GitHub, the next poll finds the work.

| Status | Meaning |
|---|---|
| `202` | The event is accepted. `hl-agentd` hasn't read GitHub yet. |
| `400` | A header or a required field is missing or invalid, or the body isn't valid JSON |
| `413` | The body is larger than 64 KiB |
| `503` | `hl-agentd` is starting, has no `observerIdentity`, or has too many events waiting |

## Errors

An error response has the reason as plain text:

```text
rate limit reached: agent "claude" can start its next run at 2026-12-20T09:20:00Z
```

A path that doesn't exist returns `404`, and a method that an endpoint doesn't support returns `405`.
