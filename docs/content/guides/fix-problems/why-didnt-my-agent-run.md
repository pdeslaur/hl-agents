---
title: Why didn't my agent run?
weight: 1
aliases:
  - /guides/why-didnt-my-agent-run/
---

Find out why an agent didn't start on a schedule, skipped a work item or returned `no actionable work`. This guide assumes [What starts a run]({{< relref "/learn/what-starts-a-run" >}}) and [What limits a run]({{< relref "/learn/what-limits-a-run" >}}).

Start on the host by checking agent status and `hl-agentd`'s log (`3000` is the default [`uid`]({{< relref "/reference/fleet#fleet" >}})):

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl agents
sudo journalctl _UID=3000 _SYSTEMD_USER_UNIT=hl-agentd.service -n 100
```

[`hl-agentctl agents`]({{< relref "/reference/hl-agentctl#agents" >}}) shows each agent's quota, running state and active pause. After fixing a problem, test a sweep right away with [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) instead of waiting for the next interval:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile issues -async
```

## Scheduled runs and sweeps

| You see | Why | What to do |
|---|---|---|
| `skipping scheduled run: agent already running` | Another run of the agent is in progress, including one started by hand. While a scheduled run is going, its loop waits and logs nothing. | Wait for it to finish, or [stop a stuck agent]({{< relref "/guides/fix-problems/stop-a-stuck-agent" >}}). |
| `skipping scheduled run: agent paused` | Earlier runs failed before the agent started; `reason` has the last error. | Fix the setup (such as [GitHub token minting]({{< relref "/guides/configure-agents/let-an-agent-push#if-minting-fails" >}})), then run `hl-agentctl reconcile` or `hl-agentctl run` to clear the [pause]({{< relref "/learn/what-limits-a-run#pause" >}}), or wait until `until`. |
| `skipping scheduled run: daily quota reached` (or `daily quota exceeded`) | The agent used its [`dailyCap`]({{< relref "/learn/what-limits-a-run#daily-cap" >}}). | Wait until midnight UTC, or raise `dailyCap`. |
| `skipping scheduled run` with `reason` starting with `usage limit reached` | Every model subscription that the agent can use reached its [`usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}). | Wait for a plan's window to reset, or raise `maxPercent`. |
| `scheduled sweep found no actionable work` (or `no actionable work`) | Nothing matched `trigger`, the agent is already running, or one repository failed while another succeeded. | Check the log for `mint token failed`, `poll failed`, `get repo failed` or `list tree failed` warnings, and check the work item table below. |
| `scheduled run failed` | The sweep returned an error, such as every repository failing (`all repositories failed`), `trigger` set without `prompt`, a `prompt` template that doesn't render, or a setting that `hl check` refuses. | Read `err` in the log, fix the token, template or setting, and test with `hl-agentctl reconcile`. |
| `ignoring invalid agent schedule` | [`schedule`]({{< relref "/reference/agent#agent" >}}) isn't a positive Go duration, so the agent never runs on its own. | Set a valid duration such as `"15m"` or `"6h"` and re-apply. |
| `not running agent: can't read its settings, apply it again` | A setting in the agent's file has a type that `hl-agentd` doesn't expect, such as when only one of them was updated. Other agents keep running. | Run `hl agent apply`, or `hl host apply` for an agent in the fleet's `agents`. If the message comes back, run `hl host apply` to update `hl-agentd`. |
| `not running agent: its config is outdated, apply it again` | The agent's config on the host has no entry in [`clis`]({{< relref "/reference/agent#agent" >}}), because an older `hl` wrote it. `hl-agentctl` doesn't list the agent. | Apply it again, with `hl agent apply` or `hl host apply`. |
| Nothing in the log | No `schedule` is set, or the first interval hasn't passed yet (restarting `hl-agentd` starts every interval again). | Set `schedule`, wait one interval, or sweep now with `hl-agentctl reconcile`. |

**Runs started by hand ignore pauses.** [`dailyCap`]({{< relref "/learn/what-limits-a-run#daily-cap" >}}) and [`usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}) still refuse [`hl-agentctl run`]({{< relref "/reference/hl-agentctl#run" >}}) and [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) with a `429` error.

## Work items passed over

| You see | Why | What to do |
|---|---|---|
| `skipping work item: daily attempts used` | The item reached [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) for the UTC day. | Wait until midnight UTC, answer a question on the issue, or raise `dailyAttempts`. |
| `skipping work item: question open` | The issue has an unanswered [question]({{< relref "/reconcilers/questions-and-answers" >}}). | Reply to the comment on GitHub with `/answer`. |
| `skipping work item: an interrupted run may still be working on it` | A [restart]({{< relref "/reference/agent#after-a-restart" >}}) interrupted a run on the item, and `hl-agentd` couldn't pick it up or clean up after it. | Read `err` in `clean up after run failed` or `can't tell if run is still going`. If the log says `not cleaning up interrupted runs`, fix or delete the saved run it names in `/var/lib/hl-agents/state/runs/`, then restart `hl-agentd`. |
| `githubIssues trigger: skipping issue with merged agent PR` | A pull request from `agent/issue-<n>` is already merged. | Close the issue or remove its label. |
| No log entry (GitHub issues) | Filters didn't match, an open `agent/issue-<n>` pull request exists, the issue has open blockers or sub-issues, or it is past the 2,000-item limit. | Check [What it skips]({{< relref "/reconcilers/github-issues#what-it-skips" >}}) on GitHub issues. |
| No log entry (GitHub pull requests) | Filters didn't match, it is from a fork, it is assigned, it reached `maxCommits`, CI is pending, mergeability is unknown or there are no findings. | Check [What it skips]({{< relref "/reconcilers/github-pull-requests#what-it-skips" >}}) on GitHub pull requests. |
| No log entry (pull request reviews) | Filters didn't match, it is from a fork, it is assigned, it has a conflict, another check failed or isn't done, or the commit already has a completed review. | Check [Which commit is reviewed]({{< relref "/reference/triggers#which-commit-is-reviewed" >}}). |
| No log entry (Repository paths) | The folder hasn't changed since its last completed audit. | Check [What it skips]({{< relref "/reconcilers/repository-paths#what-it-skips" >}}) on Repository paths. |

**If a run started and failed**, check `ERROR` in [`hl-agentctl runs`]({{< relref "/reference/hl-agentctl#runs" >}}) or see [Read a past run]({{< relref "/guides/fix-problems/read-a-past-run" >}}).
