---
title: How a run works
weight: 2
aliases:
  - /guides/finished-runs/
---

An unattended agent needs an isolated workspace, a branch to push to, a way for you to watch it and a clear end. A **run** is one execution of an agent, from acceptance to cleanup.

Start a run from the host as the fleet user:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude \
  -repo example/app -label fix-login
```

1. **Accept the run.** `hl-agentd` checks the agent's repositories and [limits]({{< relref "/learn/what-limits-a-run" >}}), and picks one of its [`clis`]({{< relref "/reference/agent#agent" >}}). If a check fails, the run is refused.
2. **Mint a GitHub token.** With [`stsIdentity`]({{< relref "/reference/agent#agent" >}}), the run gets a short-lived [GitHub token]({{< relref "/guides/configure-agents/let-an-agent-push" >}}).
3. **Prepare the files.** `hl-agentd` makes a [clone](#clone) of `example/app` and checks out a [branch](#branch).
4. **Start the agent.** `hl-agentd` opens a [Rex session](#session) named `fix-login`, which starts the [microVM](#microvm).
5. **Wait for the end.** The run ends when the agent exits, when `hl-agentd` [closes its tab](#closing-finished-sessions), or at its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}).
6. **Record and clean up.** `hl-agentd` records the run as `succeeded` or `failed`, removes the microVM and deletes the clone.

## Label

Every run has a **label**, such as `fix-login`, that names its clone and branch. Two runs of the same agent [can't share one at once]({{< relref "/reference/agent#labels-clones-and-branches" >}}).

## Clone

Each run on a repository gets a fresh **clone** at `/work`. `hl-agentd` deletes it when the run ends, so the agent must commit and push before then. [Transcripts]({{< relref "/guides/fix-problems/read-a-past-run" >}}) are kept. [Two kinds of run]({{< relref "/reference/agent#labels-clones-and-branches" >}}) keep `/work`.

## Branch

By default, the agent works on `agent/<label>`, a new **branch** from the repository's default branch. It [starts without earlier commits]({{< relref "/reference/agent#labels-clones-and-branches" >}}), even if you reuse a label. For a [pull request]({{< relref "/reconcilers/github-pull-requests" >}}), the agent works on its existing branch instead.

## MicroVM

Each run executes in its own KVM **microVM**, with its own kernel. Rootless Podman starts it from the agent's [`image`]({{< relref "/reference/agent#cli" >}}) with `crun-krun`.

**Changes inside the microVM last for one run.** Anything written outside `/work`, the transcript folder or the [conversations folder]({{< relref "/reference/http-api#post-interactive" >}}) of an interactive `agy` run is lost, including an interactive sign-in. Unattended agents need credentials mounted from the host with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}).

## Session

Each run has a tab in a [Rex](https://www.superlogical.com/rex/docs/what-is-rex) **session**, where you can watch the agent or type into it. Runs that [reconcilers]({{< relref "/reconcilers/how-reconcilers-work" >}}) start in the same repository share a session, and its first tab, **Overview**, lists them. See [Session names]({{< relref "/reference/agent#session-names" >}}) to find a run's session.

### Closing finished sessions

**A tab closes 2 minutes after its agent finishes, by default.** The tab's output goes with it. [When a tab closes]({{< relref "/reference/agent#when-a-tab-closes" >}}) says what counts as finished and how to keep it open. A shared session [closes]({{< relref "/reference/agent#when-a-shared-session-closes" >}}) an hour after its last run's tab did.

## Restarts

**Agents keep working while `hl-agentd` restarts**, such as for an update. When it starts again, it picks up the runs in progress. It cleans up after any that [can't be picked up]({{< relref "/reference/agent#after-a-restart" >}}).
