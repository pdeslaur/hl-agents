# Architecture

How the parts of hl-agents fit together, for people and agents who change the code. Read it to find the folder to open, and the word to use. The [docs site](https://pdeslaur.github.io/hl-agents/) explains how to use hl-agents.

## From trigger to outcome

`hl-agentd` runs on the host. At each interval of an agent's `schedule`, it does one sweep:

```mermaid
flowchart TD
    S[Schedule, or hl-agentctl reconcile] --> T{Does the trigger find a work item?}
    T -->|no| N[Nothing to do until the next sweep]
    T -->|yes| P[Render the prompt]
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
| Decide when to sweep, and check the limits | [`internal/dispatcher`](../internal/dispatcher), with counts from [`internal/quota`](../internal/quota) and [`internal/usage`](../internal/usage) |
| Find a work item | The trigger's folder in [`internal/reconcile`](../internal/reconcile) |
| Render the prompt | [`internal/reconcile`](../internal/reconcile) |
| Set up the run | [`internal/dispatcher`](../internal/dispatcher), with [`internal/githubauth`](../internal/githubauth) for the token, [`internal/worktree`](../internal/worktree) for the clone and [`internal/harness`](../internal/harness) for the command |
| Act before, during and after the run | The hooks in the trigger's folder |
| Open the Rex tab, start the microVM and wait | [`internal/runner`](../internal/runner) |
| Record the outcome and clean up | [`internal/dispatcher`](../internal/dispatcher) |

- **Only a sweep uses the trigger.** A run started by hand has no hooks. An agent without a trigger has nothing to look for, so each sweep starts a run.
- **The After hook also runs when the microVM never started.** It's told how the run ended.
- **Runs outlive `hl-agentd`.** Each run is saved on disk, with the state of its hooks. After a restart, `hl-agentd` restores the hooks and goes on waiting, or cleans up.
- **The host doesn't trust the guest.** A tool or CLI in the microVM hands over its result as a file, and the host checks it before it acts on it.

For the exact rules, see [Agent](content/reference/agent.md#labels-clones-and-branches), [What limits a run](content/learn/what-limits-a-run.md) and [How reconcilers work](content/reconcilers/how-reconcilers-work.md). [ADR-001](decisions/0001-workqueue-and-shared-discovery.md) proposes another way to find work. This page describes the code as it is.

## Change a trigger

Open the trigger's folder. It has everything that only this trigger does: how it finds work, and its hooks.

| `trigger` | Folder | Hooks |
|---|---|---|
| `githubIssues` | [`internal/reconcile/githubissues`](../internal/reconcile/githubissues) | Give the agent a tool to ask a question, and post the question on the issue |
| `githubPRs` | [`internal/reconcile/githubprs`](../internal/reconcile/githubprs) | None |
| `githubPaths` | [`internal/reconcile/githubpaths`](../internal/reconcile/githubpaths) | Give the agent a tool to report findings, file them as issues, and record the audit |
| `githubReviews` | [`internal/reconcile/githubreviews`](../internal/reconcile/githubreviews) | Give the agent a tool to report its review, start a check, and end it with the review |

Its options are in [`modules/fleet`](../modules/fleet), and its GitHub calls in [`internal/github`](../internal/github).

## Add a trigger

1. **Add the options.** In [`modules/fleet/fleet.cue`](../modules/fleet/fleet.cue), define them and add a field to `#Trigger`. In [`fleet.go`](../modules/fleet/fleet.go), mirror them in Go, add the field to the `Trigger` struct and check it in `checkTrigger`.
2. **Find the work.** Create a folder in `internal/reconcile` with a type that implements `reconcile.Source`. It returns the next `WorkItem`, or nil when there's none. Also implement `reconcile.Matcher`, which selects items from lists that agents share. Add the GitHub calls it needs to `internal/github`.
3. **Add hooks, if the trigger acts around a run.** Implement `reconcile.Hooks`, or `reconcile.Watcher` to also act during the run, and set `Hooks` on the `WorkItem`. `State` returns what a restart needs to restore them.
4. **Connect it to the dispatcher.** In [`internal/dispatcher/source.go`](../internal/dispatcher/source.go), create the source in `sourceFor`. With hooks, restore them in `hooksFrom`. If they create temporary folders, add the parent folder to `triggerRoots`.
5. **Document it.** Add:
    - its options to [`triggers.md`](content/reference/triggers.md), one table row each
    - its variables to [`prompt-variables.md`](content/reference/prompt-variables.md)
    - a page in [`docs/content/reconcilers`](content/reconcilers), with its URL in [`urls.txt`](urls.txt)
    - a row to the table in [`how-reconcilers-work.md`](content/reconcilers/how-reconcilers-work.md)

**A trigger can't import another trigger, the dispatcher or the runner.** `TestTriggersAreIndependent` fails if it does. Put what triggers share in `internal/reconcile` itself.

## Packages

### Programs

| Path | Responsible for |
|---|---|
| [`cmd/hl`](../cmd/hl) | `hl` with the hl-agents modules. It carries the binaries that it installs on the host. |
| [`cmd/hl-agentd`](../cmd/hl-agentd) | The daemon: reads the config, connects the packages and serves the API. In a microVM, the same binary serves the MCP tools. |
| [`cmd/hl-agentctl`](../cmd/hl-agentctl) | The command line client of `hl-agentd` |
| [`cmd/hl-agents-proxy`](../cmd/hl-agents-proxy) | The egress proxy, in a container of its own |

### Config

| Path | Responsible for |
|---|---|
| [`modules/fleet`](../modules/fleet) | The options of a fleet and its agents, their checks, and what `hl` installs on the host |
| [`modules/agent`](../modules/agent) | An agent deployed on its own, and `hl agent run` |
| [`standard`](../standard) | Registers the modules and their CUE with `hl` |
| [`cue.go`](../cue.go) | Embeds the CUE files |

### Internal packages

| Path in `internal` | Responsible for |
|---|---|
| [`dispatcher`](../internal/dispatcher) | When to run, limits, the steps of a run, restarts and the HTTP API |
| [`reconcile`](../internal/reconcile) | What triggers share: work items, hooks and prompts. Each folder in it is a trigger. |
| [`runner`](../internal/runner) | Starts a microVM in a Rex tab, waits for it and closes it |
| [`rex`](../internal/rex) | Runs the `rex` command and reads its output |
| [`rexhost`](../internal/rexhost) | Reaches `hl-agentd` from another machine, through Rex |
| [`harness`](../internal/harness) | The command line and settings of each supported CLI |
| [`mcptools`](../internal/mcptools) | The MCP tools that an agent gets in its microVM |
| [`github`](../internal/github) | All calls to GitHub's API. `githubtest` is a fake GitHub for tests. |
| [`githubauth`](../internal/githubauth) | Mints short-lived GitHub tokens |
| [`worktree`](../internal/worktree) | Mirrors repositories and makes the clone of each run |
| [`quota`](../internal/quota) | Counts runs and attempts per day |
| [`usage`](../internal/usage) | Reads how much of a model subscription is used |
| [`transcript`](../internal/transcript) | Keeps the transcripts of runs, and deletes old ones |
| [`skill`](../internal/skill) | Writes the skills that a run gets |
| [`untrusted`](../internal/untrusted) | Reads files from the guest, and makes text safe to put in prompts and on GitHub |
| [`statefile`](../internal/statefile) | Writes JSON state files atomically |
| [`discovery`](../internal/discovery) | Reads each repository once for all agents, and queues what their triggers want. Nothing uses it. |
| [`workqueue`](../internal/workqueue) | Keeps work that agents can't start yet, saved to disk. `discovery` adds to it and `dispatcher` runs agents on it, but nothing starts either. |
| [`proxy`](../internal/proxy) | Blocks private addresses, and hosts that an agent may not reach |

## Glossary

Use each word only for the meaning it has here, in code and in docs. Some names in the code don't match it.

| Word | Meaning |
|---|---|
| **Agent** | An entry in the config's `agents`: a prompt, repositories, limits and the CLIs that can do the work |
| **Attempt** | A run that counts toward the `dailyAttempts` of its work item |
| **Audit** | A run that checks one folder of a repository, for the `githubPaths` trigger |
| **CLI** | The program that does the agent's work in the microVM, such as Claude Code |
| **Clone** | The copy of a repository that one run works on, at `/work` |
| **Dispatcher** | The part of `hl-agentd` that decides when to run an agent, and takes each run from start to cleanup |
| **Finding** | A problem in the code that an agent reports |
| **Fleet** | A host's agents, and the settings they share |
| **Guest** | The inside of a microVM. Everything that comes from it is untrusted. |
| **Hook** | What a trigger does around a run: before, during or after it. Claude Code has hooks of its own: call those "Claude Code hooks". |
| **Host** | The machine that `hl-agentd` runs on |
| **Label** | The name of a run, such as `issue-16`, which also names its clone. Call a label on an issue or pull request a "GitHub label". |
| **Problem** | What is wrong with a pull request, for an agent to fix: failed CI, a conflict or review feedback |
| **Question** | What an agent asks on its issue when it can't go on without an answer |
| **Reconcile** | To do a sweep right away, as `hl-agentctl reconcile` does |
| **Reconciler** | The whole loop: find work, check limits, run the agent, follow up |
| **Run** | One execution of an agent, from acceptance to cleanup |
| **Session** | A Rex session, which has a tab for each of its runs |
| **Source** | The part of a trigger that finds the next work item |
| **Sweep** | One pass of an agent's loop, which starts one run at most |
| **Trigger** | The part of a reconciler that is specific to one kind of work: its source and its hooks. An agent selects one with the `trigger` field. |
| **Work item** | One thing for an agent to work on: an issue, a pull request or a folder |
