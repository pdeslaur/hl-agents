---
title: Finished Runs
weight: 7
---

An interactive Claude Code session doesn't exit when its work is done. `hl-agentd` closes it for you, once the agent has been finished for a short wait, so the agent's next run doesn't wait for its `ttl`. Newer than v0.2.0.

```text
starts ──► pull request open ──► finished for 2 minutes ──► session closes ──► next run
```

**It's on by default.** An agent that runs Claude Code without `-p` is closed 2 minutes after it finishes, and the run is recorded as `succeeded`. Set `closeAfter` to wait longer or shorter:

```cue
agents: "claude": {
	image:      "ghcr.io/example/agent-claude:latest"
	command:    ["claude"]
	repos:      ["example/app"]
	closeAfter: "5m"
}
```

| Field | Default | What it sets |
|---|---|---|
| `closeAfter` | `"2m"` | How long the agent stays finished before its session closes, a Go duration or `"off"` |

**`hl check` doesn't validate `closeAfter`.** With an invalid duration, `hl-agentd` uses 2 minutes.

## When a run is finished

**Finished means Claude Code ended its turn with nothing left going.** A background task that it started, such as a test run, keeps the run going until the task ends and Claude Code ends its turn again.

**Activity restarts the wait.** A run starts working again when it gets a prompt or uses a tool. To keep a finished run open, send it a prompt before `closeAfter` ends.

**Being attached doesn't keep a session open.** The Rex app attaches to every session on a server, so `hl-agentd` can't tell whether you're looking at one. Text you've typed but not sent is lost when the session closes.

**A run that asked a question closes at once.** Once its [question]({{< relref "/guides/questions" >}}) is posted, `hl-agentd` closes the session without waiting for `closeAfter`.

**A run that never says it's finished isn't closed.** That includes a Claude Code version too old to report its background tasks to its `Stop` hook. Such a run waits for its [`ttl`]({{< relref "/guides/schedules-and-quotas#time-limit" >}}).

## What closing removes

**Closing a session deletes the clone.** Work the agent didn't push is lost, so make your prompt push before it ends. The [transcripts]({{< relref "/guides/transcripts" >}}) are kept.

**The session closes whatever `keepOpen` says.** Its terminal output goes with it. See [Watch a run in Rex]({{< relref "/guides/dispatching-runs#watch-a-run-in-rex" >}}).

## Keep finished sessions open

**Set `closeAfter: "off"` to keep them open.** The run then goes on until the agent exits or reaches its `ttl`, as before:

```cue
agents: "claude": {
	image:      "ghcr.io/example/agent-claude:latest"
	command:    ["claude"]
	repos:      ["example/app"]
	closeAfter: "off"
}
```

## How it works

**Closing needs the fleet's state directory.** Each run gets a folder there, mounted at `/run/hl-agents/finish`, that only its own microVM can write to. Claude Code reports that it's finished through hooks that `hl-agentd` adds to the `--settings` argument.

**It isn't a security boundary.** The report comes from the microVM, so an agent can say it's finished early or never. Either way, it can only end its own run.
