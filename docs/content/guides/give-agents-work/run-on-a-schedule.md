---
title: Run on a schedule
weight: 2
aliases:
  - /guides/run-on-a-schedule/
---

Set a [`schedule`]({{< relref "/reference/agent#agent" >}}) on an agent so `hl-agentd` runs it at a fixed interval without you starting each run. This guide assumes [What starts a run]({{< relref "/learn/what-starts-a-run" >}}).

## 1. Set `schedule` and `prompt`

Add `schedule` and `prompt` to the agent in CUE. Include [`stsIdentity`]({{< relref "/guides/configure-agents/let-an-agent-push" >}}) if the agent pushes branches or opens pull requests:

```cue
agents: "deps": {
	clis: [{
		image:   "ghcr.io/example/agent-claude:latest"
		command: ["claude", "-p"]
	}]
	prompt:      "Update the dependencies, run the tests and open a pull request."
	repos:       ["example/app"]
	stsIdentity: "agents"
	schedule:    "6h"
}
```

**`schedule` is a Go duration**, such as `"15m"`, `"6h"` or `"1h30m"`. There's no unit for days and no cron syntax.

**`hl check` doesn't validate durations.** With an invalid `schedule`, `hl-agentd` logs a warning and never starts the agent on its own.

**Use one repository per scheduled agent.** A schedule can't choose between several, so with more than one repository the run gets an empty `/work` and no GitHub token. To work across repositories or only run when there is work, use a [`reconciler`]({{< relref "/reconcilers/how-reconcilers-work" >}}) instead. An agent can't have both, and `hl check` refuses it.

**`hl-agentd` adds `prompt` to the end of `command`.** See [Prompt variables]({{< relref "/reference/prompt-variables#without-a-trigger" >}}) for the variables it can use.

## 2. Apply the config

Apply the agent on its own, or apply the whole fleet:

```bash
hl agent apply
```

`hl agent apply` reloads `hl-agentd` without restarting it and starts the schedule's first interval. `hl host apply` restarts `hl-agentd` and restarts every schedule's interval.

## 3. Test it right away

The first scheduled run starts one full interval after the schedule loads. To run the agent immediately using the same `prompt`, run [`hl-agentctl reconcile`]({{< relref "/reference/hl-agentctl#reconcile" >}}) on the host:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile deps -async
```

To change how often an agent can run, how long `hl-agentd` waits for it or how much of your subscription it may use, see [What limits a run]({{< relref "/learn/what-limits-a-run" >}}).
