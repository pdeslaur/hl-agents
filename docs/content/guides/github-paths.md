---
title: Walking Repository Paths
weight: 9
---

An agent can walk directories of a repository in rotation, skipping any directory whose files haven't changed since its last completed run. Use this for periodic code audits that shouldn't spend quota on unchanged code.

This agent audits one changed directory under `internal/` or `cmd/` every 6 hours:

```cue
agents: "code-audit": {
	image:       "ghcr.io/example/agent-claude:latest"
	command:     ["claude", "--dangerously-skip-permissions", "-p"]
	repos:       ["example/app"]
	schedule:    "6h"
	ttl:         "30m"
	stsIdentity: "agents"
	trigger: githubPaths: {
		paths: ["internal/*", "cmd/*"]
	}
	prompt: """
		Audit {{.Data.Path}} (tree {{.Data.TreeSHA}}) in {{.Repo}} on branch {{.Branch}}.
		"""
}
```

## How a path is picked

At each sweep, `hl-agentd` reads each repository's default branch and recursive git tree from the GitHub API, before booting a microVM.

**Patterns match directories only.** Each entry in `paths` is an exact directory path (such as `"internal/dispatcher"` or `"."` for the repository root) or a single-segment `*` glob (such as `"internal/*"` or `"cmd/*"`). `*` doesn't cross `/`, and files aren't matched.

**Unchanged paths boot no microVM.** `hl-agentd` keeps the last completed tree SHA and timestamp for each `(repo, path)` in `<home>/state/paths/<agent>.json`. If a directory's current tree SHA matches the recorded one, `hl-agentd` skips it.

**Paths rotate oldest-first.** Among matching directories whose tree SHA changed (or that haven't run yet), `hl-agentd` picks the one completed longest ago. Never-run paths go first.

**Tree SHAs are recorded after a successful run.** If a run fails, its path stays eligible for retry, and each path counts against [`dailyAttempts`]({{< relref "/guides/schedules-and-quotas" >}}) separately.

**Truncated trees fail the sweep.** If GitHub marks a repository's recursive tree response as truncated, `hl-agentd` fails the sweep instead of guessing which directories changed.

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

See [Configuration]({{< relref "/reference/configuration#githubpathstrigger" >}}) for the schema reference.
