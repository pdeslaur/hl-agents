---
title: Why didn't my agent run?
weight: 1
aliases:
  - /guides/why-didnt-my-agent-run/
---

Find out why an agent didn't start on its own, skipped a work item or returned `no actionable work`. This guide assumes [What starts a run]({{< relref "/learn/what-starts-a-run" >}}) and [What limits a run]({{< relref "/learn/what-limits-a-run" >}}).

Start on the host by checking agent status and `hl-agentd`'s log (`3000` is the default [`uid`]({{< relref "/reference/fleet#fleet" >}})):

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl agents
sudo journalctl _UID=3000 _SYSTEMD_USER_UNIT=hl-agentd.service -n 100
```

[`hl-agentctl agents`]({{< relref "/reference/hl-agentctl#agents" >}}) shows each agent's use of its rate limits, running state and active pause. After fixing a problem, test a sweep right away with [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) instead of waiting:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile issues -async
```

## Agents with a reconciler {#agents-with-a-trigger}

An agent with a [`reconciler`]({{< relref "/reference/reconcilers#reconciler" >}}) [works on a queue]({{< relref "/reconcilers/how-reconcilers-work#how-the-loop-runs" >}}). When it can't start on an item yet, `hl-agentd` logs `work postponed` with a `reason` that ends with when it tries again:

| `reason` starts with | Why | What to do |
|---|---|---|
| `looked up a moment ago` | `hl-agentd` reads each item on GitHub at most once every 30 seconds, or once per [`pollInterval`]({{< relref "/reference/fleet#githubsource" >}}) if that's shorter. | Wait, or start now with `hl-agentctl reconcile`. |
| `not ready yet` | GitHub is still checking the pull request for conflicts, or CI gets [two minutes to start]({{< relref "/reference/reconcilers#which-commit-is-reviewed" >}}) before a review. | Wait. `hl-agentd` looks again after 2 minutes, or after `pollInterval` if that's shorter. |
| `agent already running` | The agent has as many runs in progress as its [`concurrency`]({{< relref "/learn/what-limits-a-run#runs-at-once" >}}) allows, including those started by hand. | Wait for one to finish, [stop a stuck agent]({{< relref "/guides/fix-problems/stop-a-stuck-agent" >}}), or raise `concurrency`. |
| `another run is working on it` | A run of the agent has the item's label, or reviews the same pull request or commit. | Wait for it to finish. `hl-agentd` looks again every minute. |
| `agent paused` | Earlier runs failed before the agent started; the rest of `reason` has the last error. | Fix the setup, then run `hl-agentctl reconcile` to clear the [pause]({{< relref "/learn/what-limits-a-run#pause" >}}). |
| `rate limit reached` | The agent used up one of its [`rateLimits`]({{< relref "/learn/what-limits-a-run#rate-limits" >}}). | Wait until the time in `reason`, or raise the limit. |
| `usage limit reached` | Every model subscription that the agent can use reached its [`usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}). | Wait for a plan's window to reset, or raise `maxPercent`. `hl-agentd` checks again every 10 minutes. |
| Anything else | The item couldn't be read or its run couldn't be prepared, such as for a token that can't be minted or a `prompt` that doesn't render. | Fix what `reason` says, and test with `hl-agentctl reconcile`. `hl-agentd` tries again after 10 minutes. |

These say why an item isn't queued at all:

| You see | Why | What to do |
|---|---|---|
| `not looking for work: the agent has a reconciler, but the fleet has no sources.github.observerIdentity` | The agent was [deployed on its own]({{< relref "/reference/agent#deploy-an-agent-on-its-own" >}}) to a fleet that can't poll. | Set [`observerIdentity`]({{< relref "/reference/fleet#githubsource" >}}) on the fleet and apply the host. |
| `not looking for work: can't use the agent's reconciler` | A setting that the reconciler needs is missing or wrong. | Read `err` in the log and fix the setting. |
| `poll repository failed` | GitHub or the token of `observerIdentity` failed for one repository. Others are still polled. | Read `err`, and check the [trust policy]({{< relref "/guides/configure-agents/let-an-agent-push#add-a-read-only-identity-for-triggers" >}}). |
| `dropping queued work: nothing to do` | GitHub shows that the item needs no work, or not yet. | See [Work items passed over](#work-items-passed-over). |

## Scheduled runs and sweeps

These are for agents with a `schedule`, and for `hl-agentctl reconcile`:

| You see | Why | What to do |
|---|---|---|
| `skipping scheduled run: agent already running` | The agent has as many runs in progress as its [`concurrency`]({{< relref "/learn/what-limits-a-run#runs-at-once" >}}) allows, including those started by hand. While a scheduled run is going, its loop waits and logs nothing. | Wait for it to finish, or [stop a stuck agent]({{< relref "/guides/fix-problems/stop-a-stuck-agent" >}}). |
| `skipping scheduled run: agent paused` | Earlier runs failed before the agent started; `reason` has the last error. | Fix the setup (such as [GitHub token minting]({{< relref "/guides/configure-agents/let-an-agent-push#if-minting-fails" >}})), then run `hl-agentctl reconcile` or `hl-agentctl run` to clear the [pause]({{< relref "/learn/what-limits-a-run#pause" >}}), or wait until `until`. |
| `skipping scheduled run` with `reason` starting with `rate limit reached` | The agent used up one of its [`rateLimits`]({{< relref "/learn/what-limits-a-run#rate-limits" >}}). | Wait until the time in `reason`, or raise the limit. |
| `skipping scheduled run` with `reason` starting with `usage limit reached` | Every model subscription that the agent can use reached its [`usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}). | Wait for a plan's window to reset, or raise `maxPercent`. |
| `no actionable work` | Nothing matched `reconciler`, the agent has as many runs as its `concurrency` allows, or one repository failed while another succeeded. | Check the log for `mint token failed`, `poll failed`, `get repo failed` or `list tree failed` warnings, and check the work item table below. |
| `scheduled run failed` | The run couldn't be prepared, such as for a `prompt` template that doesn't render or a setting that `hl check` refuses. | Read `err` in the log, fix the template or setting, and test with `hl-agentctl reconcile`. |
| `ignoring invalid agent schedule` | [`schedule`]({{< relref "/reference/agent#agent" >}}) isn't a positive Go duration, so the agent never runs on its own. | Set a valid duration such as `"15m"` or `"6h"` and re-apply. |
| `not running agent: can't read its settings, apply it again` | A setting in the agent's file has a type that `hl-agentd` doesn't expect, such as when only one of them was updated. Other agents keep running. | Run `hl agent apply`, or `hl host apply` for an agent in the fleet's `agents`. If the message comes back, run `hl host apply` to update `hl-agentd`. |
| `not running agent: its config is outdated, apply it again` | The agent's config on the host has no entry in [`clis`]({{< relref "/reference/agent#agent" >}}) or no `rateLimits`, still has `trigger` instead of `reconciler`, or has both a `schedule` and a `reconciler`, because an older `hl` wrote it. `hl-agentctl` doesn't list the agent. | Fix what `hl check` refuses, then apply it again with `hl agent apply` or `hl host apply`. |
| Nothing in the log | Neither `schedule` nor `reconciler` is set, or the first interval hasn't passed yet (restarting `hl-agentd` starts every interval again). | Set one of them, wait one interval, or sweep now with `hl-agentctl reconcile`. |

