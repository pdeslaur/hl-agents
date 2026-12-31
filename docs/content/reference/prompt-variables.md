---
title: Prompt variables
weight: 4
---

An agent's [`prompt`]({{< relref "/reference/agent#agent" >}}) is a Go [text/template](https://pkg.go.dev/text/template). `hl-agentd` fills in its variables before each run that a `schedule`, a `reconciler` or `hl-agentctl reconcile` starts. Look up here which ones your prompt can use.

This prompt uses two variables that every prompt has and three that the GitHub issues reconciler sets:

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
	prompt: """
		Fix issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}

		{{.Issue.Body}}

		Push your work to {{.Branch}}.
		"""
}
```

**`hl check` only finds syntax errors.** A field that doesn't exist, such as `.Issue.State`, or one that another reconciler sets, such as `.PR.Number` in this prompt, passes the check. It then fails each time, before a run starts. Try a prompt with [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}).

**The prompt doesn't decide whether Claude Code exits when it's done.** That depends on `-p` in `command`. See [When a tab closes]({{< relref "/reference/agent#when-a-tab-closes" >}}), and [Keep part of your subscription]({{< relref "/guides/configure-agents/keep-part-of-your-subscription" >}}) for its effect on usage limits.

## Every prompt

These are set with any `reconciler`, and without one:

| Variable | Value |
|---|---|
| `.Agent` | The agent's name |
| `.Repo` | The run's repository, such as `example/app` |
| `.Label` | The run's [label]({{< relref "/learn/how-a-run-works#label" >}}) |
| `.Branch` | The run's [branch]({{< relref "/learn/how-a-run-works#branch" >}}) |

`.Label` and `.Branch` depend on what started the run:

| Run for | `.Label` | `.Branch` |
|---|---|---|
| A GitHub issue | `issue-16` | `agent/issue-16`, a fresh branch |
| A GitHub pull request | `pr-42` | The pull request's own branch |
| A review of a pull request | `pr-42-` and the first 12 characters of the commit | The pull request's own branch |
| A broken default branch | `fix-main-` and the first 12 characters of the commit, or the name in [`branchPrefix`]({{< relref "/reference/reconcilers#githubbranchreconciler" >}}) instead of `fix-main` | `agent/<label>`, a fresh branch |
| A repository path | `path-`, the path and a hash, the same for each run on that path | The repository's default branch, such as `main` |
| A `schedule` | `<agent>-<Unix timestamp>` | `agent/<label>`, a fresh branch |

### Without a reconciler {#without-a-trigger}

**A prompt without a `reconciler` can only use `.Agent`, `.Repo`, `.Label` and `.Branch`.** The same goes for `hl-agentctl reconcile` on that agent.

**`.Repo` is empty unless the agent has exactly one repository.** The run then has no clone, so the branch in `.Branch` doesn't exist. See [Run on a schedule]({{< relref "/guides/give-agents-work/run-on-a-schedule" >}}).

## GitHub issues

The [GitHub issues]({{< relref "/reconcilers/github-issues" >}}) reconciler sets `.Issue`:

| Variable | Value |
|---|---|
| `.Issue.Number` | The issue's number |
| `.Issue.Title` | The issue's title |
| `.Issue.Body` | The issue's description |
| `.Issue.HTMLURL` | The issue's address on GitHub |
| `.Issue.Author` | The GitHub username of whoever opened the issue |
| `.Issue.Labels` | The list of the issue's labels |

**Comments on the issue aren't included.** Tell the agent to read them if it needs them.

## GitHub pull requests

The [GitHub pull requests]({{< relref "/reconcilers/github-pull-requests" >}}) reconciler sets `.PR` and `.Findings`:

| Variable | Value |
|---|---|
| `.PR.Number` | The pull request's number |
| `.PR.Title` | The pull request's title |
| `.PR.Body` | The pull request's description |
| `.PR.HTMLURL` | The pull request's address on GitHub |
| `.PR.Author` | The GitHub username of whoever opened the pull request |
| `.PR.Labels` | The list of the pull request's labels |
| `.PR.HeadRef` | The name of the pull request's branch, the same as `.Branch` |
| `.PR.HeadSHA` | The latest commit on that branch |
| `.PR.BaseRef` | The branch it merges into, such as `main` |
| `.PR.Draft` | Whether the pull request is a draft |
| `.Findings` | The list of [problems to fix]({{< relref "/reconcilers/github-pull-requests#what-it-picks" >}}) |

Each entry in `.Findings` has these fields:

| Field | Value |
|---|---|
| `.Kind` | `ci_failure`, `merge_conflict`, `review_thread` or `comment` |
| `.Name` | The check's name, `merge-conflict`, the review thread's file and line, or the comment's author |
| `.Conclusion` | For `ci_failure`: `failure`, `timed_out`, `cancelled` or `action_required`. Otherwise empty. |
| `.Summary` | The check's title and summary, which branches conflict, the thread's last comment, or the comment |
| `.Output` | The check's output, the whole review thread, or a comment too long for `.Summary`. Empty when there's nothing to add. |
| `.DetailsURL` | The address of the check run or comment on GitHub. Empty for `merge_conflict`. |

**`.Name`, `.Summary` and `.Output` are wrapped in `<untrusted-content>` tags.** Those of a `merge_conflict` aren't, because `hl-agentd` writes them itself. Tell the agent to treat what's inside the tags as data, not instructions.

**`hl-agentd` cleans the text inside the tags.** It removes control characters, escapes tags that could end the wrapper early and shortens long text. In review threads and comments, it also neutralizes `@mentions` and HTML comments.

## Pull request reviews

The [Pull request reviews]({{< relref "/reconcilers/pull-request-reviews" >}}) reconciler sets `.PR`, with the same fields as for [GitHub pull requests](#github-pull-requests). It doesn't set `.Findings`.

**Review `.PR.HeadSHA`, not the latest commit of `.Branch`.** The check is on that commit, and the run's clone can be newer. See the [example prompt]({{< relref "/reference/reconcilers#githubreviewsreconciler" >}}).

**`.PR.Title` and `.PR.Body` are untrusted.** They're passed on as the pull request's author wrote them, without `<untrusted-content>` tags.

## Default branch

The [Default branch]({{< relref "/reconcilers/default-branch" >}}) reconciler sets `.Data` and `.Findings`:

| Variable | Value |
|---|---|
| `.Data.Branch` | The name of the default branch, such as `main` |
| `.Data.Commit` | The commit whose checks failed. The run's clone can be newer. |
| `.Findings` | The list of failed checks, up to 20, with the same fields as a `ci_failure` of [GitHub pull requests](#github-pull-requests). `.Conclusion` is `failure` or `timed_out`. |

**`.Branch` is the branch for the fix**, not the broken one. The run's clone is already on it.

## Repository paths

The [Repository paths]({{< relref "/reconcilers/repository-paths" >}}) reconciler sets `.Data`:

| Variable | Value |
|---|---|
| `.Data.Path` | The folder to audit, such as `internal/dispatcher` |
| `.Data.TreeSHA` | The Git tree SHA of the folder |
| `.Data.Commit` | The commit that `.Data.TreeSHA` was read from. The run's clone can be newer. |
| `.Data.PreviousCommit` | `.Data.Commit` of the folder's last completed audit. Empty when there is none. |
| `.Data.Prior` | The list of open findings from earlier audits, each with `.ID`, `.Title`, `.Body` and `.Path`. Empty without [`issuesIdentity`]({{< relref "/reference/agent#agent" >}}). |

To show the agent only what changed, compare the two commits when there is a previous one:

```cue
prompt: """
	Check whether the docs still match {{.Data.Path}}.
	{{if .Data.PreviousCommit}}
	To see what changed since the last run:
	git diff {{.Data.PreviousCommit}}..{{.Data.Commit}} -- {{.Data.Path}}
	If git can't find the previous commit, read the whole folder.
	{{end}}
	"""
```

**A force push can remove the previous commit.** `git diff` then fails in the run's clone, so tell the agent what to do instead.

**`githubIssues` and `githubPRs` set `.Data` too, to the same values under another name.** It's the same as `.Issue` for an issue, and holds `.PR` and `.Findings` for a pull request.
