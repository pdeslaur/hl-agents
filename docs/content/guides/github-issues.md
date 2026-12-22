---
title: Working From GitHub Issues
weight: 3
---

An agent can pick up GitHub issues that you label, one at a time, and open a pull request for each. Use this when you want to hand out work by writing issues.

This agent looks for open issues labeled `agent` every 15 minutes:

```cue
agents: "issues": {
	image:       "ghcr.io/example/agent-claude:latest"
	command:     ["claude", "--dangerously-skip-permissions", "-p"]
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

`stsIdentity` gives the agent the GitHub token it needs to push. It also needs `spiffe` on the fleet and a trust policy, as described in [GitHub Tokens]({{< relref "/guides/github-tokens" >}}). The agent needs credentials for its model too, such as a file mounted with [`oauth`]({{< relref "/reference/configuration#oauthmount" >}}).

`--dangerously-skip-permissions` lets Claude Code work without asking you to approve each step. The microVM then limits what it can do, so read the [Security Model]({{< relref "/security/security-model" >}}) first.

### Run the agent with `agy`

An agent can run the Antigravity CLI instead of Claude Code, so it works on a Google AI plan. Set `cli: "agy"`, end `command` with `-p` and mount the sign-in token with `oauth`:

```cue
agents: "issues": {
	cli:         "agy"
	image:       "ghcr.io/example/agent-agy:latest"
	command:     ["agy", "-p"]
	model:       "gemini-4-neon-medium" // or a Claude model, e.g. "claude-opus-5-5-medium"
	repos:       ["example/app"]
	schedule:    "15m"
	ttl:         "1h"
	stsIdentity: "agents"
	oauth: {
		hostPath:  "/var/lib/hl-agents/oauth/agy.json"
		guestPath: "/root/.gemini/antigravity-cli/antigravity-oauth-token-unified"
	}
	allowHosts: ["github.com", "*.github.com", "*.githubusercontent.com", "*.googleapis.com"]
	trigger: githubIssues: label: "agent"
	prompt: """
		You are working on issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}
		...
		"""
}
```

**`hl-agentd` runs `agy -p "<prompt>" --dangerously-skip-permissions`.** It adds `--model` when you set `model`. `--dangerously-skip-permissions` lets `agy` work without asking you to approve each step; the microVM then limits what it can do, so read the [Security Model]({{< relref "/security/security-model" >}}) first. Choose a mode instead by putting `--mode` before `-p` in `command`.

**Choose either a Gemini or a Claude model with `model`.** Run `agy models` to list model IDs and display names (such as `gemini-4-neon-medium`, `Orchestrator (Neon)`, `claude-opus-5-5-medium`, or `claude-sonnet-5-5-high`). Claude models on `agy` are served through Google's API, so they still only need `*.googleapis.com` in `allowHosts`. If you omit `model`, `agy` picks its default, and a Google [`usageLimit`]({{< relref "/guides/schedules-and-quotas#usage-limit" >}}) stops the agent whenever either quota group is over the limit.

**The run ends when `agy` exits.** `agy -p` exits once its work is done, so the session needs no [`closeAfter`]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}) to end.

**The sign-in token comes from the host.** Copy `~/.gemini/antigravity-cli/antigravity-oauth-token-unified` from a machine where you signed in to `agy`. `agy` also needs an empty `antigravity-oauth-token-unified-session` file next to it, which the image provides.

**`agy` agents support [`questionIdentity`]({{< relref "/guides/questions" >}}) and Google usage limits.** With `questionIdentity`, `hl-agentd` mounts the MCP config at `/root/.gemini/config/mcp_config.json`, allows `ask_question` via `--settings`, and appends the question instructions to the prompt. An `agy` agent's [usage limit]({{< relref "/guides/schedules-and-quotas#usage-limit" >}}) must use plan `"google"`.

## How an issue is picked

At each interval, `hl-agentd` does a sweep. It checks the agent's repositories in the order you list them, and stops at the first one with an issue to work on.

**The oldest issue goes first.** In a repository, `hl-agentd` picks the oldest open issue that has the label and no open or merged pull request from `agent/issue-<number>`. A busy repository can hold up the ones listed after it, even if their issues are older.

**Each sweep starts one run at most.** The run's label is `issue-<number>` and its branch is `agent/issue-<number>`. If the agent is already running, the sweep does nothing.

**The branch name matters.** `hl-agentd` only recognizes a pull request by its branch, so one from another branch doesn't count, even if it mentions the issue. Tell your agent to push the branch it's on.

**Blocked issues and parents with open sub-issues are skipped.** If an issue has open "blocked by" dependencies or open sub-issues on GitHub, `hl-agentd` passes over it until those blockers or sub-issues are closed. Set `includeBlocked: true` under `trigger.githubIssues` for agents (such as issue-polishing reconcilers) that should still run on blocked or parent issues.

**Very long backlogs stop at 2,000 items.** Each sweep reads up to 2,000 of the oldest open issues and pull requests with the label (20 pages of 100), and up to 2,000 of the newest open pull requests. For each issue it could pick, it also looks up the closed pull requests from that issue's branch. If all 2,000 are skipped or already have a pull request, later issues wait and `hl-agentd` logs a warning. If a repository has more than 2,000 open pull requests, an issue whose pull request is older than those can be picked again.

## Issues that are picked again

**A run that ends without a pull request is tried again.** The issue still matches, so a later sweep picks it up. This repeats for as long as the issue matches, and each attempt uses quota. Because the oldest issue goes first, one that keeps failing also holds up the others. Remove its label to stop it.

**A merged pull request counts even if the issue stays open.** Once a pull request from `agent/issue-<number>` is merged, the issue isn't picked again. A pull request closed without merging doesn't count, so its issue is picked again. Close the issue or remove its label.

**Each attempt starts over.** It gets a new clone of the default branch, without the commits of an earlier attempt. If that attempt pushed its branch, GitHub can reject a normal push to it.

**A run that outlives its `ttl` can overlap with the next attempt.** With `keepOpen: true` (the default), [`ttl`]({{< relref "/guides/schedules-and-quotas#time-limit" >}}) doesn't stop the microVM, so two agents can end up working on the same issue.

**Give each agent its own label.** Two agents with the same label on the same repository can pick the same issue.

## Write the prompt

`prompt` is required when you set a `trigger`. It's a Go [text/template](https://pkg.go.dev/text/template). `hl-agentd` fills it in and adds it to the end of `command`, as one argument.

| Field | Value |
|---|---|
| `.Agent` | The agent's name |
| `.Repo` | The repository, such as `example/app` |
| `.Label` | The run's label, such as `issue-16` |
| `.Branch` | The run's branch, such as `agent/issue-16` |
| `.Issue.Number` | The issue's number |
| `.Issue.Title` | The issue's title |
| `.Issue.Body` | The issue's description |
| `.Issue.HTMLURL` | The issue's address on GitHub |
| `.Issue.Author` | The GitHub username of whoever opened the issue. |
| `.Issue.Labels` | The list of the issue's labels. |
| `.Data` | The trigger's data. For `githubIssues`, it's the same as `.Issue`. |

`.Issue` and `.Data` are only set by a trigger. Comments on the issue aren't included.

**`hl check` only finds syntax errors.** A field that doesn't exist, such as `.Issue.State`, passes the check and then fails at each sweep, before a run starts. Try a new prompt with `hl-agentctl reconcile`.

**Without `-p`, Claude Code opens an interactive session.** You can take it over in Rex. Once the agent is done, `hl-agentd` [closes the session]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}) after `closeAfter`, unless you send it a prompt first, and the next run can start. With `-p`, Claude Code exits by itself, but it doesn't report a [usage limit]({{< relref "/guides/schedules-and-quotas#usage-limit" >}}).

> [!WARNING]
> The issue's author can edit its title and body after you label it. `hl-agentd` reads them again at each sweep, so the agent can get instructions you haven't seen. Only label issues from people you trust with everything the agent can access, including its GitHub token.

**An agent can ask before it's tried again.** With [`questionIdentity`]({{< relref "/guides/questions" >}}), a stuck agent can post one question on the issue. The issue is passed over until you answer it with `/answer`.

## Sweep now

`hl-agentctl reconcile` does a sweep right away, with the same rules:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile issues -async
```

With `-async`, it returns once it has started a run. Without it, it waits for the run to finish, and interrupting it has the same effect as [interrupting `run`]({{< relref "/guides/dispatching-runs#wait-for-a-run" >}}).

**`no actionable work` can also mean something went wrong.** The command prints it when no issue matches, but also when the agent is already running, or when `hl-agentd` couldn't mint a token or read a repository's issues. `hl-agentd` logs those errors as warnings.

**`reconcile` doesn't need a `schedule`.** An agent with a `trigger` and no `schedule` only looks for issues when you run this command.

**Without a `trigger`, `reconcile` always starts a run.** It uses the agent's `prompt` if there is one, so you can use it to try a scheduled agent.

## Access to GitHub

With `stsIdentity`, `hl-agentd` mints a token to read issues and pull requests, then another one for the run. The trust policy must allow both.

**Without `stsIdentity`, sweeps only work on public repositories.** They use GitHub's API without signing in, which has a low rate limit. The agent gets no token either, so it can't push unless you give it credentials another way.
