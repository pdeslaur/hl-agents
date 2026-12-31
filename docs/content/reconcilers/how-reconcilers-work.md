---
title: How reconcilers work
weight: 1
---

A **reconciler** is the loop that lets an agent pick up work on its own: find work, check limits, run the agent and follow up. You select one with an agent's [`reconciler`]({{< relref "/reference/reconcilers#reconciler" >}}) setting.

## Choose a reconciler

| Reconciler | Finds | Works on | Afterwards |
|---|---|---|---|
| [GitHub issues]({{< relref "/reconcilers/github-issues" >}}) | Open issues that match your filters | A new `agent/issue-<n>` branch | Can ask you a question, then start again with your answer |
| [GitHub pull requests]({{< relref "/reconcilers/github-pull-requests" >}}) | Failed CI, conflicts, review feedback | The pull request's branch | Looks at it again later |
| [Pull request reviews]({{< relref "/reconcilers/pull-request-reviews" >}}) | Commits that passed CI and have no review | The pull request's branch | Shows the review as a check on the commit |
| [Default branch]({{< relref "/reconcilers/default-branch" >}}) | A failed check on the default branch | A new `agent/fix-main-<commit>` branch | Waits while a fix pull request is open |
| [Repository paths]({{< relref "/reconcilers/repository-paths" >}}) | Folders that changed since the last audit | A fresh copy of the default branch | Can open, update and close issues for its findings |

## How the loop runs

This agent works on open issues labeled `agent` in `example/app`, one at a time by default:

```cue
sources: github: observerIdentity: "hl-agents-reader"

agents: "issues": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "--dangerously-skip-permissions", "-p"]
	}]
	repos:       ["example/app"]
	stsIdentity: "agents"
	reconciler: githubIssues: label: "agent"
	prompt: "Fix issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}"
}
```

1. **Find work.** Every [`pollInterval`]({{< relref "/reference/fleet#githubsource" >}}), 2 minutes by default, `hl-agentd` reads each repository once for all agents and queues what each `reconciler` matches. With [GitHub events]({{< relref "/guides/set-up/start-work-from-github-events" >}}), it also looks at what changed without waiting for the next poll.
2. **Check limits.** As soon as the agent has room for a run, `hl-agentd` takes the first item in its queue. It checks the agent's [limits]({{< relref "/learn/what-limits-a-run" >}}), and on GitHub that the item still needs work.
3. **Run the agent.** `hl-agentd` starts one [run]({{< relref "/learn/how-a-run-works" >}}) in a fresh microVM and waits for it to end.
4. **Follow up.** Depending on the reconciler, `hl-agentd` posts a [question]({{< relref "/reconcilers/questions-and-answers" >}}), records an audited path, files audit findings as issues, or publishes a review as a check.

**Work starts in the order it was queued.** An older issue that becomes ready later waits behind those already queued. An issue whose [question]({{< relref "/reconcilers/questions-and-answers" >}}) you answered goes first, then work from [events]({{< relref "/reference/http-api#post-events" >}}) other than pushes.

**Runs start back to back.** While work is queued, the agent starts on the next item right after a run ends. To have several runs go on at once, set [`concurrency`]({{< relref "/learn/what-limits-a-run#runs-at-once" >}}). To spread runs out, set [`rateLimits`]({{< relref "/learn/what-limits-a-run#rate-limits" >}}), such as one run per `"6h"`. A `reconciler` can't be combined with a [`schedule`]({{< relref "/learn/what-starts-a-run#schedules" >}}).

**Work that can't start yet stays queued.** It waits while the agent has as many runs as it can have at once, is paused or is at a limit, and the queue survives a restart of `hl-agentd`.

**`prompt` is required when `reconciler` is set.** `hl-agentd` renders it as a Go template with the work item's fields and passes it as the last argument to `command`.

**GitHub access uses `stsIdentity`.** With [`stsIdentity`]({{< relref "/guides/configure-agents/let-an-agent-push" >}}), `hl-agentd` mints a token to look at the work item and another for the run; the trust policy must allow both. Without it, agents only work on public repositories with GitHub's unauthenticated rate limit, and the run gets no token.

**A fleet with a `reconciler` needs `observerIdentity`.** It polls the repositories, and names a [read-only trust policy]({{< relref "/guides/configure-agents/let-an-agent-push#add-a-read-only-identity-for-triggers" >}}) that all agents on the host share. `hl check` fails without it, even when the repositories are public.

**Every agent needs model credentials.** The examples in this section leave them out. Mount them with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}).

## Sweep now

Look for work right away with [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}):

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile issues -async
```

With `-async`, the command returns once a run starts. Without it, it waits for the run to finish, and interrupting it has the same effect as [interrupting `run`]({{< relref "/guides/fix-problems/stop-a-stuck-agent#what-else-to-watch-for" >}}).

**`reconcile` doesn't use the queue.** It reads GitHub itself with `stsIdentity`, and picks the oldest item that needs work in the first of `repos` that has one, or for audits the folder that's [first in line]({{< relref "/reference/reconcilers#which-folder-goes-first" >}}).

**Without a `reconciler`, `reconcile` doesn't look for work.** It always starts a run using `prompt` if set.

**`no actionable work` doesn't always mean an empty queue.** `hl-agentctl reconcile` prints it (and [`POST /reconcile`]({{< relref "/reference/http-api#post-reconcile" >}}) returns `204`) when nothing matches, when the agent has as many runs as its `concurrency` allows, or when one repository failed while another succeeded. See [Why didn't my agent run?]({{< relref "/guides/fix-problems/why-didnt-my-agent-run" >}}) to diagnose skipped runs and work items.
