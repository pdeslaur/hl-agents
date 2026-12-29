---
title: Read a past run
weight: 3
aliases:
  - /guides/read-a-past-run/
  - /guides/transcripts/
---

Inspect a finished or failed run's status, session transcript and terminal logs to see what the agent did and why it failed. This guide assumes [How a run works]({{< relref "/learn/how-a-run-works" >}}).

Check the run's status and error in [`hl-agentctl runs`]({{< relref "/reference/hl-agentctl#runs" >}}), or fetch its [run record]({{< relref "/reference/http-api#run-record" >}}) from [`GET /runs`]({{< relref "/reference/http-api#get-runs" >}}) for `transcriptDir` and `containerName`:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl runs
sudo -u agents curl --unix-socket /var/lib/hl-agents/hl-agentd.sock http://localhost/runs
```

```json
{
  "label": "issue-18",
  "agent": "issue-worker",
  "status": "failed",
  "transcriptDir": "/var/lib/hl-agents/state/transcripts/issue-worker/issue-18_20261220T101500Z-3f2a",
  "containerName": "hl-agents_issue-worker_issue-18_20261220T101500Z-3f2a"
}
```

## Find a run's transcript

Each run gets its own host folder under `/var/lib/hl-agents/state/transcripts/<agent>/`, ending with its UTC start time and a random suffix so retries never overwrite each other:

```bash
sudo -u agents ls /var/lib/hl-agents/state/transcripts/issue-worker/issue-18_20261220T101500Z-3f2a
```

**A run that fails before its microVM starts has an empty folder.** Read `error` in the run record (or `ERROR` in `hl-agentctl runs`) to see why, such as a failed clone or [token minting error]({{< relref "/guides/configure-agents/let-an-agent-push#if-minting-fails" >}}).

**`hl-agentd` keeps run records in memory.** After a restart, `GET /runs` no longer lists runs that had ended, but their transcript folders stay on disk; find them by agent, label and start time. The last 100 runs that reconcilers started in a repository stay in [`GET /groups/{key}`]({{< relref "/reference/http-api#get-groupskey" >}}) until the repository's session [closes by itself]({{< relref "/reference/agent#when-a-shared-session-closes" >}}).

**Only what the agent writes to `transcriptPath` is kept.** By default, `hl-agentd` mounts `/root/.claude/projects` for Claude Code and `/root/.gemini/antigravity-cli/brain` for `agy`; change it with [`transcriptPath`]({{< relref "/reference/agent#cli" >}}). The clone at `/work` and the rest of the microVM are deleted when the run ends, except for what it takes to resume an [interactive run]({{< relref "/reference/http-api#post-interactive" >}}).

## Find a run's terminal logs

While a run's tab is open, its terminal is in Rex; see [Watch runs in Rex]({{< relref "/guides/set-up/watch-runs-in-rex" >}}).

With Podman's `journald` log driver, the terminal output is also in the fleet user's journal under `containerName` (`3000` is the default [`uid`]({{< relref "/reference/fleet#fleet" >}})):

```bash
sudo journalctl _UID=3000 CONTAINER_NAME=hl-agents_issue-worker_issue-18_20261220T101500Z-3f2a
```

## How long transcripts are kept

**Transcripts are deleted 90 days after their run started.** `hl-agentd` checks for old folders when it starts and every hour after that, never deleting an active run's folder. Change the retention with [`transcriptRetentionDays`]({{< relref "/reference/fleet#fleet" >}}).

## What transcripts contain

> [!WARNING]
> A transcript can hold private code from the repository, and any secret that the agent read or printed, such as a token or the contents of the file you mount with `oauth`.

**Only the fleet user can read them.** `hl-agentd` creates `transcripts/`, each agent's folder and each run's folder with mode `0700`, and never writes their contents to the journal. A run only sees its own folder.

**What a run writes is untrusted.** The agent decides what's in its folder, so it can write links or misleading text. `hl-agentd` doesn't follow links in it and sets the folder back to `0700` when the run ends. Treat a transcript like any other output from the agent.
