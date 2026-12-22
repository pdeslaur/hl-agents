---
title: Working From GitHub Issues
weight: 3
---

For how the GitHub issues reconciler picks issues, skips them and handles retries, see [GitHub issues]({{< relref "/reconcilers/github-issues" >}}). For the shared reconciler loop and `hl-agentctl reconcile`, see [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}).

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

**Without `-p`, Claude Code opens an interactive session.** You can take it over in Rex. Once the agent is done, `hl-agentd` [closes the session]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}) once `keepOpen` has passed, unless you send it a prompt first, and the next run can start. With `-p`, Claude Code exits by itself, but it doesn't report a [usage limit]({{< relref "/guides/keep-part-of-your-subscription" >}}).
