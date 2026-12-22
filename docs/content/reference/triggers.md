---
title: Triggers
weight: 3
---

An agent's `trigger` selects the [reconciler]({{< relref "/reconcilers/how-reconcilers-work" >}}) that finds its work: GitHub issues, pull requests or repository paths. Look up here the options that choose which ones it works on.

This agent works on open issues labeled `agent`, except those that are also labeled `needs-human`:

```cue
agents: "issues": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "--dangerously-skip-permissions", "-p"]
	}]
	repos:       ["example/app"]
	schedule:    "15m"
	stsIdentity: "agents"
	trigger: githubIssues: {
		label:         "agent"
		excludeLabels: ["needs-human"]
	}
	prompt: "Fix issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}"
}
```

## `#Trigger`

Where `hl-agentd` looks for work before it starts a run. Set exactly one of these fields. Without a `trigger`, a [schedule]({{< relref "/learn/what-starts-a-run#schedules" >}}) starts a run each time.

| Field | Type | Default | Description |
|---|---|---|---|
| `githubIssues` | [`#GitHubIssuesTrigger`](#githubissuestrigger) | None | Work on open issues |
| `githubPRs` | [`#GitHubPRsTrigger`](#githubprstrigger) | None | Fix open pull requests |
| `githubPaths` | [`#GitHubPathsTrigger`](#githubpathstrigger) | None | Audit folders that changed |

## `#GitHubIssuesTrigger`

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

## `#GitHubIssuesRule`

One of the rules in `any`. An issue must match every field you set in the rule.

| Field | Type | Default | Description |
|---|---|---|---|
| `label` | string, not empty | None | Match issues with this label |
| `authors` | list of strings, not empty | None | Match issues opened by one of these GitHub users |

This trigger picks issues that `alice` opened, and issues from anyone that have the label `agent`. It skips both if they have the label `blocked`:

```cue
trigger: githubIssues: {
	excludeLabels: ["blocked"]
	any: [
		{authors: ["alice"]},
		{label: "agent"},
	]
}
```

**A rule without fields matches every issue.**

## `#GitHubPRsTrigger`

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

These fields choose the [findings]({{< relref "/reconcilers/github-pull-requests#what-it-picks" >}}):

| Field | Type | Default | Description |
|---|---|---|---|
| `includeCI` | bool | `true` | Report CI check runs that ended as `failure`, `timed_out`, `cancelled` or `action_required`. [Pending checks]({{< relref "/reconcilers/github-pull-requests#what-it-skips" >}}) hold a pull request back either way. |
| `includeConflicts` | bool | `true` | Report merge conflicts |
| `includeReviews` | bool | `true` | Report unresolved review threads from trusted reviewers |
| `includeComments` | bool | `false` | Report conversation comments from trusted reviewers |
| `reviewers` | list of strings, not empty | None, which trusts the repository's owners, members and collaborators | The only GitHub users to trust as reviewers. Bots are never trusted. |

`label`, `excludeLabels`, `authors` and `reviewers` ignore case. An empty list has no effect.

## `#GitHubPathsTrigger`

Which folders in the agent's `repos` to audit. [Repository paths]({{< relref "/reconcilers/repository-paths" >}}) explains how `hl-agentd` picks one of them.

| Field | Type | Default | Description |
|---|---|---|---|
| `paths` | list of one or more strings, not empty | *required* | The folders to audit, as exact paths or [`*` patterns]({{< relref "/reconcilers/repository-paths#what-it-picks" >}}), such as `"internal/*"` |
