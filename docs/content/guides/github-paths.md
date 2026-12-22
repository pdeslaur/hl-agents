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
| `.Data.Commit` | The commit the directory was compared at. The run's checkout can be newer |
| `.Data.PreviousCommit` | `.Data.Commit` of the directory's last completed run, empty when there is none |
| `.Data.Prior` | Open findings from prior runs (`[]Finding` with `.ID`, `.Title`, `.Body`, `.Path`), when `issuesIdentity` is set |

To show the agent only what changed, compare the two commits when there is a previous one:

```cue
prompt: """
	Check whether the docs still match {{.Data.Path}}.
	{{if .Data.PreviousCommit}}
	To see what changed since the last run:
	git diff {{.Data.PreviousCommit}}..{{.Data.Commit}} -- {{.Data.Path}}
	If git can't find the previous commit, read the whole folder.
	{{end}}
	"""
```

**A force push can remove the previous commit.** `git diff` then fails in the run's copy of the repository, so tell the agent what to do instead.

See [Configuration]({{< relref "/reference/configuration#githubpathstrigger" >}}) for the schema reference.
