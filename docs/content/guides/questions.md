---
title: Questions on Issues
weight: 6
---

An agent that works on a GitHub issue can ask you one question on it, and wait for your answer. Use this when an agent gets stuck on a decision that's yours to make, so its question reaches you instead of staying in its terminal.

1. The agent asks one question with its `ask_question` tool, then stops.
2. `hl-agentd` posts it on the issue, and pauses the issue.
3. You reply with `/answer`, followed by your answer.
4. `hl-agentd` adds the answer to the issue's description, and starts a fresh run.

Questions are off by default. They work for an agent with a [`githubIssues` trigger]({{< relref "/reconcilers/github-issues" >}}), running Claude Code or `agy`.

## Turn on questions

1. Set `questionIdentity` on the agent, next to its `stsIdentity`. It must be a different identity:

   ```cue
   agents: "issues": {
   	image:            "ghcr.io/example/agent-claude:latest"
   	command:          ["claude", "--dangerously-skip-permissions", "-p"]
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

2. Add a trust policy for `questionIdentity` to the owner's `.github` repository, as for [`stsIdentity`]({{< relref "/guides/github-tokens#turn-on-tokens" >}}). Here it's `.github/chainguard/agents-questions.sts.yaml`:

   ```yaml
   issuer: https://spire.example.com
   subject: spiffe://lab.example.com/host/srv01/agents

   permissions:
     issues: write

   repositories:
     - app
   ```

3. Keep `issues: read` in the policy for `stsIdentity`. The microVM gets that token, so with `issues: write` the agent could post on issues itself.

4. Apply the host:

   ```bash
   hl host apply srv01
   ```

**The `questionIdentity` token stays on the host.** `hl-agentd` mints it to post the question, read the issue's comments and record the answer. The microVM never gets it.

**`hl check` refuses some settings.** `questionIdentity` can't be the same as `stsIdentity`, and it needs a `githubIssues` trigger.

## Ask a question

**Your prompt doesn't need to explain questions.** On each run on an issue, `hl-agentd` gives the agent an `ask_question` tool, and adds instructions to its system prompt. They tell the agent:

- when to ask, and to ask one question only
- to list the options and give its recommendation
- to leave out secrets and private details
- to stop once it has asked
- to follow the decisions in the issue's description on the next run

**The tool works on any image.** `hl-agentd` mounts its own binary read-only in the microVM at `/run/hl-agents/bin/hl-agentd`, and the CLI starts `hl-agentd mcp` from it as an MCP server. The image doesn't need anything installed. The server only talks to the CLI, over stdin and stdout: it opens no connection, and never reaches the host.

**`hl-agentd` configures the tool for the agent's `cli`:**

- For `cli: "claude"`, it adds `--mcp-config=…` to name the server, `--settings` to allow `mcp__hl-agents__ask_question` without `--dangerously-skip-permissions`, and `--append-system-prompt` with the instructions.
- For `cli: "agy"`, it mounts the MCP config read-only at `/root/.gemini/config/mcp_config.json`, adds `--settings` to allow `mcp(hl-agents/ask_question)`, and appends the instructions to the prompt. Don't pass `--settings` in `command` when `questionIdentity` is set.

**The tool checks the question.** It takes the question in Markdown, 2 to 5 options and the number of the option the agent recommends:

```json
{
  "question": "How should the config be shared with the guest?",
  "options": [
    "Mount the config folder read-only",
    "Bake it into the images",
    "Fetch it at startup"
  ],
  "recommendation": 2
}
```

It returns an error to the agent, and writes nothing, if:

- the question is empty
- it has fewer than 2 or more than 5 options
- an option is empty, longer than 300 bytes or has more than one line
- `recommendation` isn't the number of one of the options, counted from 1
- it has any other field
- the question is larger than 8 KiB as JSON
- the agent already asked in this run

Otherwise it writes the question to `/run/hl-agents/question/question.json`, in the run's question folder. It writes another file first and then renames it, so `hl-agentd` never reads it half-written.

`hl-agentd` posts it with the options numbered and the recommended one marked:

```markdown
**Question:** How should the config be shared with the guest?

1. Mount the config folder read-only
2. Bake it into the images (recommended)
3. Fetch it at startup

