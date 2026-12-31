# Architecture

How the parts of hl-agents fit together, for people and agents who change the code. Read it to find the folder to open, and the word to use. The [docs site](https://pdeslaur.github.io/hl-agents/) explains how to use hl-agents.

## From work to outcome

`hl-agentd` runs on the host. It polls GitHub for all agents, reads what events name, and keeps what it finds in a queue until each agent can run:

```mermaid
flowchart TD
    D[Shared poller, once per pollInterval] --> Q[(Queue)]
    E[Events, from the event socket] -->|go before polled work| Q
    F[Answered questions] -->|go first| Q
    Q --> W{Can the agent run now?}
    W -->|no, try later| Q
    W -->|yes| T{Does the item still need work?}
    T -->|no| N[Drop it]
    T -->|not ready yet| Q
    T -->|yes| P[Render the prompt]
    C1[hl-agentctl reconcile] --> X{Does the reconciler find a work item?}
    X -->|no| N1[Nothing to do]
    X -->|yes| P
    S[Schedule] --> P
    P --> L{Are the settings valid, and is the agent under its limits?}
    H[hl-agentctl run, or hl agent run] --> L
    L -->|no| R[Refuse the run]
    L -->|yes| U[Set up: token, clone, Before hook, command]
    U -->|a step fails| A
    U -->|ready| M[Run the CLI in a microVM, while the Watch hook looks on]
    M --> A[After hook]
    A --> O[Record the outcome]
    O --> C[Clean up]
```

| Step | Package |
|---|---|
| Accept events, on a socket of their own | [`internal/dispatcher`](../internal/dispatcher), which hands them to [`internal/discovery`](../internal/discovery) and looks for answers after a comment |
| Read the repositories, and queue what each reconciler matches | [`internal/discovery`](../internal/discovery), into [`internal/workqueue`](../internal/workqueue) |
| Decide when to run, and check the limits | [`internal/dispatcher`](../internal/dispatcher), with counts from [`internal/quota`](../internal/quota) and [`internal/usage`](../internal/usage) |
| Look up a queued work item, or find one | The reconciler's folder in [`internal/reconcile`](../internal/reconcile) |
| Render the prompt | [`internal/reconcile`](../internal/reconcile) |
| Set up the run | [`internal/dispatcher`](../internal/dispatcher), with [`internal/githubauth`](../internal/githubauth) for the token, [`internal/worktree`](../internal/worktree) for the clone and [`internal/harness`](../internal/harness) for the command |
| Act before, during and after the run | The hooks in the reconciler's folder |
| Open the Rex tab, start the microVM and wait | [`internal/runner`](../internal/runner) |
| Record the outcome and clean up | [`internal/dispatcher`](../internal/dispatcher) |

- **A run started by hand doesn't use the reconciler**, so it has no hooks. An agent without a reconciler has nothing to look for, so its schedule starts a run at each interval.
- **The queue only has keys.** Before a run, the reconciler looks its item up on GitHub again. Delays are saved with the keys, but end when `hl-agentd` starts or loads another config, because their reason may be gone.
- **The After hook also runs when the microVM never started.** It's told how the run ended.
- **Runs outlive `hl-agentd`.** Each run is saved on disk, with the state of its hooks. After a restart, `hl-agentd` restores the hooks and goes on waiting, or cleans up.
- **The host doesn't trust the guest.** A tool or CLI in the microVM hands over its result as a file, and the host checks it before it acts on it.

For the exact rules, see [Agent](content/reference/agent.md#labels-clones-and-branches), [What limits a run](content/learn/what-limits-a-run.md) and [How reconcilers work](content/reconcilers/how-reconcilers-work.md). [ADR-001](decisions/0001-workqueue-and-shared-discovery.md) says why work is queued.

## Change a reconciler

Open the reconciler's folder. It has everything that only this reconciler does: how it finds work, and its hooks.

| `reconciler` | Folder | Hooks |
|---|---|---|
| `githubIssues` | [`internal/reconcile/githubissues`](../internal/reconcile/githubissues) | Give the agent a tool to ask a question, and post the question on the issue |
| `githubPRs` | [`internal/reconcile/githubprs`](../internal/reconcile/githubprs) | None |
| `githubBranch` | [`internal/reconcile/githubbranch`](../internal/reconcile/githubbranch) | None |
| `githubPaths` | [`internal/reconcile/githubpaths`](../internal/reconcile/githubpaths) | Give the agent a tool to report findings, file them as issues, and record the audit |
| `githubReviews` | [`internal/reconcile/githubreviews`](../internal/reconcile/githubreviews) | Give the agent a tool to report its review, start a check, and end it with the review |

Its options are in [`modules/fleet`](../modules/fleet), and its GitHub calls in [`internal/github`](../internal/github).

## Add a reconciler

1. **Add the options.** In [`modules/fleet/fleet.cue`](../modules/fleet/fleet.cue), define them and add a field to `#Reconciler`. In [`fleet.go`](../modules/fleet/fleet.go), mirror them in Go, add the field to the `Reconciler` struct and check it in `Reconciler.Check`.
2. **Find the work.** Create a folder in `internal/reconcile` with a type that implements `reconcile.Source`. It returns the next `WorkItem`, or nil when there's none. Also implement `reconcile.Matcher`, which selects items from lists that agents share, and a `Resolver` method that returns the `reconcile.Resolver` to look one up. If the reconciler has more to look after, such as answers, implement `reconcile.FollowUp`. Add the GitHub calls it needs to `internal/github`.
3. **Add hooks, if the reconciler acts around a run.** Implement `reconcile.Hooks`, or `reconcile.Watcher` to also act during the run, and set `Hooks` on the `WorkItem`. `State` returns what a restart needs to restore them.
4. **Connect it to the dispatcher.** In [`internal/dispatcher/source.go`](../internal/dispatcher/source.go), create the source in `sourceFor`. With hooks, restore them in `hooksFrom`. If they create temporary folders, add the parent folder to `triggerRoots`.
5. **Document it.** Add:
    - its options to [`reconcilers.md`](content/reference/reconcilers.md), one table row each
    - its variables to [`prompt-variables.md`](content/reference/prompt-variables.md)
    - a page in [`docs/content/reconcilers`](content/reconcilers), with its URL in [`urls.txt`](urls.txt)
    - a row to the table in [`how-reconcilers-work.md`](content/reconcilers/how-reconcilers-work.md)

**A reconciler can't import another reconciler, the dispatcher or the runner.** `TestReconcilersAreIndependent` fails if it does. Put what reconcilers share in `internal/reconcile` itself.

## Packages

### Programs

| Path | Responsible for |
|---|---|
| [`cmd/hl`](../cmd/hl) | `hl` with the hl-agents modules. It carries the binaries that it installs on the host. |
| [`cmd/hl-agentd`](../cmd/hl-agentd) | The daemon: reads the config, connects the packages and serves the API. In a microVM, the same binary serves the MCP tools. |
| [`cmd/hl-agentctl`](../cmd/hl-agentctl) | The command line client of `hl-agentd` |
| [`cmd/hl-agents-proxy`](../cmd/hl-agents-proxy) | The egress proxy, in a container of its own |
| [`cmd/github-events`](../cmd/github-events) | Checks GitHub's webhooks, and sends which item changed to the next service, in a container of its own |

### Config

| Path | Responsible for |
|---|---|
| [`modules/fleet`](../modules/fleet) | The options of a fleet and its agents, their checks, and what `hl` installs on the host |
| [`modules/agent`](../modules/agent) | An agent deployed on its own, and `hl agent run` |
| [`modules/standard`](../modules/standard) | Registers the modules and their CUE with `hl` |
| [`cue.go`](../cue.go) | Embeds the CUE files |

### Internal packages

| Path in `internal` | Responsible for |
|---|---|
| [`dispatcher`](../internal/dispatcher) | When to run, limits, the steps of a run, restarts and the HTTP API |
| [`reconcile`](../internal/reconcile) | What reconcilers share: work items, hooks and prompts. Each folder in it is a reconciler. |
| [`runner`](../internal/runner) | Starts a microVM in a Rex tab, waits for it and closes it |
| [`rex`](../internal/rex) | Runs the `rex` command and reads its output |
| [`rexhost`](../internal/rexhost) | Reaches `hl-agentd` from another machine, through Rex |
| [`harness`](../internal/harness) | The command line and settings of each supported CLI |
| [`mcptools`](../internal/mcptools) | The MCP tools that an agent gets in its microVM |
| [`github`](../internal/github) | All calls to GitHub's API. `githubtest` is a fake GitHub for tests. |
| [`githubauth`](../internal/githubauth) | Mints short-lived GitHub tokens |
| [`worktree`](../internal/worktree) | Mirrors repositories and makes the clone of each run |
| [`quota`](../internal/quota) | Keeps when runs started, and counts attempts per day |
| [`usage`](../internal/usage) | Reads how much of a model subscription is used |
| [`transcript`](../internal/transcript) | Keeps the transcripts of runs, and deletes old ones |
| [`skill`](../internal/skill) | Writes the skills that a run gets |
| [`untrusted`](../internal/untrusted) | Reads files from the guest, and makes text safe to put in prompts and on GitHub |
| [`statefile`](../internal/statefile) | Writes JSON state files atomically |
| [`keylock`](../internal/keylock) | Has a lock per key, such as per agent or issue |
| [`discovery`](../internal/discovery) | Reads each repository once for all agents, and what events name, and queues what their reconcilers want |
| [`workqueue`](../internal/workqueue) | Keeps work that agents can't start yet, saved to disk. `discovery` adds to it, and `dispatcher` runs agents on it. |
| [`proxy`](../internal/proxy) | Blocks private addresses, and hosts that an agent may not reach |
| [`githubevents`](../internal/githubevents) | Checks webhook deliveries, and sends them on as CloudEvents without their text |
| [`repotest`](../internal/repotest) | Tests that check the whole repository: the docs, and which package can import what |

## Glossary

Use each word only for the meaning it has here, in code and in docs. Some names in the code don't match it.

| Word | Meaning |
|---|---|
| **Agent** | An entry in the config's `agents`: a prompt, repositories, limits and the CLIs that can do the work |
| **Attempt** | A run that counts toward the `dailyAttempts` of its work item |
| **Audit** | A run that checks one folder of a repository, for the `githubPaths` reconciler |
| **CLI** | The program that does the agent's work in the microVM, such as Claude Code |
| **Clone** | The copy of a repository that one run works on, at `/work` |
| **Dispatcher** | The part of `hl-agentd` that decides when to run an agent, and takes each run from start to cleanup |
| **Event** | A message that something changed in a repository, such as an issue, a check or a branch. It's only a hint: `hl-agentd` reads what it names from GitHub. |
| **Finding** | A problem in the code that an agent reports |
| **Fleet** | A host's agents, and the settings they share |
| **Guest** | The inside of a microVM. Everything that comes from it is untrusted. |
| **Hook** | What a reconciler does around a run: before, during or after it. Claude Code has hooks of its own: call those "Claude Code hooks". |
| **Host** | The machine that `hl-agentd` runs on |
| **Label** | The name of a run, such as `issue-16`, which also names its clone. Call a label on an issue or pull request a "GitHub label". |
| **Poll** | One read of a repository for all agents that watch it, which queues work items |
| **Problem** | What is wrong with a pull request, for an agent to fix: failed CI, a conflict or review feedback |
| **Queue** | The work items that wait for their agents, saved on disk |
| **Question** | What an agent asks on its issue when it can't go on without an answer |
| **Reconcile** | To do a sweep right away, as `hl-agentctl reconcile` does |
| **Reconciler** | The whole loop: find work, check limits, run the agent, follow up. Its folder holds what is specific to one kind of work: its source and its hooks. An agent selects one with the `reconciler` field. |
| **Run** | One execution of an agent, from acceptance to cleanup |
| **Session** | A Rex session, which has a tab for each of its runs. Runs that reconcilers start in the same repository share one. |
| **Source** | The part of a reconciler that finds work items, and looks up queued ones |
| **Sweep** | One look for work outside the queue, which starts one run at most: by `hl-agentctl reconcile`, or a schedule |
| **Work item** | One thing for an agent to work on: an issue, a pull request, a folder or a broken commit of a default branch |
