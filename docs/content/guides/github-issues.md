---
title: Working From GitHub Issues
weight: 3
---

For how the GitHub issues reconciler picks issues, skips them and handles retries, see [GitHub issues]({{< relref "/reconcilers/github-issues" >}}). For the shared reconciler loop and `hl-agentctl reconcile`, see [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}).

## Run the agent with `agy`

An agent can run the Antigravity CLI instead of Claude Code, so it works on a Google AI plan. Set `cli: "agy"`, end `command` with `-p` and mount the sign-in token with `oauth`:

```cue
agents: "issues": {
	clis: [{
		cli:     "agy"
		image:   "ghcr.io/example/agent-agy:latest"
		command: ["agy", "-p"]
		model:   "gemini-neon-medium" // or a Claude model, e.g. "claude-opus"
		oauth: {
			hostPath:  "/var/lib/hl-agents/oauth/agy.json"
			guestPath: "/root/.gemini/antigravity-cli/antigravity-oauth-token-unified"
		}
	}]
	repos:       ["example/app"]
	schedule:    "15m"
	ttl:         "1h"
	stsIdentity: "agents"
	allowHosts:  ["github.com", "*.github.com", "*.githubusercontent.com", "*.googleapis.com"]
	trigger: githubIssues: label: "agent"
	prompt: """
		You are working on issue #{{.Issue.Number}} in {{.Repo}}: {{.Issue.Title}}
		...
		"""
}
```

**`hl-agentd` runs `agy -p "<prompt>" --dangerously-skip-permissions`.** It adds `--model` when you set `model`. `--dangerously-skip-permissions` lets `agy` work without asking you to approve each step; the microVM then limits what it can do, so read [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) first. Choose a mode instead by putting `--mode` before `-p` in `command`.

**Choose either a Gemini or a Claude model with `model`.** A name without its version, such as `gemini-neon-medium` or `claude-opus`, [follows the latest model]({{< relref "/reference/configuration#models" >}}). Run `agy models` to list full IDs and display names, which stay fixed. Claude models on `agy` are served through Google's API, so they still only need `*.googleapis.com` in `allowHosts`. If you omit `model`, `agy` picks its default, and a Google [`usageLimit`]({{< relref "/guides/schedules-and-quotas#usage-limit" >}}) stops the agent whenever either quota group is over the limit.

**The run ends when `agy` exits.** `agy -p` exits once its work is done, so the session needs no [`closeAfter`]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}) to end.

**The sign-in token comes from the host.** Copy `~/.gemini/antigravity-cli/antigravity-oauth-token-unified` from a machine where you signed in to `agy`. `agy` also needs an empty `antigravity-oauth-token-unified-session` file next to it, which the image provides.

**`agy` agents support [`questionIdentity`]({{< relref "/reconcilers/questions-and-answers" >}}) and Google usage limits.** With `questionIdentity`, `hl-agentd` mounts the MCP config at `/root/.gemini/config/mcp_config.json`, allows `ask_question` via `--settings`, and appends the question instructions to the prompt. An `agy` agent's [usage limit]({{< relref "/guides/schedules-and-quotas#usage-limit" >}}) must use plan `"google"`.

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
