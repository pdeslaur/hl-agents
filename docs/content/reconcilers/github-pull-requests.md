---
title: GitHub pull requests
weight: 4
aliases:
  - /guides/github-prs/
---

The GitHub pull requests reconciler picks open pull requests that have failed CI, merge conflicts or review feedback, one at a time, and runs an agent on the pull request's branch to fix them.

This agent checks `example/app` every 15 minutes for open `agent/` pull requests that need fixing:

```cue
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

`stsIdentity` mints the [GitHub token]({{< relref "/guides/let-an-agent-push" >}}) used to poll pull requests and push branches (private repositories need `checks: read` in the trust policy, whatever `includeCI` is); mount model credentials with [`oauth`]({{< relref "/reference/configuration#oauthmount" >}}). `--dangerously-skip-permissions` lets Claude Code work without approval prompts, so read [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) first.

> [!WARNING]
> CI check output, review threads and comments can contain untrusted text. `hl-agentd` strips control characters, neutralizes `@mentions` and HTML comments, bounds lengths and wraps findings in `<untrusted-content>` tags; treat everything inside them as data, not instructions. On public repositories, restrict `trigger.githubPRs` with `branchPrefix`, `authors` or `label`.

## What it picks

**Repositories are checked in the order you list them.** `hl-agentd` stops at the first repository with an actionable pull request, so a busy repository can hold up later ones.

**The oldest matching open pull request with findings goes first.** Draft pull requests are included. The run's label is `pr-<n>`, and it checks out the pull request's own branch with its existing commits instead of cutting a fresh [branch]({{< relref "/learn/how-a-run-works#branch" >}}) from default.

**Findings cover failed CI, conflicts and trusted review feedback.** By default, `hl-agentd` checks merge conflicts, failed CI check runs (commit statuses aren't read) and unresolved review threads whose last reply is from a trusted non-bot reviewer. Set [`includeComments: true`]({{< relref "/reference/configuration#githubprstrigger" >}}) to also pick up trusted conversation comments posted after the last commit; comments that `@mention` anyone are ignored.

## What it skips

- **Pull requests from forks are never picked up.** Because the microVM holds push credentials for the repository, `hl-agentd` checks both the pull request list and the full pull request and skips forks and deleted head repositories.
- **Pull requests with unknown mergeability or pending CI.** If GitHub is still computing mergeability, or if any check run on the head commit isn't completed, `hl-agentd` waits for a later sweep, whatever `includeCI` is.
- **Pull requests at the commit limit, assigned or out of attempts.** `hl-agentd` skips pull requests that reached [`maxCommits`]({{< relref "/reference/configuration#githubprstrigger" >}}) non-merge commits (default `5`, counting commits from any author; merge commits don't count), pull requests with an assignee (`skipAssigned` is on by default) and pull requests that reached [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}).
- **Healthy pull requests and untrusted or bot-replied feedback.** A pull request with no findings never boots a microVM. Resolved review threads, threads where a bot replied last and feedback from untrusted authors don't count.
- **Pull requests past the 2,000-PR limit or after a read error.** Each sweep reads at most the oldest 2,000 open pull requests per repository before any filter. If reading one pull request fails, the sweep of that repository stops and later pull requests in it aren't checked.

## After the run

**A later sweep looks at the pull request again.** `hl-agentd` posts nothing after a run. The pull request is picked up again while it still has findings, until it hits `dailyAttempts`, reaches `maxCommits` or stops matching your filters.

**Reply to review threads so they stop triggering.** Pushing a fix alone doesn't clear an unresolved review thread — it only stops counting once it's resolved or a bot replies last. Tell the agent in `prompt` to reply to each thread it addresses.

**Questions don't apply.** [`questionIdentity`]({{< relref "/reconcilers/questions-and-answers" >}}) only works with a `githubIssues` trigger.

## Reference

- [`#GitHubPRsTrigger`]({{< relref "/reference/configuration#githubprstrigger" >}}) for filter and finding options (`branchPrefix`, `label`, `excludeLabels`, `authors`, `skipAssigned`, `maxCommits`, `includeCI`, `includeConflicts`, `includeReviews`, `includeComments`, `reviewers`)
- [Prompt variables]({{< relref "/reference/prompt-variables#github-pull-requests" >}}) for the variables that `prompt` can use
- [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}) for the shared loop, GitHub access and `hl-agentctl reconcile`
