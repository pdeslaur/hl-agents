---
title: Fixing Open Pull Requests
weight: 10
---

For how the GitHub pull requests reconciler picks pull requests, skips them and handles retries, see [GitHub pull requests]({{< relref "/reconcilers/github-pull-requests" >}}). For the shared reconciler loop and `hl-agentctl reconcile`, see [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}).

## Write the prompt

`prompt` is required when you set a `trigger`. For `githubPRs`, these template fields are available:

| Field | Value |
|---|---|
| `.Agent` | The agent's name |
| `.Repo` | The repository, such as `example/app` |
| `.Label` | The run's label, `pr-<number>` |
| `.Branch` | The PR's head branch name, such as `agent/issue-16` |
| `.PR.Number` | The pull request number |
| `.PR.Title` | The pull request title |
| `.PR.Body` | The pull request description |
| `.PR.HTMLURL` | The pull request URL on GitHub |
| `.PR.Author` | The GitHub username of the PR author |
| `.PR.Labels` | The list of labels on the PR |
| `.PR.HeadRef` | The head branch name |
| `.PR.HeadSHA` | The head commit SHA |
| `.PR.BaseRef` | The base branch name, such as `main` |
| `.PR.Draft` | Whether the PR is a draft |
| `.Findings` | List of actionable findings (`[]PRFinding`) |
| `.Data` | Trigger data (`*PRWork` with `.PR` and `.Findings`) |

Each entry in `.Findings` has:

| Field | Value |
|---|---|
| `.Kind` | `"ci_failure"`, `"merge_conflict"`, `"review_thread"`, or `"comment"` |
| `.Name` | Check run name, file path and line, comment author login (wrapped in `<untrusted-content>`), or `"merge-conflict"` |
| `.Conclusion` | For `ci_failure`: `"failure"`, `"timed_out"`, `"cancelled"`, or `"action_required"` |
| `.Summary` | Check title/summary, last review comment, PR comment (wrapped in `<untrusted-content>`), or conflict summary |
| `.Output` | Check output text, full multi-comment review thread, or long PR comment (wrapped in `<untrusted-content>`), when present |
| `.DetailsURL` | Link to the check run, last review comment, or PR comment on GitHub, when present |

See [Configuration]({{< relref "/reference/configuration#githubprstrigger" >}}) for the schema reference.
