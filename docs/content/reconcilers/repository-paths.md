---
title: Repository paths
weight: 6
aliases:
  - /guides/github-paths/
---

The repository paths reconciler picks one folder that changed since its last audit and runs an agent on a fresh copy of the default branch to audit it.

This agent audits one changed folder under `internal/` or `cmd/` every 6 hours and reconciles its findings into GitHub issues:

```cue
sources: github: observerIdentity: "hl-agents-reader"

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
		"""
}
```

`--dangerously-skip-permissions` lets Claude Code work without approval prompts, so read [What an agent can reach]({{< relref "/learn/what-an-agent-can-reach" >}}) first. [How the loop runs]({{< relref "/reconcilers/how-reconcilers-work#how-the-loop-runs" >}}) covers the GitHub token and model credentials.

**`stsIdentity` only needs to read here**, and you can omit it for public repositories.

**Filing issues is off by default.** To turn it on, set `issuesIdentity` to a separate trust policy with `issues: write`. Its token stays on the host and never enters the microVM.

**Your `prompt` doesn't need to explain how to report.** With `issuesIdentity`, `hl-agentd` gives the agent a [`report_findings`]({{< relref "/reference/guest-files-and-variables#report_findings" >}}) tool and instructions. If a finding breaks a rule, the tool tells the agent what is wrong, and it can report again.

## What it picks

**Patterns match folders, not files.** Each entry in `paths` is an exact folder, such as `"internal/dispatcher"` or `"."` for the repository root, or a pattern such as `"internal/*"`. `*` doesn't cross `/`.

**Never-audited folders go first, then the one audited longest ago.** `hl-agentd` compares folders [across all of the agent's `repos`]({{< relref "/reference/triggers#which-folder-goes-first" >}}), so a busy repository doesn't hold up the rest.

## What it skips

- **Unchanged folders.** Only a change to the folder's content since its last completed audit counts, not a new `prompt` or `model`. Unchanged folders never boot a microVM.
- **Folders out of attempts.** [`dailyAttempts`]({{< relref "/learn/what-limits-a-run#daily-attempts" >}}) counts per repository and folder.
- **Repositories that can't be read.** `hl-agentd` checks the others, but a file tree that GitHub truncates [fails the whole sweep]({{< relref "/reference/triggers#which-folder-goes-first" >}}).

## After the run

**An audit is complete once the run succeeds and its findings are filed.** Without `issuesIdentity`, nothing is filed and success is enough. If the run or the filing fails, a later sweep tries the folder again. The same goes for an audit that [never reports]({{< relref "/reference/guest-files-and-variables#host-side-checks-of-findings" >}}), which is not the same as reporting no findings.

**Findings become GitHub issues, matched by `id`.** `hl-agentd` closes issues that the audit no longer reports, updates those that changed and opens the rest, up to `issues.maxOpenIssues` per folder (default `5`). Findings over the limit aren't filed. See [How findings become issues]({{< relref "/reference/guest-files-and-variables#how-findings-become-issues" >}}) for each step and the labels.

**Add `skip:<agent>` and leave the issue open to opt it out.** `hl-agentd` won't update or close it, but it still counts toward `maxOpenIssues`. If you close an issue instead and a later audit reports the same finding, `hl-agentd` opens another one.

## Reference

- [`#GitHubPathsTrigger`]({{< relref "/reference/triggers#githubpathstrigger" >}}) and [`#Issues`]({{< relref "/reference/agent#issues" >}}) for trigger and issue options (`paths`, `maxOpenIssues`, `labels`)
- [Guest files and variables]({{< relref "/reference/guest-files-and-variables#report_findings" >}}) for the `report_findings` tool, its format and limits, how findings become issues, and `prior.json`
- [Prompt variables]({{< relref "/reference/prompt-variables#repository-paths" >}}) for the variables that `prompt` can use
- [How reconcilers work]({{< relref "/reconcilers/how-reconcilers-work" >}}) for the shared loop, GitHub access and `hl-agentctl reconcile`
