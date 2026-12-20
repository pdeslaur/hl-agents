---
title: Run Transcripts
weight: 5
---

`hl-agentd` keeps the session transcript of each run after the run ends, failed or not. Read it when you want to know why a run failed, what it tried or where its tokens went. This is newer than v0.2.0.

## Find a run's transcript

Each run has its own folder on the host, which its [run record]({{< relref "/reference/http-api#run-record" >}}) names in `transcriptDir`:

```json
{
  "label": "issue-18",
  "agent": "issue-worker",
  "status": "failed",
  "transcriptDir": "/var/lib/hl-agents/state/transcripts/issue-worker/issue-18_20261220T101500Z-3f2a",
  "containerName": "hl-agents_issue-worker_issue-18_20261220T101500Z-3f2a"
}
```

The folders are grouped by agent. A retry of the same issue gets a folder of its own, because the name ends with the time the run started and a random suffix:

```text
/var/lib/hl-agents/state/transcripts/
└── issue-worker/
    ├── issue-18_20261220T101500Z-3f2a/
    └── issue-18_20261220T113000Z-91c0/
```

Read them as the fleet user:

```bash
sudo -u agents ls /var/lib/hl-agents/state/transcripts/issue-worker/issue-18_20261220T101500Z-3f2a
```

**A run that fails before its microVM starts has an empty folder.** That happens, for example, when the repository can't be cloned. The record's `error` says why.

**`hl-agentd` keeps run records in memory.** After a restart, `GET /runs` no longer lists the old runs, but their folders stay until they're deleted. Find them by agent, label and start time.

## Find a run's terminal logs

A run's terminal is in its Rex session, named after its label, while the session is open. See [Watch a run in Rex]({{< relref "/guides/dispatching-runs#watch-a-run-in-rex" >}}).

The run's container is named after the run, in `containerName`. With Podman's `journald` log driver, the terminal output is also in the fleet user's journal under that name:

```bash
sudo journalctl _UID=3000 CONTAINER_NAME=hl-agents_issue-worker_issue-18_20261220T101500Z-3f2a
```

## How long transcripts are kept

**Transcripts are deleted 90 days after their run started.** `hl-agentd` looks for old folders when it starts and every hour after that. It never deletes the folder of a run that's still going. Set `transcriptRetentionDays` on the fleet to change it:

```cue
modules: "fleet": fleet.#Fleet & {
	transcriptRetentionDays: 30
}
```

## Other agent images

By default, `hl-agentd` mounts the folder where the agent's `cli` writes its transcripts: `/root/.claude/projects` for Claude Code. If your agent writes them somewhere else, set `transcriptPath`:

```cue
agents: "other": {
	image:          "ghcr.io/example/agent-other:latest"
	transcriptPath: "/home/agent/.sessions"
}
```

The microVM can write to that path. Only what the agent writes there is kept, not the rest of the microVM or the clone at `/work`.

## What transcripts contain

> [!WARNING]
> A transcript can hold private code from the repository, and any secret that the agent read or printed, such as a token or the contents of the file you mount with `oauth`.

**Only the fleet user can read them.** `hl-agentd` creates `transcripts/`, each agent's folder and each run's folder with mode `0700`. It never writes their contents to the journal.

**A run only sees its own folder.** It can't read the transcripts of other runs, even of the same agent.

**What a run writes is untrusted.** The agent decides what's in its folder, so it can write anything there, including links and misleading text. `hl-agentd` doesn't follow links in it, and sets the folder back to `0700` when the run ends. Treat a transcript like any other output from the agent.
