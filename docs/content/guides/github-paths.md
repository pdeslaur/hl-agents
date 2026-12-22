---
title: Walking Repository Paths
weight: 9
---

An agent can walk directories of a repository in rotation, skipping any directory whose files haven't changed since its last completed run. Use this for periodic code audits that shouldn't spend quota on unchanged code.

This agent audits one changed directory under `internal/` or `cmd/` every 6 hours and reconciles its findings into GitHub issues:

```cue
agents: "code-audit": {
	image:          "ghcr.io/example/agent-claude:latest"
	command:        ["claude", "--dangerously-skip-permissions", "-p"]
	repos:          ["example/app"]
	schedule:       "6h"
	ttl:            "30m"
	stsIdentity:    "audit-ro"
	issuesIdentity: "audit-issues"
	issues: {
		maxOpenIssues: 5
		labels:        ["needs-human"]
	}
	trigger: githubPaths: {
		paths: ["internal/*", "cmd/*"]
	}
	prompt: """
		Audit {{.Data.Path}} (tree {{.Data.TreeSHA}}) in {{.Repo}} on branch {{.Branch}}.
		{{if .Data.Prior}}
		Open findings from prior runs:
		{{range .Data.Prior}}- [{{.ID}}] {{.Title}}
		{{end}}{{end}}
		Write your current findings as JSON to $HL_AGENTS_FINDINGS_FILE.
		"""
}
```

## How a path is picked

At each sweep, `hl-agentd` reads each repository's default branch and recursive git tree from the GitHub API, before booting a microVM.

**Patterns match directories only.** Each entry in `paths` is an exact directory path (such as `"internal/dispatcher"` or `"."` for the repository root) or a single-segment `*` glob (such as `"internal/*"` or `"cmd/*"`). `*` doesn't cross `/`, and files aren't matched.

**Unchanged paths boot no microVM.** `hl-agentd` keeps the last completed tree SHA and timestamp for each `(repo, path)` in `<home>/state/paths/<agent>.json`. If a directory's current tree SHA matches the recorded one, `hl-agentd` skips it.

**Paths rotate oldest-first.** Among matching directories whose tree SHA changed (or that haven't run yet), `hl-agentd` picks the one completed longest ago. Never-run paths go first.

**Tree SHAs are recorded after a successful run and reconcile.** If the run fails, or if reading `findings.json` or reconciling issues fails, `hl-agentd` doesn't record the tree SHA so the path stays eligible for retry. Each path counts against [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) separately.

**Truncated trees fail the sweep.** If GitHub marks a repository's recursive tree response as truncated, `hl-agentd` fails the sweep instead of guessing which directories changed.

## File findings as GitHub issues

Set `issuesIdentity` to let `hl-agentd` reconcile an audit agent's findings into GitHub issues on the host.

**The microVM never holds `issues:write` credentials.** `hl-agentd` mints the `issuesIdentity` token on the host and never passes it into the microVM. `issuesIdentity` must differ from `stsIdentity` (which can be read-only, or omitted for public repositories).

1. Before booting the microVM, `hl-agentd` lists open managed issues for the chosen path (`hl:<agent>:<path>`) using `issuesIdentity`.
2. `hl-agentd` passes those open findings to the prompt as `.Data.Prior` and writes them to `/run/hl-agents/findings/prior.json`.
3. The microVM mounts a per-run findings folder at `/run/hl-agents/findings` and gets `HL_AGENTS_FINDINGS_FILE=/run/hl-agents/findings/findings.json`.
4. After the agent exits with status `0`, `hl-agentd` reads and validates `findings.json` on the host, reconciles GitHub issues, and records the path's tree SHA only after reconciliation succeeds.

**`findings.json` is an object with a `findings` array.** Each entry has a stable slug `id` (1–64 lowercase ASCII letters, digits, and hyphens), a single-line `title`, a `body`, and an optional `path`. Write `{"findings": []}` when a directory has no findings. The file is capped at 256 KiB and 50 findings; symlinks and non-regular files are rejected, and `@mentions` and HTML comments are neutralized.

**Filed issues carry only the labels you configure plus the managed label.** `hl-agentd` adds no default labels such as `needs-human` unless you list them in `issues.labels`. Labels added by humans on existing issues are preserved on update. Add `skip:<agent>` to an issue to opt it out of updates and automatic closes.

**Failed runs change nothing on GitHub.** If the agent exits non-zero, or doesn't write a valid `findings.json`, `hl-agentd` leaves existing issues untouched and skips recording the tree SHA.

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
