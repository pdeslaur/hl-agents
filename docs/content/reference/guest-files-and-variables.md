---
title: Guest files and variables
weight: 5
---

`hl-agentd` exposes files, environment variables and MCP tools inside each run's microVM, and checks what the guest writes before acting on it.

## GitHub and proxy variables

A run gets these variables when the agent has a [`stsIdentity`]({{< relref "/reference/agent#agent" >}}) and the run has a repository. See [Let an agent push]({{< relref "/guides/configure-agents/let-an-agent-push" >}}) to set it up.

| Variable | Value |
|---|---|
| `GH_TOKEN` | The GitHub token |
| `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_0`, `GIT_CONFIG_VALUE_0` | Make Git sign in to `https://github.com` with `gh auth git-credential` |
| `GIT_AUTHOR_NAME`, `GIT_COMMITTER_NAME` | `hl-agents[bot]` |
| `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_EMAIL` | `hl-agents[bot]@users.noreply.github.com` |

**The token isn't in the host's process list.** `hl-agentd` passes it to Podman in a temporary file that only the fleet user and root can read, and deletes the file when the run ends.

Every run gets these, with or without a token:

| Variable | Value |
|---|---|
| `HTTP_PROXY`, `HTTPS_PROXY`, `http_proxy`, `https_proxy` | The address of the [egress proxy]({{< relref "/reference/security-limits#network" >}}) |
| `NO_PROXY`, `no_proxy` | `localhost,127.0.0.1` |
| `IS_SANDBOX` | `1` |

## MCP tools

