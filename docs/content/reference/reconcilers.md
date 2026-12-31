---
title: Reconcilers
weight: 3
aliases:
  - /reference/triggers/
---

An agent's `reconciler` setting selects the [reconciler]({{< relref "/reconcilers/how-reconcilers-work" >}}) that finds its work: GitHub issues, pull requests to fix or review, a broken default branch, or repository paths. Look up here the options that choose which ones it works on.

This agent works on open issues labeled `agent`, except those that are also labeled `needs-human`:

```cue
sources: github: observerIdentity: "hl-agents-reader"

agents: "issues": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "--dangerously-skip-permissions", "-p"]
	}]
	repos:       ["example/app"]
	stsIdentity: "agents"
	reconciler: githubIssues: {
		label:         "agent"
		excludeLabels: ["needs-human"]
	}
	prompt: "Fix issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}"
}
```

## `#Reconciler`

Where `hl-agentd` looks for work. The agent starts as soon as there is some and its [limits]({{< relref "/learn/what-limits-a-run" >}}) allow. Set exactly one of these fields. Without a `reconciler`, a [schedule]({{< relref "/learn/what-starts-a-run#schedules" >}}) starts a run each time.

| Field | Type | Default | Description |
|---|---|---|---|
| `githubIssues` | [`#GitHubIssuesReconciler`](#githubissuesreconciler) | None | Work on open issues |
| `githubPRs` | [`#GitHubPRsReconciler`](#githubprsreconciler) | None | Fix open pull requests |
| `githubReviews` | [`#GitHubReviewsReconciler`](#githubreviewsreconciler) | None | Review open pull requests |
| `githubBranch` | [`#GitHubBranchReconciler`](#githubbranchreconciler) | None | Fix a broken default branch |
| `githubPaths` | [`#GitHubPathsReconciler`](#githubpathsreconciler) | None | Audit folders that changed |

## `#GitHubIssuesReconciler`

Which open issues in the agent's `repos` to work on. An issue must match every field you set. [GitHub issues]({{< relref "/reconcilers/github-issues" >}}) explains how `hl-agentd` picks one of them.

| Field | Type | Default | Description |
|---|---|---|---|
| `label` | string, not empty | None | Only pick issues with this label |
| `excludeLabels` | list of strings, not empty | None | Skip issues with any of these labels |
| `authors` | list of strings, not empty | None | Only pick issues opened by one of these GitHub users |
| `any` | list of [`#GitHubIssuesRule`](#githubissuesrule) | None | Only pick issues that match at least one of these rules |
| `includeBlocked` | bool | `false` | Also pick issues with open "blocked by" dependencies or open sub-issues |

`excludeLabels`, `authors` and the rules in `any` ignore case. An empty list has no effect.

> [!WARNING]
> Without `label`, `authors` or `any`, the agent works on every open issue. On a public repository, anyone can open one and so give your agent instructions.

### How many issues a sweep reads

Polls read every open issue and pull request. In each repository it checks, [`hl-agentctl reconcile`]({{< relref "/reconcilers/how-reconcilers-work#sweep-now" >}}) reads at most:

- the oldest 2,000 open issues and pull requests that match `label`
- the newest 2,000 open pull requests, to find those from `agent/issue-<n>`

**The other filters apply after that limit.** Issues that they skip still count, and can keep later ones from being seen.

## `#GitHubIssuesRule`

One of the rules in `any`. An issue must match every field you set in the rule.

| Field | Type | Default | Description |
|---|---|---|---|
| `label` | string, not empty | None | Match issues with this label |
| `authors` | list of strings, not empty | None | Match issues opened by one of these GitHub users |

This reconciler picks issues that `alice` opened, and issues from anyone that have the label `agent`. It skips both if they have the label `blocked`:

```cue
reconciler: githubIssues: {
	excludeLabels: ["blocked"]
	any: [
		{authors: ["alice"]},
		{label: "agent"},
	]
}
```

**A rule without fields matches every issue.**

## `#GitHubPRsReconciler`

Which open pull requests in the agent's `repos` to fix, and which problems count as findings. A pull request must match every filter you set and have at least one finding. [GitHub pull requests]({{< relref "/reconcilers/github-pull-requests" >}}) explains how `hl-agentd` picks one of them.

These fields filter pull requests:

| Field | Type | Default | Description |
|---|---|---|---|
| `branchPrefix` | string, not empty | None | Only pick pull requests whose branch name starts with this prefix, such as `"agent/"` |
| `label` | string, not empty | None | Only pick pull requests with this label |
| `excludeLabels` | list of strings, not empty | None | Skip pull requests with any of these labels |
| `authors` | list of strings, not empty | None | Only pick pull requests opened by one of these GitHub users |
| `skipAssigned` | bool | `true` | Skip pull requests that have an assignee |
| `maxCommits` | int, 1 or more | `5` | Skip pull requests with this many commits or more. Commits from any author count, but merge commits don't. |

These fields choose the [findings](#what-counts-as-a-finding):

| Field | Type | Default | Description |
|---|---|---|---|
| `includeCI` | bool | `true` | Report CI check runs that ended as `failure`, `timed_out`, `cancelled` or `action_required`. [Pending checks]({{< relref "/reconcilers/github-pull-requests#what-it-skips" >}}) hold a pull request back either way. |
| `includeConflicts` | bool | `true` | Report merge conflicts |
| `includeReviews` | bool | `true` | Report unresolved review threads from trusted reviewers |
| `includeComments` | bool | `false` | Report conversation comments from trusted reviewers |
| `reviewers` | list of strings, not empty | None, which trusts the repository's owners, members and collaborators | The only GitHub users to trust as reviewers. Bots are never trusted. |

`label`, `excludeLabels`, `authors` and `reviewers` ignore case. An empty list has no effect.

### What counts as a finding

- **CI:** a failed check run on the latest commit. Commit statuses aren't read.
- **Conflicts:** the branch can't merge into its base.
- **Review threads:** an unresolved thread whose last reply is from a trusted reviewer. A thread doesn't count if a bot or someone you don't trust replied last.
- **Comments:** a conversation comment from a trusted reviewer, posted after the last commit. A comment that `@mentions` anyone doesn't count.

### Which pull requests a sweep reads

**`hl-agentctl reconcile` reads at most the oldest 2,000 open pull requests per repository.** The limit applies before any filter. Polls read every open pull request.

**A read error stops `reconcile` for that repository.** If reading one pull request fails, later ones in the same repository aren't checked. For queued work, only that pull request waits, and is read again 10 minutes later.

**Forks are checked twice.** `hl-agentd` skips a pull request if the list or the full pull request shows that it comes from a fork or a deleted repository.

## `#GitHubReviewsReconciler`

Which open pull requests in the agent's `repos` to review. `hl-agentd` shows each review as a check on the commit, written with [`checksIdentity`]({{< relref "/reference/agent#agent" >}}), which this reconciler requires. [Pull request reviews]({{< relref "/reconcilers/pull-request-reviews" >}}) shows how to pair it with an agent that fixes what it finds.

This agent reviews pull requests from `agent/` branches, except those labeled `skip-review`:

```cue
sources: github: observerIdentity: "hl-agents-reader"

agents: "reviewer": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "--dangerously-skip-permissions", "-p"]
	}]
	repos:          ["example/app"]
	stsIdentity:    "reviewer"
	checksIdentity: "reviewer-checks"
	reconciler: githubReviews: {
		branchPrefix:  "agent/"
		excludeLabels: ["skip-review"]
	}
	prompt: """
		Review pull request #{{.PR.Number}} in {{.Repo}}: {{.PR.Title}}

		First check out the commit to review. The branch can have moved since.
		git fetch origin {{.PR.HeadSHA}} && git checkout --detach {{.PR.HeadSHA}}
		If that fails, stop without reporting a review.

		Review the changes in: git diff origin/{{.PR.BaseRef}}...HEAD
		Don't change, commit or push anything.
		"""
}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `branchPrefix` | string, not empty | None | Only pick pull requests whose branch name starts with this prefix, such as `"agent/"` |
| `label` | string, not empty | None | Only pick pull requests with this label |
| `excludeLabels` | list of strings, not empty | None | Skip pull requests with any of these labels |
| `authors` | list of strings, not empty | None | Only pick pull requests opened by one of these GitHub users |
| `skipAssigned` | bool | `true` | Skip pull requests that have an assignee |
| `paths` | list of strings, not empty | None | Only pick pull requests that change a file in one of these paths, such as `"internal/*"` |
| `checkName` | string, not empty | `"hl-agents/<agent>"` | The name of the check. Agents that review the same repository need different names. |

`label`, `excludeLabels` and `authors` ignore case. An empty list has no effect.

**`paths` takes the same [patterns]({{< relref "/reconcilers/repository-paths#what-it-picks" >}}) as `githubPaths`, and also matches files.** A pull request matches when a file that it changes, or any folder that the file is in, matches one of them. A renamed file counts with its old and its new path. A pull request that changes 3,000 files or more always matches, because GitHub doesn't list the rest.

### When the check is skipped

A pull request that isn't reviewed because of `excludeLabels` or `paths` gets a `skipped` check that says why, without starting a microVM. It doesn't wait for CI. A pull request that another field leaves out, or that comes from a fork, gets no check.

**A skipped check isn't a review.** When you remove the excluded label, the same commit is reviewed. A commit that already has a check named `checkName` doesn't get a skipped one, so a published review stays.

**`hl-agentd` stops looking at the first pull request to review.** Later ones in the queue get their skipped check once that review ends.

### Which commit is reviewed

`hl-agentd` reviews a pull request that matches every filter and whose latest commit:

- can merge into its base without conflicts
- passed all its other checks. Skipped and neutral ones count as passed, and checks of other reviewers count too, but commit statuses aren't read.
- has had two minutes for CI to start, since the push and since the last update of the pull request
- has no completed check named `checkName`, other than a skipped one

**Each commit is reviewed once.** A review that ends without a result counts too, so push a commit to get another one. [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) counts per commit.

**The clone can have later commits.** It has the branch as it was when the run started, while the check is on `.PR.HeadSHA`. Have the agent check out that commit, as in the example.

**Pull requests from forks are never reviewed.** The [limits on what a sweep reads](#which-pull-requests-a-sweep-reads) are the same as for `githubPRs`.

### What the check shows

The check of a review is in progress while the agent runs, and ends with the run:

| Conclusion | When |
|---|---|
| `failure` | The review has a blocking finding |
| `success` | The review has no blocking finding |
| `neutral` | The run failed, timed out or never started, or the agent never [reported]({{< relref "/reference/guest-files-and-variables#report_review" >}}) a valid review |

### Permissions for reviews

Each identity needs these permissions in its trust policy:

| Identity | Permissions | Used to |
|---|---|---|
| `stsIdentity` | `contents: read`, `pull_requests: read`, `checks: read` | Find pull requests, clone the repository and give the agent a token |
| `checksIdentity` | `checks: write`, `pull_requests: read` | Write the check, and read which lines changed to put findings next to them |

**`checksIdentity` tokens must come from the GitHub App `octo-sts`**, as those from `octo-sts.dev` do. With another app, `hl-agentd` ends the check as `neutral` and fails the run before the agent starts, because it couldn't recognize its own checks later.

## `#GitHubBranchReconciler`

Which branches the fixes for a broken default branch come from. The reconciler looks at the default branch of each of the agent's `repos`. [Default branch]({{< relref "/reconcilers/default-branch" >}}) shows a complete agent.

| Field | Type | Default | Description |
|---|---|---|---|
| `branchPrefix` | string, `agent/` and a name of letters, digits, `_`, `-` and single dots, which starts with a letter, a digit or `_` | `"agent/fix-main"` | How the names of branches with a fix start. The run works on this prefix, `-` and the first 12 characters of the commit. An open pull request from any branch with this prefix holds back other runs. |

**Give agents that fix different things different prefixes.** With `"agent/fix"`, a pull request from `agent/fix-login` holds back the fix of the default branch too.

### When a default branch is broken

`hl-agentd` starts a run when all of these are true for the latest commit of the default branch:

- Every check suite and check run is completed. A suite without check runs doesn't count, except one of GitHub Actions, whose jobs may not have started.
- At least one check run ended as `failure` or `timed_out`. Others, such as `cancelled`, aren't failures, and commit statuses aren't read.
- No pull request into the default branch is open from a branch of the repository itself that starts with `branchPrefix`.

### Permissions for fixes

The trust policy of `stsIdentity` needs these permissions:

| Permission | Used to |
|---|---|
| `contents: write` | Read the default branch, clone the repository and push the fix |
| `pull_requests: write` | Look for an open fix pull request, and open one |
| `checks: read` | Read the checks of a private repository |

The [`observerIdentity`]({{< relref "/reference/fleet#githubsource" >}}) only reads which commit is the latest, with `contents: read`.

## `#GitHubPathsReconciler`

Which folders in the agent's `repos` to audit. [Repository paths]({{< relref "/reconcilers/repository-paths" >}}) explains how `hl-agentd` picks one of them.

| Field | Type | Default | Description |
|---|---|---|---|
| `paths` | list of one or more strings, not empty | *required* unless every repository has an entry in `repoPaths` | The folders to audit, as exact paths or [`*` patterns]({{< relref "/reconcilers/repository-paths#what-it-picks" >}}), such as `"internal/*"` |
| `repoPaths` | map of `owner/name` to a list of one or more strings, not empty | None | The folders to audit in one repository, instead of `paths`. Each key must be in the agent's `repos`, with the same spelling |

### Which folder goes first

Folders go in the order they were [queued]({{< relref "/reconcilers/how-reconcilers-work#how-the-loop-runs" >}}). A poll queues the changed folders of one repository after the other, each time with never-audited ones first, then the one audited longest ago.

[`hl-agentctl reconcile`]({{< relref "/reconcilers/how-reconcilers-work#sweep-now" >}}) checks every repository in `repos` before it chooses. Never-audited folders go first, then the one audited longest ago. Ties follow the order of `repos`, then of the repository's patterns, then the folder's name.

**If reading a repository fails, `hl-agentd` logs a warning and checks the rest.**

**If GitHub truncates a repository's file tree, none of its folders are audited.** `hl-agentd` doesn't guess which folders changed. `hl-agentctl reconcile` fails then, whatever the other repositories have.
