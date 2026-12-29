---
title: Questions and answers
weight: 3
aliases:
  - /guides/questions/
---

An agent running the [GitHub issues]({{< relref "/reconcilers/github-issues" >}}) reconciler can ask you one question on an issue and wait for your answer. Use this when an agent can get stuck on a decision that's yours to make.

Questions are off by default. They work with Claude Code and `agy`.

## Turn on questions

1. Set `questionIdentity` on the agent, next to `stsIdentity`. It must differ from every agent's `stsIdentity`, and `hl check` refuses it without a `githubIssues` reconciler:

   ```cue
   sources: github: observerIdentity: "hl-agents-reader"

   agents: "issues": {
   	clis: [{
   		image:   "ghcr.io/example/agent-claude:latest"
   		command: ["claude", "--dangerously-skip-permissions", "-p"]
   	}]
   	repos:            ["example/app"]
   	stsIdentity:      "agents"
   	questionIdentity: "agents-questions"
   	reconciler: githubIssues: label: "agent"
   	prompt: """
   		You are working on issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}

   		{{.Issue.Body}}
   		"""
   }
   ```

2. Add a trust policy for `questionIdentity` to the owner's `.github` repository, as for [`stsIdentity`]({{< relref "/guides/configure-agents/let-an-agent-push#turn-on-tokens" >}}). Here it's `.github/chainguard/agents-questions.sts.yaml`:

   ```yaml
   issuer: https://spire.example.com
   subject: spiffe://lab.example.com/host/srv01/agents

   permissions:
     issues: write

   repositories:
     - app
   ```

3. Keep `issues: read` in the policy for `stsIdentity` so the microVM can't post on issues itself. Then apply the host:

   ```bash
   hl host apply srv01
   ```

**The `questionIdentity` token stays on the host.** The microVM never receives it.

> [!WARNING]
> Questions let an agent publish text on your issues, which are public on a public repository. An agent can include private code, logs or other details by mistake, and `hl-agentd` only refuses a question that contains the run's own GitHub token. Tell the agent what not to include, and turn questions on only for repositories where you accept that risk.

## What a question looks like

`hl-agentd` gives the agent an [`ask_question`]({{< relref "/reference/guest-files-and-variables#ask_question" >}}) tool and instructions, so your prompt doesn't need to explain questions. When the agent asks, `hl-agentd` posts a comment on the issue and [closes the tab]({{< relref "/reference/agent#when-a-tab-closes" >}}):

```markdown
**The `issues` agent has a question about this issue.** A collaborator can answer it with a comment that starts with `/answer`, followed by the answer. The agent won't work on this issue until then.

**Question:** How should the config be shared with the guest?

1. Mount the config folder read-only
2. Bake it into the images (recommended)
3. Fetch it at startup

Reply with `/answer <number>` and any extra notes.
```

**The agent skips the issue until you answer.** Other agents can still work on it. An issue holds one open question at most.

**You can edit or withdraw a question.** Edit the comment to remove anything that shouldn't be public. To withdraw the question, delete the comment and the agent works on the issue again later. Closing the issue withdraws it too.

## Answer a question

Reply on the issue with a comment that starts with `/answer`, followed by an option number, your own words or both:

```text
/answer 2 keep it small
```

See [How answers are read]({{< relref "/reference/guest-files-and-variables#how-answers-are-read" >}}) for the forms that count.

**Only collaborators can answer.** The first valid answer from the repository's owner, an organization member or a collaborator counts.

**Answers are read every 2 minutes**, or every [`pollInterval`]({{< relref "/reference/fleet#githubsource" >}}) if that's shorter, while the agent isn't running. [`hl-agentctl reconcile`]({{< relref "/reconcilers/how-reconcilers-work#sweep-now" >}}) reads them too. With [events]({{< relref "/reference/http-api#post-events" >}}) for comments, an answer is read within seconds, or right after the agent's run. `hl-agentd` then:

1. Adds the question and answer to the issue's description under `## Decisions`.
2. Gives the issue a fresh set of [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}).
3. Starts a fresh run from a new clone ahead of other issues, if the issue still matches the reconciler and once a [pause]({{< relref "/learn/what-limits-a-run#pause" >}}), [`rateLimits`]({{< relref "/learn/what-limits-a-run#rate-limits" >}}) and [`usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}) allow it.

## Reference

- [Guest files and variables]({{< relref "/reference/guest-files-and-variables" >}}) for the `ask_question` tool format, CLI setup, file checks, sanitizing, answers, `questions.json` and retried posts
- [`#Agent`]({{< relref "/reference/agent#agent" >}}) for `questionIdentity`
