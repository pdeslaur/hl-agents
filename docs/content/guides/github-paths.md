---
title: Walking Repository Paths
weight: 9
---

For how the repository paths reconciler picks folders, skips unchanged ones and reconciles findings into GitHub issues, see [Repository paths]({{< relref "/reconcilers/repository-paths" >}}). For the shared reconciler loop and `hl-agentctl reconcile`, see [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}).

## Write the prompt

`prompt` is required when you set a `trigger`. For `githubPaths`, these template fields are available:

| Field | Value |
|---|---|
| `.Agent` | The agent's name |
| `.Repo` | The repository, such as `example/app` |
| `.Label` | A stable, path-specific run label |
| `.Branch` | The repository's default branch, such as `main` |
| `.Data.Path` | The matched directory path, such as `internal/dispatcher` |
| `.Data.TreeSHA` | The directory's Git tree SHA |
| `.Data.Prior` | Open findings from prior runs (`[]Finding` with `.ID`, `.Title`, `.Body`, `.Path`), when `issuesIdentity` is set |

See [Configuration]({{< relref "/reference/configuration#githubpathstrigger" >}}) for the schema reference.
