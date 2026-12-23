---
title: How reconcilers work
weight: 1
---

A **reconciler** is the loop that lets an agent pick up work on its own: find work, check limits, run the agent and follow up. You select one on an agent with [`trigger`]({{< relref "/reference/triggers#trigger" >}}).

## Choose a reconciler

| Reconciler | Finds | Works on | Afterwards |
|---|---|---|---|
| [GitHub issues]({{< relref "/reconcilers/github-issues" >}}) | Open issues that match your filters | A new `agent/issue-<n>` branch | Can ask you a question, then start again with your answer |
| [GitHub pull requests]({{< relref "/reconcilers/github-pull-requests" >}}) | Failed CI, conflicts, review feedback | The pull request's branch | Looks at it again at the next sweep |
| [Pull request reviews]({{< relref "/reconcilers/pull-request-reviews" >}}) | Commits that passed CI and have no review | The pull request's branch | Shows the review as a check on the commit |
| [Repository paths]({{< relref "/reconcilers/repository-paths" >}}) | Folders that changed since the last audit | A fresh copy of the default branch | Can open, update and close issues for its findings |

## How the loop runs

This agent polls `example/app` every 15 minutes for open issues labeled `agent`:

```cue
sources: github: observerIdentity: "hl-agents-reader"

agents: "issues": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "--dangerously-skip-permissions", "-p"]
	}]
	repos:       ["example/app"]
	schedule:    "15m"
	stsIdentity: "agents"
	trigger: githubIssues: label: "agent"
	prompt: "Fix issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}"
}
```

At each [`schedule`]({{< relref "/learn/what-starts-a-run#schedules" >}}) interval, `hl-agentd` does a sweep:

1. **Find work.** `hl-agentd` polls `repos` through `trigger`, skipping items that have reached [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}).
2. **Check limits.** `hl-agentd` fills in [`prompt`]({{< relref "/reference/prompt-variables" >}}) and checks [`usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}) and [`dailyCap`]({{< relref "/learn/what-limits-a-run#daily-cap" >}}).
3. **Run the agent.** `hl-agentd` starts one [run]({{< relref "/learn/how-a-run-works" >}}) in a fresh microVM and waits for it to end.
4. **Follow up.** Depending on the reconciler, `hl-agentd` posts a [question]({{< relref "/reconcilers/questions-and-answers" >}}), records an audited path, files audit findings as issues, or publishes a review as a check.

**Each sweep starts one run at most.** If the agent is already running, the sweep does nothing.

**`prompt` is required when `trigger` is set.** `hl-agentd` renders it as a Go template with the work item's fields and passes it as the last argument to `command`.

**GitHub access uses `stsIdentity`.** With [`stsIdentity`]({{< relref "/guides/configure-agents/let-an-agent-push" >}}), `hl-agentd` mints a token to poll GitHub and another for the run; the trust policy must allow both. Without it, sweeps only work on public repositories with GitHub's unauthenticated rate limit, and the run gets no token.

**A fleet with a `trigger` needs `observerIdentity`.** It names a [read-only trust policy]({{< relref "/guides/configure-agents/let-an-agent-push#add-a-read-only-identity-for-triggers" >}}) that all agents on the host share. `hl check` fails without it, even when the repositories are public.

**Every agent needs model credentials.** The examples in this section leave them out. Mount them with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}).

## Sweep now

Run a sweep right away with [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}):

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile issues -async
```

With `-async`, the command returns once a run starts. Without it, it waits for the run to finish, and interrupting it has the same effect as [interrupting `run`]({{< relref "/guides/fix-problems/stop-a-stuck-agent#what-else-to-watch-for" >}}).

**`reconcile` doesn't need a `schedule`.** An agent with a `trigger` and no `schedule` only sweeps when you run this command. Without a `trigger`, `reconcile` always starts a run using `prompt` if set.

**`no actionable work` doesn't always mean an empty queue.** `hl-agentctl reconcile` prints it (and [`POST /reconcile`]({{< relref "/reference/http-api#post-reconcile" >}}) returns `204`) when nothing matches, when the agent is already running, or when one repository failed while another succeeded. See [Why didn't my agent run?]({{< relref "/guides/fix-problems/why-didnt-my-agent-run" >}}) to diagnose skipped runs and work items.
