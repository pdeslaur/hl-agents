---
title: How a run works
weight: 2
aliases:
  - /guides/finished-runs/
---

An unattended agent needs an isolated workspace, a branch to push to, a way for you to watch it and a clear end. A **run** is one execution of an agent from acceptance to cleanup, with its own label, clone, branch, microVM and Rex session.

Start a run from the host as the fleet user:

```bash
sudo -u agents /var/lib/hl-agents/bin/hl-agentctl run claude \
  -repo example/app -label fix-login
```

1. **Accept the run.** `hl-agentd` checks that the agent may use `example/app`, picks the first of its [`clis`]({{< relref "/reference/configuration#agent" >}}) that is under its `usageLimit`, then counts the run against [`dailyCap`]({{< relref "/reference/configuration#agent" >}}). If any check fails or no CLI has room, the run is refused.
2. **Mint a GitHub token.** With [`stsIdentity`]({{< relref "/reference/configuration#agent" >}}), `hl-agentd` mints a short-lived [GitHub token]({{< relref "/guides/let-an-agent-push" >}}) for `example/app`.
3. **Prepare the clone and branch.** `hl-agentd` updates a host-side bare mirror, creates the [clone](#clone) and checks out the [branch](#branch).
4. **Open the session and microVM.** `hl-agentd` opens a [Rex session](#session) named `fix-login` that starts the [microVM](#microvm) with `/work`, proxy settings and the token, if any.
5. **Wait for the run to end.** `hl-agentd` waits for the agent to exit, up to [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}), or closes a finished Claude Code session.
6. **Record and clean up.** `hl-agentd` records the run as `succeeded` or `failed`, removes the microVM and deletes the clone.

## Label

Every run gets a **label** that names its clone, branch and session. By default, it is `<agent>-<Unix timestamp>`, unless you pass `-label` or a reconciler sets one (such as `issue-16`). Labels for repository runs can't contain spaces, `/` or `\`.

**Two runs of the same agent can't share a label at once.** The second fails because the first holds the clone.

## Clone

Each run on a repository gets a fresh, self-contained **clone** mounted at `/work`. When the run ends or hits [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}), `hl-agentd` deletes the clone, so the agent must commit and push before then. [Transcripts]({{< relref "/guides/read-a-past-run" >}}) are kept.

**Two cases keep `/work`.** An [interactive run]({{< relref "/reference/http-api#interactive-runs" >}}) keeps its clone for 7 days after last use so you can resume it. A run with no repository gets an empty `/work` directory that isn't deleted.

## Branch

By default, `hl-agentd` creates `agent/<label>` from the repository's default branch, even if `agent/<label>` already exists on GitHub. Reusing a label starts without earlier commits, so GitHub can reject a normal push.

**A `githubPRs` reconciler checks out the pull request's existing branch instead.** See [GitHub pull requests]({{< relref "/reconcilers/github-pull-requests" >}}).

## MicroVM

Each run executes in its own KVM **microVM**, started from the agent's [`image`]({{< relref "/reference/configuration#cli" >}}) (pulled again if newer) in rootless Podman with `crun-krun`. It has its own kernel and routes egress through `hl-agents-proxy`. Podman removes it when the agent exits, and `hl-agentd` removes it when the session closes during a run or the run reaches its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}).

**Changes inside the microVM last for one run.** Anything written outside `/work` or the transcript folder — including an interactive sign-in — is removed with the microVM. Unattended agents need credentials mounted from the host with [`oauth`]({{< relref "/reference/configuration#oauthmount" >}}).

## Session

Each run lives in one [Rex](https://www.superlogical.com/rex/docs/what-is-rex) **session** named after its label, so you can watch the agent or type into it.

**A session closes 2 minutes after the agent finishes, by default.** Its output goes with it. Set [`keepOpen`]({{< relref "/reference/configuration#agent" >}}) to keep it open for longer, or to `"0s"` to close it right away. A run that reaches its [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}) always loses its session.

### Closing finished sessions

**When the CLI exits, the run ends.** `hl-agentd` records the result and removes the microVM and clone, so the agent can start its next run while you can still read the output. This is how Claude Code with `-p` and `agy` finish.

**Interactive Claude Code (without `-p`) doesn't exit when it finishes.** It counts as finished once it ends its turn with no background or scheduled tasks. The run only ends when `hl-agentd` closes the session, so the agent's next run waits until then. `hl-agentd` marks the run `succeeded`.

**Activity restarts the wait; being attached does not.** Sending a prompt or running a tool keeps the session open, but the Rex app attaches to every session, so `hl-agentd` can't tell if you're looking. Unsent input is lost when it closes.

**A run that asks a [question]({{< relref "/reconcilers/questions-and-answers" >}}) closes at once**, without waiting for `keepOpen`.

## Restarts

Agents keep working while `hl-agentd` restarts, such as for an update. When it starts again, and before it looks for work, it picks up each run whose session is still open: it closes the session when the agent is done, posts its question and records its result. [`ttl`]({{< relref "/learn/what-limits-a-run#time-limit" >}}) still counts from when the session opened, and no scheduled run of that agent starts in the meantime. You can keep working in an open interactive run.

**A session waiting for `keepOpen` still closes on time.** If its time passed while `hl-agentd` was down, it closes at the next start.

**The result can be lost with `keepOpen: "0s"`.** If the agent exits while `hl-agentd` is down, Rex doesn't keep its exit code. The run is recorded as `failed` with the error `result unknown`.

**Runs that can't be picked up are cleaned up.** `hl-agentd` closes the session, removes the microVM, deletes the clone and temporary files, and logs `run interrupted by a restart` with the agent, issue and reason. A reconciler finds the work again at a later sweep. This happens when:

- The session ended, such as when the host or the Rex server restarted.
- The run had no session yet, because it was still being set up.
- The agent is no longer in the fleet's config.

**A run that can't be cleaned up keeps its files.** `hl-agentd` tries again every minute, and starts no other run of that agent on the same label until it's done. Sessions that `hl-agentd` didn't start are never touched.
