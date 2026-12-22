---
title: Work With an Agent Yourself
weight: 2
---

`hl agent run` gives you an agent in its own microVM, with a clone of your repository, in a Rex session on your machine. Use it for one-off work that you want to steer.

```bash
hl agent run claude --repo app
```

```text
claude-1797729120 is open in Rex, on example/app. Type /exit there to stop it.
Resume it with: hl agent run claude --resume claude-1797729120
```

## Before you start

- Your `hl` binary includes the hl-agents modules, as in [Installation]({{< relref "/getting-started/installation" >}}).
- The Rex app is running on your machine and is [connected to the agents' Rex server]({{< relref "/getting-started/your-first-agent#connect-to-the-rex-server" >}}).
- That server's label in `rex hosts` is `hl-agents`. For another label, set `HL_AGENTS_REX_HOST`.

`hl agent run` reaches `hl-agentd` through Rex, so it doesn't use SSH.

## Start a session

| Option | What it does |
|---|---|
| `--repo` | The repository to clone, with or without its owner. You can leave it out if the agent has only one. |
| `--label` | The name of the session and its branch, `agent/<label>` |
| `--resume` | Go back to the session with this label |

**The agent has to run Claude Code without `-p`.** Other agents don't have a session to type in.

## Stop and resume

**Type `/exit` to stop.** The microVM is deleted. The clone and the conversation are kept, including changes you didn't commit.

**Resume with the label:**

```bash
hl agent run claude --resume claude-1797729120
```

If the session is still open, this brings it to the front. Otherwise, it starts a new microVM with the same files and conversation. Programs you installed in the old microVM are gone.

**Forgot the label?** Resume any other name, and the error lists the ones you can resume.

## Limits

**A session ends at the agent's [`ttl`]({{< relref "/guides/schedules-and-quotas#time-limit" >}}), even while you're working.** You can resume it. Set a longer `ttl` on an agent you work with.

**GitHub access lasts an hour.** To get a new token, `/exit` and resume.

**An unused session is deleted after 7 days**, with its clone. Push what you want to keep.

**Each start and resume counts towards the agent's `dailyCap`.** Going back to an open session doesn't.