| Tool | Runs that get it |
|---|---|
| [`ask_question`](#ask_question) | Issue runs, when [`questionIdentity`]({{< relref "/reference/agent#agent" >}}) is set on an agent with a `githubIssues` reconciler |
| [`report_findings`](#report_findings) | Audits, when [`issuesIdentity`]({{< relref "/reference/agent#agent" >}}) is set on an agent with a `githubPaths` reconciler |
| [`report_review`](#report_review) | Every run that a [`githubReviews`]({{< relref "/reference/reconcilers#githubreviewsreconciler" >}}) reconciler starts |

A run that you start by hand gets none of them.

### How the tool is served

`hl-agentd` mounts its own binary read-only in the microVM at `/run/hl-agents/bin/hl-agentd`. The agent CLI starts `hl-agentd mcp <tool>` from it as the `hl-agents` MCP server over stdio (stdin and stdout). The image needs nothing installed, and the server opens no network connection and never reaches the host.

If `hl-agentd` can't find its own binary, it logs a warning when it starts. Issue runs then can't ask questions, and audits with `issuesIdentity` and reviews don't start.

### How each CLI is configured

| `cli` | MCP server config | Permission | Prompt instructions |
|---|---|---|---|
| `"claude"` | `--mcp-config=…` | `--settings` allows `mcp__hl-agents__<tool>`, for a `command` with its own [`--permission-mode`]({{< relref "/reference/agent#settings-that-depend-on-cli" >}}) | `--append-system-prompt` |
| `"agy"` | Mounted read-only at `/root/.gemini/config/mcp_config.json` | `--settings` allows `mcp(hl-agents/<tool>)`; `command` must not pass `--settings` when `questionIdentity`, `issuesIdentity` or `checksIdentity` is set | Appended to the prompt |

## `ask_question`

Asks one question on the issue that the run works on. See [Questions and answers]({{< relref "/reconcilers/questions-and-answers" >}}) for how questions work end to end.

The instructions tell the agent when to ask, to ask one question only with options and a recommendation, to leave out secrets and private details, to stop after asking, and to follow decisions recorded under `## Decisions` on the next run.

**Claude Code stops right after the tool succeeds.** A `PostToolUse` hook in `--settings` exits it with `-p`, and stops the turn interactively.

### Input format

`ask_question` takes a JSON object with three required fields and no additional properties:

```json
{
  "question": "How should the config be shared with the guest?",
  "options": [
    "Mount the config folder read-only",
    "Bake it into the images",
    "Fetch it at startup"
  ],
  "recommendation": 2
}
```

| Field | Type | Rules |
|---|---|---|
| `question` | string | Non-empty after trimming whitespace; Markdown |
| `options` | list of strings | 2 to 5 items; each non-empty after trimming, at most 300 bytes, single line (no `\r` or `\n`) |
| `recommendation` | integer | Option number from `1` to the length of `options` |

The tool returns an error to the agent and writes nothing if any rule fails, if an unknown field is present, if the marshaled JSON is larger than 8 KiB (`8192` bytes), or if a question was already written in this run.

On a valid call, the tool writes `/run/hl-agents/question/question.json` through a temporary file in the same directory and renames it into place so `hl-agentd` never reads a half-written file.

## Question files and checks

`hl-agentd` mounts a fresh per-run question folder at `/run/hl-agents/question`, polls it every 10 seconds while the run is active, and checks it once more when the run ends. Only the first valid question of a run is posted, always on the issue the run started for.

### Watching

- **A valid `question.json` is posted right away.**
- **An invalid `question.json` does not end the watch.** `hl-agentd` logs a warning once and keeps watching, so a corrected `question.json` can still be posted.

### Host-side checks

Because the guest can write to `/run/hl-agents/question` directly without calling `ask_question`, `hl-agentd` treats `question.json` as untrusted and ignores a question if:

- the path is a symlink or anything other than a regular file
- the file is larger than 8 KiB (`8192` bytes) or is not valid UTF-8
- the file is not a single JSON object with only `question`, `options` and `recommendation` (with no trailing data), or fails any [`ask_question`](#input-format) rule
- any field contains the run's GitHub token

### Sanitizing

Before posting a question (and when recording an answered question in the issue description), `hl-agentd` sanitizes every field:

- Normalizes `\r\n` to `\n` and removes control characters and Unicode line/paragraph separators (`U+2028`, `U+2029`), keeping `\n` and `\t`.
- Escapes HTML character references to `@` (`&#64;`, `&#x40;`, `&commat;`) and inserts a zero-width space (`U+200B`) after `@` before ASCII letters or digits so mentions notify no one.
- Escapes `<!--` to `&lt;!--` so the text cannot hide Markdown or forge the hidden marker comment (`<!-- hl-agents question <nonce> -->`) that `hl-agentd` appends to identify its own comment.

If sanitizing leaves the question or any option empty, the question is rejected.

### Tab closing and run status

Once a question is posted, `hl-agentd` closes the tab right away without waiting for [`keepOpen`]({{< relref "/reference/agent#when-a-tab-closes" >}}) or `ttl`. A run whose question was posted is recorded as `succeeded`, whatever its exit code.

## How answers are read

Every 2 minutes, or every [`pollInterval`]({{< relref "/reference/fleet#githubsource" >}}) if that's shorter, at `hl-agentctl reconcile` and after an [event]({{< relref "/reference/http-api#post-events" >}}) for a comment, `hl-agentd` uses the `questionIdentity` token to read the comments posted after an open question. It takes the first one that starts with `/answer`, followed by a space or new line and an answer. The author must be an `OWNER`, `MEMBER` or `COLLABORATOR` of the repository.

For a question with three options, where option 2 is `Bake it into the images`:

| Comment | Result |
|---|---|
| `/answer 2 keep it small` | Recorded as `Option 2: Bake it into the images`, followed by `keep it small` |
| `/answer 2.`, `/answer option 2`, `/answer 7` or any other text | Recorded as written |
| `/answer: 2`, `/answers`, an empty `/answer`, or a comment that only quotes `/answer` | Ignored |

**The answer goes in the issue's description.** `hl-agentd` adds it under `## Decisions`, above the first collapsed `<details>` section. The question is copied from its comment as it reads at that moment, so edits to the comment count.

**Answers wait while the agent has as many runs as its [`concurrency`]({{< relref "/reference/agent#agent" >}}) allows.** While the agent is [paused]({{< relref "/learn/what-limits-a-run#pause" >}}), an answer is recorded, but its run waits.

**An issue holds one open question at most.** `hl-agentd` ignores another question on the issue until the first is answered or withdrawn. Only the agent that asked is paused on that issue.

## Host state and retried posts

`hl-agentd` stores open questions in `<stateDir>/questions/questions.json` (with the comment ID, URL, nonce and options) so they survive restarts. `hl-agentd` identifies each question's comment by its stored ID rather than the bot account, because other agents can share the same bot account.

If posting a question comment fails, `hl-agentd` keeps the question and retries when it next checks for answers, while the issue stays paused. Before creating a new comment, it lists comments since the question was created and looks for the hidden nonce marker so a post that succeeded despite an error is not duplicated. After 3 failed posts, the question is dropped and the issue is worked on again.

## `report_findings`

Reports all findings of an audit, which `hl-agentd` files as GitHub issues once the run succeeds. See [Repository paths]({{< relref "/reconcilers/repository-paths" >}}) to set it up.

The instructions tell the agent to report once the audit is done, also without findings, to reuse the `id` of an earlier finding, that open findings it leaves out are closed, and to leave out secrets and private details.

### Findings format

`report_findings` takes a JSON object with a required `findings` array, which is empty when there are no findings, and no additional properties:

```json
{
  "findings": [
    {
      "id": "unchecked-close-error",
      "title": "Ignore error from file.Close in Save",
      "body": "Explain the issue and how to fix it.",
      "path": "internal/store/save.go"
    }
  ]
}
```

| Field | Type | Rules |
|---|---|---|
| `id` | string | Required. 1 to 64 lowercase ASCII letters, digits and hyphens (`[a-z0-9][a-z0-9-]{0,63}`); cannot start with a hyphen; unique within the report |
| `title` | string | Required. Non-empty after [sanitizing](#sanitizing), single line (no `\n`), at most 256 bytes |
| `body` | string | Required. Non-empty after sanitizing, Markdown, at most 32 KiB (`32768` bytes) |
| `path` | string | Optional. Single line (no `\n`), at most 512 bytes |

A report has at most 50 findings, and is at most 256 KiB (`262144` bytes) as JSON.

**A report that breaks a rule returns an error to the agent, which can report again:**

```text
The findings weren't reported: finding "missing-lock" has an empty body
```

**The last valid report counts.** It replaces the ones before it, and an invalid one changes nothing.

On a valid call, the tool writes `/run/hl-agents/findings/findings.json` through a temporary file in the same directory and renames it into place.

## Findings files and checks

When `issuesIdentity` is configured on a `githubPaths` agent, `hl-agentd` mounts a fresh per-run folder read-write at `/run/hl-agents/findings` and removes it after the run ends. The `issuesIdentity` token is never passed to the microVM.

### `prior.json`

Before booting the microVM, `hl-agentd` writes `/run/hl-agents/findings/prior.json` with the open managed findings for the audited folder, in the same [format](#findings-format) as a report. Issues labeled `skip:<agent>` are included so the agent sees them as earlier findings.

### Host-side checks of findings

Because the guest can write to `/run/hl-agents/findings` directly without calling `report_findings`, `hl-agentd` treats `findings.json` as untrusted. One bad entry refuses the whole file. After a successful run, `hl-agentd` refuses `findings.json` if:

- the path is a symlink or anything other than a regular file
- the file is not valid UTF-8, or not a single JSON object (with no trailing data)
- it breaks any [`report_findings`](#findings-format) rule
- any finding's `title`, `body` or `path` contains the run's GitHub token

Before filing or updating issues, `hl-agentd` sanitizes `title`, `body` and `path` with the same [sanitizing rules](#sanitizing) as questions.

If the agent never reported, or `findings.json` is refused, `hl-agentd` logs a warning, leaves existing issues untouched and does not record the path audit so a later poll queues the folder again. The run itself still shows as `succeeded`.

### How findings become issues

A run [succeeds]({{< relref "/reference/agent#when-a-tab-closes" >}}) when the agent exits with `0`, or when `hl-agentd` closes its tab once it has finished. `hl-agentd` then compares the report with the folder's open managed issues by `id`, in this order:

1. **Close** issues whose `id` isn't in the report, with a comment.
2. **Update** issues whose `id` is still reported, if the title or body changed. Labels you added stay, and labels you removed stay removed.
3. **Open** issues for the other findings, until the folder has [`maxOpenIssues`]({{< relref "/reference/agent#issues" >}}) open ones. Findings over the limit aren't filed, and the audit is still recorded.

A new issue gets the managed label and any `issues.labels`. `hl-agentd` adds no other labels.

**Issues labeled `skip:<agent>` are left alone.** They aren't updated or closed, but count toward `maxOpenIssues`.

**Closed issues aren't read.** If a later audit reports the same finding, `hl-agentd` opens another issue.

**A failed run changes no issues.** The folder stays eligible for another audit. Without `issuesIdentity`, `hl-agentd` records the audit as soon as the run succeeds.

### Host state and managed labels

`hl-agentd` stores each agent's last completed folder tree SHA, the commit it was read from and timestamp in `<stateDir>/paths/<agent>.json`.

Filed issues carry the managed label `hl:<agent>:<path>` (`.` for the repository root); labels longer than 50 characters are shortened and suffixed with a 12-character hex hash. Each managed issue body ends with a hidden JSON comment (`<!-- hl-agents finding {...} -->`) that `hl-agentd` uses to match findings by `id`.

## `report_review`

Reports the review of a commit, which `hl-agentd` publishes as a [check]({{< relref "/reference/reconcilers#what-the-check-shows" >}}) once the run succeeds. See [Pull request reviews]({{< relref "/reconcilers/pull-request-reviews" >}}) to set it up.

The instructions tell the agent to report once the review is done, also without findings, to set `blocking` only for problems that must be fixed before the merge, not to report a review that it couldn't do, and to leave out secrets and private details.

### Review format

`report_review` takes a JSON object with a required `findings` array, which is empty when there are no findings, and no additional properties besides `summary`:

```json
{
  "summary": "The cache is not safe for concurrent use.",
  "findings": [
    {
      "title": "Lock the map in Set",
      "body": "Two requests can write to the map at the same time.",
      "path": "internal/cache/cache.go",
      "line": 42,
      "blocking": true
    }
  ]
}
```

| Field | Type | Rules |
|---|---|---|
| `summary` | string | Optional. Markdown, at most 2 KiB (`2048` bytes). Without it, the check counts the findings. |

Each entry in `findings` has these fields:

| Field | Type | Rules |
|---|---|---|
| `title` | string | Required. Non-empty after sanitizing, single line (no `\n`), at most 256 bytes |
| `body` | string | Required. Non-empty after sanitizing, Markdown, at most 32 KiB (`32768` bytes) |
| `path` | string | Optional. The file, from the repository's root. Single line (no `\n`), at most 512 bytes |
| `line` | integer | Optional. The line in the reviewed commit, `0` or more. It needs `path`, unless it's `0`, which is the same as leaving it out. |
| `blocking` | boolean | Optional, `false` by default. One blocking finding makes the check fail. |

A review has at most 200 findings, and is at most 256 KiB (`262144` bytes) as JSON.

**A review that breaks a rule returns an error to the agent, which can report again:**

```text
The review wasn't reported: finding 3 sets a line number without a path
```

**The last valid report counts.** It replaces the ones before it, and an invalid one changes nothing. If the agent never reports, the check ends as `neutral`.

**The check lists every finding, blocking ones first.** Text over GitHub's limit of 65,535 characters is cut off. The first 50 findings on lines that the pull request adds or changes also show next to those lines.

### Host-side checks of a review

`hl-agentd` mounts a fresh per-run folder read-write at `/run/hl-agents/review` and removes it after the run ends. On a valid call, the tool writes `findings.json` there. The [`checksIdentity`]({{< relref "/reference/agent#agent" >}}) token is never passed to the microVM.

Because the guest can write to that folder directly without calling `report_review`, `hl-agentd` treats `findings.json` as untrusted. One bad entry refuses the whole file, and the check ends as `neutral` with the reason. After a successful run, `hl-agentd` refuses the file if:

- the path is a symlink or anything other than a regular file
- the file is not valid UTF-8, or not a single JSON object (with no trailing data)
- it breaks any [`report_review`](#review-format) rule
- any text contains the run's GitHub token

`hl-agentd` sanitizes `summary`, `title`, `body` and `path` with the same [sanitizing rules](#sanitizing) as questions.