**Runs started by hand ignore pauses.** [`rateLimits`]({{< relref "/learn/what-limits-a-run#rate-limits" >}}) and [`usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}) still refuse [`hl-agentctl run`]({{< relref "/reference/hl-agentctl#run" >}}) and [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) with a `429` error.

## Work items passed over

| You see | Why | What to do |
|---|---|---|
| `skipping work item: daily attempts used`, also as a `reason` without the prefix | The item reached [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) for the UTC day. | Wait until midnight UTC, answer a question on the issue, or raise `dailyAttempts`. |
| `skipping work item: another run is working on it` | A run of the agent has the item's label, or reviews the same pull request or commit. | Wait for it to finish. |
| `skipping work item: question open` | The issue has an unanswered [question]({{< relref "/reconcilers/questions-and-answers" >}}). | Reply to the comment on GitHub with `/answer`. |
| `skipping work item: an interrupted run may still be working on it` | A [restart]({{< relref "/reference/agent#after-a-restart" >}}) interrupted a run on the item, and `hl-agentd` couldn't pick it up or clean up after it. | Read `err` in `clean up after run failed` or `can't tell if run is still going`. If the log says `not cleaning up interrupted runs`, fix or delete the saved run it names in `/var/lib/hl-agents/state/runs/`, then restart `hl-agentd`. |
| `githubIssues reconciler: skipping issue with merged agent PR` | A pull request from `agent/issue-<n>` is already merged. | Close the issue or remove its label. |
| No log entry (GitHub issues) | Filters didn't match, an open `agent/issue-<n>` pull request exists, or the issue has open blockers or sub-issues. | Check [What it skips]({{< relref "/reconcilers/github-issues#what-it-skips" >}}) on GitHub issues. |
| No log entry (GitHub pull requests) | Filters didn't match, it is from a fork, it is assigned, it reached `maxCommits`, CI is pending or there are no findings. | Check [What it skips]({{< relref "/reconcilers/github-pull-requests#what-it-skips" >}}) on GitHub pull requests. |
| No log entry (pull request reviews) | Filters didn't match, it is from a fork, it is assigned, it has a conflict, another check failed or isn't done, or the commit already has a completed review. | Check [Which commit is reviewed]({{< relref "/reference/reconcilers#which-commit-is-reviewed" >}}). |
| No log entry (Default branch) | A check on the latest commit is still running, none failed, or a fix pull request is open. | Check [When a default branch is broken]({{< relref "/reference/reconcilers#when-a-default-branch-is-broken" >}}). |
| No log entry (Repository paths) | The folder hasn't changed since its last completed audit. | Check [What it skips]({{< relref "/reconcilers/repository-paths#what-it-skips" >}}) on Repository paths. |

**If a run started and failed**, check `ERROR` in [`hl-agentctl runs`]({{< relref "/reference/hl-agentctl#runs" >}}) or see [Read a past run]({{< relref "/guides/fix-problems/read-a-past-run" >}}).