Reply with `/answer <number>` and any extra notes.
```

**The session ends once the agent has asked.** For Claude Code, `--settings` also adds a `PostToolUse` hook on `mcp__hl-agents__ask_question` that stops Claude Code right after the tool succeeds, without another tool call, so the agent doesn't push after asking; with `-p` it exits, and an interactive session stops its turn. For both Claude Code and `agy`, `hl-agentd` closes the session as soon as the question is posted, without waiting for [`closeAfter`]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}) or `ttl`. With `closeAfter: "off"`, the session stays open until the agent exits or reaches its `ttl`. Either way, a run whose question was posted is recorded as `succeeded`, whatever its exit code.

**Only the first question of a run is posted.** `hl-agentd` reads the question folder every 10 seconds while the run is going, and once more when it ends.

**The question goes on the run's issue, and nowhere else.** The issue is the one the run was started for. Nothing the agent writes can change it.

**`hl-agentd` checks the file again before posting it.** The agent can write to the question folder without the tool, so `hl-agentd` treats the file as untrusted. It ignores the question if:

- the file is a symlink, or anything else that isn't a regular file
- it's larger than 8 KiB, or isn't UTF-8 text
- it isn't a single JSON object with only `question`, `options` and `recommendation`
- it fails any of the tool's checks
- it contains the run's GitHub token, in any field

**Mentions and HTML comments are neutralized**, in every field. `hl-agentd` adds a zero-width space after each `@`, so the question can't notify anyone, and escapes each `<!--`, so it can't hide text. Control characters are removed.

**The comment says which agent asks.** It explains how to answer, and ends with a hidden line that `hl-agentd` uses to recognize it.

### Ask without options

An agent can also write a question in Markdown to the file `$HL_AGENTS_QUESTION_FILE` names, which is `/run/hl-agents/question/question.md`. Its instructions don't mention it. It's checked as `question.json` is, except for the JSON checks, and posted as it reads, without options.

**`question.json` is read before `question.md`.** If both are there and `question.json` is valid, `question.json` is posted. An invalid `question.json` is ignored, as if there were none. A `question.md` is posted while the run is going once `hl-agentd` reads the same text twice in a row, so write it to another file first and then rename it.

## Answer

Reply on the issue with a comment that starts with `/answer`, followed by your answer:

```text
/answer Option 1. Keep the old flag as an alias.
```

**Answer a question with options by its number.** `hl-agentd` records `/answer 2 keep it small` as the second option's text, followed by the rest of the answer:

```markdown
> Option 2: Bake it into the images
>
> keep it small
```

The number must come first, alone: `/answer 2.` or `/answer option 2` is recorded as you wrote it. So is a number that isn't one of the options, or any other answer.

**Only some people can answer.** `hl-agentd` only accepts an answer from the repository's owner, a member of its organization or a collaborator. GitHub calls these author associations `OWNER`, `MEMBER` and `COLLABORATOR`. It ignores other comments, so anyone else can discuss the question freely.

**The answer must come after the question.** Comments posted before it don't count, even if they start with `/answer`. If several comments answer it, the first one counts.

**`/answer` must start the comment.** A comment that only mentions it, or quotes it, doesn't count. An empty `/answer` doesn't either.

At the next sweep, `hl-agentd`:

1. adds the question and the answer to the issue's description, under a `## Decisions` heading
2. gives the issue a fresh set of `dailyAttempts`
3. starts a fresh run on the issue, before the other issues, if it still matches the trigger

**The answer goes in the visible part of the description.** `hl-agentd` adds the `## Decisions` heading if there isn't one, above the first collapsed `<details>` section. The rest of the description is kept as it is. The fresh run sees the decision in `{{.Issue.Body}}`.

**`dailyCap` and `usageLimit` still apply.** If the agent has used its runs for the day, the answer is recorded, and the run starts once quota allows it.

**The fresh run starts over.** It's a new run with a new clone, not the same conversation. Comments aren't in its prompt, so it learns the answer from the description.

## While a question is open

**The issue isn't retried.** Sweeps pass over it until the question is answered, the issue is closed or the question's comment is deleted. Other issues are worked on as usual.

**An issue has one open question at most.** If a run asks while the issue already has one, the new question is ignored.

**Restarting `hl-agentd` keeps the question.** Open questions are saved in `state/questions/questions.json`, with the comment's ID and the question's options. `hl-agentd` recognizes the comment by that ID, because the bot account it posts with can be shared by other agents.

**A post that fails is retried.** If GitHub doesn't accept the comment, the next sweep tries again, and the issue stays paused meanwhile. Before it does, it looks for the comment on the issue, so a post that succeeded despite the error isn't made twice. After 3 failures, the question is dropped and the issue is worked on again.

**You can withdraw a question.** Delete its comment, and the issue is worked on again at the next sweep. Closing the issue drops the question too.

**You can edit a question.** For instance, to remove a detail that shouldn't be public. The decision copies the question as it reads when it's answered.

> [!WARNING]
> Questions let an agent publish text on your issues, which are public on a public repository. An agent can include private code, logs or other details by mistake, and `hl-agentd` only refuses a question that contains the run's own GitHub token. Tell the agent what not to include, and turn questions on only for repositories where you accept that risk.
