---
title: Questions and answers
weight: 3
aliases:
  - /guides/questions/
---

An agent running the [GitHub issues]({{< relref "/reconcilers/github-issues" >}}) reconciler can ask you one question on an issue and wait for your answer. Use this when an agent gets stuck on a decision that's yours to make, so its question reaches you instead of staying in its terminal.

Questions are off by default. They work with Claude Code and `agy`.

## Turn on questions

1. Set `questionIdentity` on the agent, next to `stsIdentity`. It must differ from `stsIdentity`, and `hl check` refuses it without a `githubIssues` trigger:

   ```cue
   agents: "issues": {
   	clis: [{
   		image:   "ghcr.io/example/agent-claude:latest"
   		command: ["claude", "--dangerously-skip-permissions", "-p"]
   	}]
   	repos:            ["example/app"]
   	schedule:         "15m"
   	stsIdentity:      "agents"
   	questionIdentity: "agents-questions"
   	trigger: githubIssues: label: "agent"
   	prompt: """
   		You are working on issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}

   		{{.Issue.Body}}
   		"""
   }
   ```

2. Add a trust policy for `questionIdentity` to the owner's `.github` repository, as for [`stsIdentity`]({{< relref "/guides/let-an-agent-push#turn-on-tokens" >}}). Here it's `.github/chainguard/agents-questions.sts.yaml`:

   ```yaml
   issuer: https://spire.example.com
   subject: spiffe://lab.example.com/host/srv01/agents

   permissions:
     issues: write

   repositories:
     - app
   ```

3. Keep `issues: read` in the policy for `stsIdentity` so the microVM cannot post on issues itself, then apply the host:

   ```bash
   hl host apply srv01
   ```

**The `questionIdentity` token stays on the host.** `hl-agentd` mints it to post the question, read comments and record the answer. The microVM never receives it.

> [!WARNING]
> Questions let an agent publish text on your issues, which are public on a public repository. An agent can include private code, logs or other details by mistake, and `hl-agentd` only refuses a question that contains the run's own GitHub token. Tell the agent what not to include, and turn questions on only for repositories where you accept that risk.

## What a question looks like

`hl-agentd` gives the agent an [`ask_question`]({{< relref "/reference/guest-files-and-variables#ask_question" >}}) tool and adds instructions to its prompt, so your prompt doesn't need to explain questions. When the agent asks, `hl-agentd` posts a comment on the issue, closes the session (unless [`closeAfter`]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}) is `"off"`), and skips the issue on later sweeps:

```markdown
**The `issues` agent has a question about this issue.** A collaborator can answer it with a comment that starts with `/answer`, followed by the answer. The agent won't work on this issue until then.

**Question:** How should the config be shared with the guest?

1. Mount the config folder read-only
2. Bake it into the images (recommended)
3. Fetch it at startup

Reply with `/answer <number>` and any extra notes.
```

**An issue holds one open question at most.** Another question while one is open is ignored. An open question pauses only the agent that asked it.

**You can edit or withdraw a question.** Edit the comment to remove anything that shouldn't be public; the recorded decision copies the comment as it reads when answered. Delete the comment, or close the issue, to withdraw the question so the issue is worked on again at the next sweep.

## Answer a question

Reply on the issue with a comment that starts with `/answer`, followed by a space or new line and your answer:

```text
/answer 2 keep it small
```

**Use the option number first, alone.** `/answer 2 keep it small` is recorded as `Option 2: Bake it into the images`, followed by `keep it small`. `/answer 2.`, `/answer option 2`, an out-of-range number, or any other text is recorded as written. `/answer: 2`, `/answers`, an empty `/answer`, and comments that only quote `/answer` are ignored.

**Only collaborators can answer.** `hl-agentd` accepts comments from repository `OWNER`, `MEMBER`, or `COLLABORATOR` accounts posted after the question. If several valid comments answer it, the first one counts.

**Answers are read at the next sweep**, from a [`schedule`]({{< relref "/learn/what-starts-a-run#schedules" >}}) or [`hl-agentctl reconcile`]({{< relref "/reconcilers/how-reconcilers-work#sweep-now" >}}). A sweep does nothing while the agent is running, and scheduled sweeps also wait while the agent is paused. When `hl-agentd` reads the answer, it:

1. Adds the question and answer to the issue's description under `## Decisions`, above the first collapsed `<details>` section.
2. Gives the issue a fresh set of [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}).
3. Starts a fresh run from a new clone ahead of other issues, once [`dailyCap`]({{< relref "/learn/what-limits-a-run#daily-cap" >}}) and [`usageLimit`]({{< relref "/learn/what-limits-a-run#usage-limit" >}}) allow it and as long as the issue still matches the trigger.

## Reference

- [Guest files and variables]({{< relref "/reference/guest-files-and-variables" >}}) for the `ask_question` tool format, CLI setup, file checks, `HL_AGENTS_QUESTION_FILE`, sanitizing, `questions.json` and retried posts
- [`#Agent`]({{< relref "/reference/configuration#agent" >}}) for `questionIdentity`
