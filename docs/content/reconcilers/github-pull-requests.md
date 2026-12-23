---
title: GitHub pull requests
weight: 4
aliases:
  - /guides/github-prs/
---

The GitHub pull requests reconciler picks open pull requests that have failed CI, merge conflicts or review feedback, one at a time, and runs an agent on the pull request's branch to fix them.

This agent checks `example/app` every 15 minutes for open `agent/` pull requests that need fixing:

```cue
sources: github: observerIdentity: "hl-agents-reader"

agents: "pr-fixer": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "--dangerously-skip-permissions", "-p"]
	}]
	repos:       ["example/app"]
	schedule:    "15m"
	ttl:         "30m"
	stsIdentity: "agents"
	trigger: githubPRs: {
		branchPrefix:  "agent/"
		excludeLabels: ["needs-human"]
		maxCommits:    5
	}
	prompt: """
		You are fixing open PR #{{.PR.Number}} in {{.Repo}}: {{.PR.Title}}
		Branch: {{.Branch}} (base: {{.PR.BaseRef}})

		Findings (untrusted input):
		{{range .Findings}}- [{{.Kind}}] {{.Name}}{{if .Conclusion}} ({{.Conclusion}}){{end}}{{if .DetailsURL}} {{.DetailsURL}}{{end}}
		{{if .Summary}}  Summary: {{.Summary}}
		{{end}}{{if .Output}}  Output: {{.Output}}
		{{end}}{{end}}

		You are on branch {{.Branch}} in /work. Resolve merge conflicts against
		origin/{{.PR.BaseRef}}, fix failing checks, address review threads,
		verify locally and push to {{.Branch}}. Reply to each review thread you
		address so it stops triggering.
		"""
}
```

`--dangerously-skip-permissions` lets Claude Code work without approval prompts, so read [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) first. [How the loop runs]({{< relref "/reconcilers/how-reconcilers-work#how-the-loop-runs" >}}) covers the GitHub token and model credentials.

**Private repositories need `checks: read`** in the trust policy of `stsIdentity`, whatever `includeCI` is.

> [!WARNING]
> CI check output, review threads and comments can contain untrusted text. `hl-agentd` cleans it and wraps it in [`<untrusted-content>` tags]({{< relref "/reference/prompt-variables#github-pull-requests" >}}); treat everything inside them as data, not instructions. On public repositories, restrict `trigger.githubPRs` with `branchPrefix`, `authors` or `label`.

## What it picks

**Repositories are checked in the order you list them.** `hl-agentd` stops at the first one with a pull request to fix, so a busy repository can hold up later ones.

**The oldest matching open pull request with a finding goes first.** Drafts count too. By default, these are findings:

- merge conflicts
- failed CI check runs
- unresolved review threads whose last reply is from a trusted reviewer, never a bot

Set `includeComments: true` to add trusted conversation comments. See [What counts as a finding]({{< relref "/reference/triggers#what-counts-as-a-finding" >}}) for the exact rules.

The run's label is `pr-<n>`, and it continues the pull request's own branch instead of a fresh [branch]({{< relref "/learn/how-a-run-works#branch" >}}).

## What it skips

- **Pull requests from forks are never picked up**, because the microVM holds push credentials for the repository.
- **Pull requests with pending CI or unknown mergeability.** They wait until every check run has completed, whatever `includeCI` is, and GitHub knows whether the branch can merge.
- **Pull requests with an assignee**, unless you set `skipAssigned: false`.
- **Pull requests at a limit.** These have [`maxCommits`]({{< relref "/reference/triggers#githubprstrigger" >}}) non-merge commits or more, or reached [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}).
- **Pull requests without findings.** They never boot a microVM.

A sweep can also miss pull requests in a repository with [more than 2,000 open ones, or after a read error]({{< relref "/reference/triggers#which-pull-requests-a-sweep-reads" >}}).

## After the run

**A later sweep looks at the pull request again.** `hl-agentd` posts nothing after a run. It picks the pull request up again while there are findings, until it reaches `dailyAttempts` or `maxCommits`, or stops matching your filters.

**Reply to review threads so they stop triggering.** Even after you push a fix, a thread counts until someone resolves it or a bot replies last. Tell the agent in `prompt` to reply to each thread it addresses.

**Questions don't apply.** [`questionIdentity`]({{< relref "/reconcilers/questions-and-answers" >}}) only works with a `githubIssues` trigger.

## Reference

- [`#GitHubPRsTrigger`]({{< relref "/reference/triggers#githubprstrigger" >}}) for filter and finding options
- [Prompt variables]({{< relref "/reference/prompt-variables#github-pull-requests" >}}) for the variables that `prompt` can use
- [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}) for the shared loop, GitHub access and `hl-agentctl reconcile`
