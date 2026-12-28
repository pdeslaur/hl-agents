---
title: Work with an agent yourself
weight: 3
aliases:
  - /guides/interactive-runs/
---

`hl agent run` gives you an agent in its own microVM, with a clone of your repository, in a Rex session on your machine. Use it for one-off work that you want to steer.

```bash
hl agent run claude --repo app
```

```text
claude-1797729120 is open in Rex, on example/app. Type /exit there to stop it.
Resume it with: hl agent run claude --resume claude-1797729120
Select it in the Rex app.
```

**By default, you select the session in the Rex app yourself.** `hl agent run` can only bring it to the front if **Remote Control** is on in the app's [Settings > General > Client Info](https://www.superlogical.com/rex/docs/reference/mac-settings). That setting lets Rex and other clients perform actions in the app, not only `hl agent run`, and you don't need it to work with an agent.

## Before you start

- Your `hl` binary includes the hl-agents modules, as in [Install hl-agents]({{< relref "/guides/set-up/install-hl-agents" >}}).
- The Rex app is running on your machine and is [connected to the agents' Rex server]({{< relref "/guides/set-up/watch-runs-in-rex#connect-to-the-rex-server" >}}).
- That server's label in `rex hosts` is `hl-agents`. For another label, set `HL_AGENTS_REX_HOST`.

`hl agent run` reaches `hl-agentd` through Rex, so it doesn't use SSH.

## Start a session

| Option | What it does |
|---|---|
| `--repo` | The repository to clone, with or without its owner. You can leave it out if the agent has only one. |
| `--label` | The name of the session and its branch, `agent/<label>` |
| `--resume` | Go back to the session with this label |

**The agent has to run Claude Code or `agy` without `-p`.** With `-p`, there's no session to type in. For `agy`, the image also needs the [files that skip the first-run setup]({{< relref "/guides/configure-agents/use-agy#files-that-skip-the-first-run-setup" >}}).

**By default, the agent doesn't ask you for approval here either.** To get its prompts, set [`--permission-mode`]({{< relref "/reference/agent#settings-that-depend-on-cli" >}}) for Claude Code, or [`--mode`]({{< relref "/guides/configure-agents/use-agy#choose-what-agy-can-do-without-asking" >}}) for `agy`, in the agent's `command`.

## Stop and resume

**Type `/exit` to stop.** The microVM is deleted. The clone and the conversation are kept, including changes you didn't commit.

**Resume with the label:**

```bash
hl agent run claude --resume claude-1797729120
```

If the session is still open, this goes back to it: select it in the Rex app, unless Remote Control is on. Otherwise, it starts a new microVM with the same files and conversation. Programs you installed in the old microVM are gone.

**Forgot the label?** Resume any other name, and the error lists the ones you can resume.

## Limits

**A session ends at the agent's [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}), even while you're working.** You can resume it. Set a longer `ttl` on an agent you work with.

**GitHub access lasts an hour.** To get a new token, `/exit` and resume.

**An unused session is deleted after 7 days**, with its clone. Push what you want to keep.

**Each start and resume counts towards the agent's `rateLimits`.** Going back to an open session doesn't.
