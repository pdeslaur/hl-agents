---
title: GitHub issues
weight: 2
aliases:
  - /guides/github-issues/
---

The GitHub issues reconciler picks open issues that match your filters, one at a time, and runs an agent on a new `agent/issue-<n>` branch so it can open a pull request.

This agent checks `example/app` every 15 minutes for open issues labeled `agent`:

```cue
sources: github: observerIdentity: "hl-agents-reader"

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

`--dangerously-skip-permissions` lets Claude Code work without approval prompts, so read [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) first. [How the loop runs]({{< relref "/reconcilers/how-reconcilers-work#how-the-loop-runs" >}}) covers the GitHub token and model credentials.

> [!WARNING]
> The issue's author can edit its title and body after you label it. `hl-agentd` reads them again at each sweep, so only label issues from people you trust with everything the agent can access, including its GitHub token.

## What it picks

1. **An issue whose question you answered** since the last sweep, if it still matches your filters. This needs [`questionIdentity`]({{< relref "/reconcilers/questions-and-answers" >}}).
2. **The oldest matching open issue** in the first repository that has one.

**Repositories are checked in the order you list them.** A busy repository can hold up later ones, even if their issues are older.

The run's label is `issue-<n>` and its branch is `agent/issue-<n>`.

## What it skips

- **Issues with an open or merged pull request from `agent/issue-<n>`.** A merged one counts even if the issue stays open. One closed without merging doesn't count, nor does one from another branch, so tell the agent to push the branch it is on.
- **Issues with open "blocked by" dependencies or open sub-issues.** Set [`includeBlocked: true`]({{< relref "/reference/triggers#githubissuestrigger" >}}) to pick them too.
- **Issues waiting on a question or out of attempts.** They have an unanswered [question]({{< relref "/reconcilers/questions-and-answers" >}}) or reached [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}).
- **Issues past the 2,000-item limit.** On a large repository, a sweep [doesn't read every issue]({{< relref "/reference/triggers#how-many-issues-a-sweep-reads" >}}).

## After the run

**A run that ends without a pull request is tried again.** A later sweep picks the issue up until it reaches `dailyAttempts` or stops matching. Each attempt starts from a fresh [branch]({{< relref "/learn/how-a-run-works#branch" >}}) without earlier commits. To stop retries, close the issue or remove its label.

**With `questionIdentity`, a stuck agent can ask one question.** `hl-agentd` posts it on the issue, where anyone who can read the issue can see it, and skips the issue until you reply with `/answer`. A fresh run then starts from a new clone, with your answer in the issue's description. Questions are off by default. See [Questions and answers]({{< relref "/reconcilers/questions-and-answers" >}}).

**Give each agent its own label.** Two agents with the same label on the same repository can pick the same issue.

## Reference

- [`#GitHubIssuesTrigger`]({{< relref "/reference/triggers#githubissuestrigger" >}}) for filter options
- [Prompt variables]({{< relref "/reference/prompt-variables#github-issues" >}}) for the variables that `prompt` can use
- [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}) for the shared loop, GitHub access and `hl-agentctl reconcile`
