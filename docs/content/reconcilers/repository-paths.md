---
title: Repository paths
weight: 5
aliases:
  - /guides/github-paths/
---

The repository paths reconciler picks one folder that changed since its last audit and runs an agent on a fresh copy of the default branch to audit it.

This agent audits one changed folder under `internal/` or `cmd/` every 6 hours and reconciles its findings into GitHub issues:

```cue
agents: "code-audit": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "--dangerously-skip-permissions", "-p"]
	}]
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
		Audit {{.Data.Path}} in {{.Repo}} on branch {{.Branch}}.
		{{if .Data.Prior}}
		Open findings from earlier runs (reuse their id if still present):
		{{range .Data.Prior}}- [{{.ID}}] {{.Title}}
		{{end}}{{end}}
		Write your findings to $HL_AGENTS_FINDINGS_FILE as:
		{"findings": [{"id": "slug", "title": "...", "body": "...", "path": "optional"}]}
		Write {"findings": []} if there are no findings.
		"""
}
```

`stsIdentity` mints the [GitHub token]({{< relref "/guides/let-an-agent-push" >}}) used to read repository trees and clone code (read-only is enough, or omit it for public repositories); mount model credentials with [`oauth`]({{< relref "/reference/configuration#oauthmount" >}}). Filing issues is off by default: set `issuesIdentity` to a separate trust policy with `issues: write`. Its token stays on the host and never enters the microVM.

`hl-agentd` doesn't tell the agent the findings format, so include the JSON shape and ask it to reuse earlier `id`s in `prompt`. `--dangerously-skip-permissions` lets Claude Code work without approval prompts, so read [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) first.

## What it picks

**Patterns match folders only.** Each entry in `paths` is an exact folder path (such as `"internal/dispatcher"` or `"."` for the repository root) or a single-segment `*` glob (such as `"internal/*"`). `*` doesn't cross `/`, and files aren't matched.

**Folders are compared across every repository in `repos`.** Unlike the other reconcilers, `hl-agentd` checks all of the agent's repositories before choosing, so one busy repository doesn't hold up the rest.

**Never-audited folders go first, then the one audited longest ago.** Ties follow the order of `repos`, then of `paths`, then alphabetical by folder name. Each run works on a fresh copy of the repository's default branch.

## What it skips

- **Unchanged folders.** A folder counts as changed only when its content differs from its last completed audit. Changing `prompt` or `model` doesn't trigger another audit. Unchanged folders never boot a microVM.
- **Folders out of attempts.** Folders that reached [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) are skipped; attempts count per repository and folder.
- **Repositories with read errors.** If reading one repository fails, `hl-agentd` logs a warning and checks the rest. If GitHub truncates a repository's file tree, however, the whole sweep fails instead of guessing which folders changed.

## After the run

**An audit counts as completed once the run succeeds and its findings are filed.** A run succeeds when the agent exits with `0` or `hl-agentd` [closes its tab once it has finished]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}). Without `issuesIdentity`, `hl-agentd` records the audit right away and files nothing. If the run fails, existing issues stay untouched and the folder stays eligible for retry.

**Missing or invalid findings trigger a retry.** With `issuesIdentity`, if the run succeeds but `findings.json` is missing or fails validation, `hl-agentd` logs a warning, leaves existing issues untouched and doesn't record the audit, so a later sweep tries the folder again. The run itself still shows as `succeeded`.

**Findings reconcile into GitHub issues by `id`.** Before the run, `hl-agentd` passes open managed issues for that folder in `.Data.Prior` and `prior.json` so the agent can reuse their `id`s. After a successful run, `hl-agentd`:

1. Closes open managed issues whose `id` isn't in `findings.json`, with a comment.
2. Updates open managed issues whose `id` is still reported when the title or body changed. Only the managed label is updated, so labels you added stay and labels you removed stay removed.
3. Opens issues for newly reported findings, up to `issues.maxOpenIssues` (default `5` per folder). Findings over the limit aren't filed, and the audit is still recorded.

Filed issues carry the managed label `hl:<agent>:<path>` (shortened with a hash suffix if over 50 characters) plus any `issues.labels` set when the issue is created; `hl-agentd` adds no default labels.

**Add `skip:<agent>` and leave the issue open to opt it out.** `hl-agentd` won't update or close a skipped issue. It still counts toward `maxOpenIssues` and is still passed to the agent as an earlier finding. Closed issues aren't read, so if you close one and a later audit reports the same finding, `hl-agentd` opens another issue.

## Reference

- [`#GitHubPathsTrigger`]({{< relref "/reference/configuration#githubpathstrigger" >}}) and [`#Issues`]({{< relref "/reference/configuration#issues" >}}) for trigger and issue options (`paths`, `maxOpenIssues`, `labels`)
- [Guest files and variables]({{< relref "/reference/guest-files-and-variables#hl_agents_findings_file" >}}) for `/run/hl-agents/findings`, `findings.json` format and limits, `prior.json` and `HL_AGENTS_FINDINGS_FILE`
- [Prompt variables]({{< relref "/reference/prompt-variables#repository-paths" >}}) for the variables that `prompt` can use
- [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}) for the shared loop, GitHub access and `hl-agentctl reconcile`
