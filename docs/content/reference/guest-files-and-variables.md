---
title: Guest files and variables
weight: 5
---

`hl-agentd` exposes files, environment variables and MCP tools inside each run's microVM, and checks what the guest writes before acting on it.

For the GitHub token, Git identity, egress proxy and `IS_SANDBOX` environment variables, see [What the microVM receives]({{< relref "/guides/github-tokens#what-the-microvm-receives" >}}).

## `ask_question`

When [`questionIdentity`]({{< relref "/reference/configuration#agent" >}}) is set on an agent with a `githubIssues` trigger, `hl-agentd` gives each issue run the `ask_question` MCP tool. See [Questions and answers]({{< relref "/reconcilers/questions-and-answers" >}}) for how questions work end to end.

### How the tool is served

`hl-agentd` mounts its own binary read-only in the microVM at `/run/hl-agents/bin/hl-agentd`. The agent CLI starts `hl-agentd mcp` from it as the `hl-agents` MCP server over stdio (stdin and stdout). The image needs nothing installed, and the server opens no network connection and never reaches the host.

### How each CLI is configured

| `cli` | MCP server config | Permission & hooks | Prompt instructions |
|---|---|---|---|
| `"claude"` | `--mcp-config=…` | `--settings` allows `mcp__hl-agents__ask_question` without `--dangerously-skip-permissions` and adds a `PostToolUse` hook on `mcp__hl-agents__ask_question` that stops Claude Code right after the tool succeeds (exiting with `-p`, stopping the turn interactively) | `--append-system-prompt` |
| `"agy"` | Mounted read-only at `/root/.gemini/config/mcp_config.json` | `--settings` allows `mcp(hl-agents/ask_question)`; `command` must not pass `--settings` when `questionIdentity` is set | Appended to the prompt |

The instructions tell the agent when to ask, to ask one question only with options and a recommendation, to leave out secrets and private details, to stop after asking, and to follow decisions recorded under `## Decisions` on the next run.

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

## `HL_AGENTS_QUESTION_FILE`

Set on issue runs when [`questionIdentity`]({{< relref "/reference/configuration#agent" >}}) is configured. Its value is `/run/hl-agents/question/question.md`.

An agent can write a plain Markdown question without options to this path (the default instructions do not mention it). The `questionIdentity` token is never passed to the microVM.

## Question files and checks

`hl-agentd` mounts a fresh per-run question folder at `/run/hl-agents/question`, polls it every 10 seconds while the run is active, and checks it once more when the run ends. Only the first valid question of a run is posted, always on the issue the run started for.

### Precedence and watching

- **`question.json` is checked before `question.md`.** A valid `question.json` is posted right away.
- **An invalid `question.json` does not end the watch.** `hl-agentd` logs a warning once and keeps watching, so a corrected `question.json` or a `question.md` can still be posted.
- **`question.md` requires two identical reads while the run is active** (or one read after the run ends), so write it to a temporary file and rename it.
- **An unreadable `question.md` ends the watch for that run.** If reading `question.md` fails (for example, because it is larger than 8 KiB, not a regular file, or not valid UTF-8), `hl-agentd` ignores it and stops watching for the rest of the run.

### Host-side checks

Because the guest can write to `/run/hl-agents/question` directly without calling `ask_question`, `hl-agentd` treats both files as untrusted and ignores a question if:

- the path is a symlink or anything other than a regular file
- the file is larger than 8 KiB (`8192` bytes) or is not valid UTF-8
- for `question.json`, the file is not a single JSON object with only `question`, `options` and `recommendation` (with no trailing data), or fails any [`ask_question`](#input-format) rule
- any field contains the run's GitHub token

### Sanitizing

Before posting a question (and when recording an answered question in the issue description), `hl-agentd` sanitizes every field:

- Normalizes `\r\n` to `\n` and removes control characters and Unicode line/paragraph separators (`U+2028`, `U+2029`), keeping `\n` and `\t`.
- Escapes HTML character references to `@` (`&#64;`, `&#x40;`, `&commat;`) and inserts a zero-width space (`U+200B`) after `@` before ASCII letters or digits so mentions notify no one.
- Escapes `<!--` to `&lt;!--` so the text cannot hide Markdown or forge the hidden marker comment (`<!-- hl-agents question <nonce> -->`) that `hl-agentd` appends to identify its own comment.

If sanitizing leaves the question or any option empty, the question is rejected.

### Session closing and run status

Once a question is posted, `hl-agentd` closes the session right away without waiting for [`closeAfter`]({{< relref "/learn/how-a-run-works#closing-finished-sessions" >}}) or `ttl`. With `closeAfter: "off"`, the session stays open until the agent exits or reaches `ttl`. Either way, a run whose question was posted is recorded as `succeeded`, whatever its exit code.

## Host state and retried posts

`hl-agentd` stores open questions in `<stateDir>/questions/questions.json` (with the comment ID, URL, nonce and options) so they survive restarts. `hl-agentd` identifies each question's comment by its stored ID rather than the bot account, because other agents can share the same bot account.

If posting a question comment fails, `hl-agentd` keeps the question and retries at the next sweep while the issue stays paused. Before creating a new comment, it lists comments since the question was created and looks for the hidden nonce marker so a post that succeeded despite an error is not duplicated. After 3 failed posts, the question is dropped and the issue is worked on again.
