---
title: GitHub issues
weight: 2
---

The GitHub issues reconciler picks open issues that match your filters, one at a time, and runs an agent on a new `agent/issue-<n>` branch so it can open a pull request.

This agent checks `example/app` every 15 minutes for open issues labeled `agent`:

```cue
agents: "issues": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "--dangerously-skip-permissions", "-p"]
	}]
	repos:       ["example/app"]
	schedule:    "15m"
	ttl:         "1h"
	stsIdentity: "agents"
	trigger: githubIssues: label: "agent"
	prompt: """
		You are working on issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}

		{{.Issue.Body}}

		You are on branch {{.Branch}}, in /work. Make the change and run the tests.
		Then commit, push the branch and open a pull request with `gh pr create`.
		Include "Closes #{{.Issue.Number}}" in its description.
		"""
}
```

`stsIdentity` mints the [GitHub token]({{< relref "/guides/let-an-agent-push" >}}) used to poll issues and push branches; mount model credentials with [`oauth`]({{< relref "/reference/configuration#oauthmount" >}}). `--dangerously-skip-permissions` lets Claude Code work without approval prompts, so read [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) first.

> [!WARNING]
> The issue's author can edit its title and body after you label it. `hl-agentd` reads them again at each sweep, so only label issues from people you trust with everything the agent can access, including its GitHub token.

## What it picks

**Repositories are checked in the order you list them.** `hl-agentd` stops at the first repository with an actionable issue, so a busy repository can hold up later ones even if their issues are older.

**Answered questions go first.** When [`questionIdentity`]({{< relref "/reconcilers/questions-and-answers" >}}) is set and you answered a question since the last sweep, that issue goes ahead of older ones as long as it still matches your filters.

**Otherwise, the oldest matching open issue goes first.** The run's label is `issue-<n>` and its branch is `agent/issue-<n>`.

**Pull requests are matched by branch name.** Only a pull request from `agent/issue-<n>` counts, even if another pull request mentions the issue. Tell the agent to push the branch it is on.

## What it skips

- **Issues with an open or merged pull request from `agent/issue-<n>`.** A merged pull request counts even if the issue stays open. A pull request closed without merging doesn't count, so the issue is picked again unless you close it or remove its label.
- **Blocked issues and parents with open sub-issues.** By default, `hl-agentd` skips issues with open "blocked by" dependencies or open sub-issues. Set [`includeBlocked: true`]({{< relref "/reference/configuration#githubissuestrigger" >}}) to include them.
- **Issues waiting on a question or out of attempts.** Issues with an unanswered [question]({{< relref "/reconcilers/questions-and-answers" >}}) and issues that reached [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) are skipped.
- **Issues past the 2,000-item limit.** Each sweep reads at most the oldest 2,000 open issues (and pull requests) matching `label` and the newest 2,000 open pull requests; see [`#GitHubIssuesTrigger`]({{< relref "/reference/configuration#githubissuestrigger" >}}).

## After the run

**A run that ends without a pull request is tried again.** A later sweep picks the issue up until it hits `dailyAttempts` or stops matching. Each attempt starts from a fresh [branch]({{< relref "/learn/how-a-run-works#branch" >}}) without earlier commits. Remove the label to stop retries.

**With `questionIdentity`, a stuck agent can ask one question.** Questions are off by default. When enabled, `hl-agentd` posts the question on the issue, skips it until you reply with `/answer`, and then starts a fresh run from a new clone with your answer in the issue's description instead of resuming the earlier session. See [Questions and answers]({{< relref "/reconcilers/questions-and-answers" >}}).

**Give each agent its own label.** Two agents with the same label on the same repository can pick the same issue. A run that outlives its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}) with `keepOpen: true` (the default) can also overlap with the next attempt.

## Reference

- [`#GitHubIssuesTrigger`]({{< relref "/reference/configuration#githubissuestrigger" >}}) for filter options (`label`, `excludeLabels`, `authors`, `any`, `includeBlocked`)
- [Write the prompt]({{< relref "/guides/github-issues#write-the-prompt" >}}) for the template fields available in `prompt`
- [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}) for the shared loop, GitHub access and `hl-agentctl reconcile`
