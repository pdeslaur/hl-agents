# ADR-001: Decouple Work Discovery and Processing with a Key-Based Workqueue

## Status

Accepted. Everything is built except webhooks ([#292](https://github.com/pdeslaur/hl-agents/issues/292)), which [ADR-002](0002-cloudevent-ingestion.md) designs. [Architecture](../ARCHITECTURE.md#from-work-to-outcome) shows how the parts work together.

## Date

2026-12-22

## Context

Before this change, `hl-agents` discovered and executed work inside a single per-agent polling loop in `dispatcher.Server`:

1. **Redundant per-agent polling.** Each agent with a `schedule` ran its own `runScheduleLoop` goroutine (`internal/dispatcher/dispatcher.go`). Every tick created a fresh trigger source, minted an `octo-sts` token per repo, and called GitHub with no shared cache or ETags. Multiple agents watching the same repo redundantly fetched the same `/issues` and `/pulls` endpoints.
2. **Write-scoped tokens used for read-only polling.** Polling used each agent's `stsIdentity` — the same identity minted for the microVM's `GH_TOKEN`. Empty ticks still minted write-capable tokens.
3. **`reconcile.Source.Next()` conflated discovery, selection, and hydration.** A single call scanned the configured repos, picked one winning item, discarded the rest, and performed expensive per-item hydration (CI checks, review threads, merged-PR checks, prior audit findings). There was no way to hydrate a single item by key.
4. **Question prioritization relied on a double-`Next()` poll.** While #278 and #281 moved trigger-specific run lifecycle behavior behind `reconcile.Hooks` (`Before`, `After`, `State`) on `WorkItem.Hooks`, discovery itself was still pull-only via `Source.Next()`.
5. **Events could not be queued when an agent was blocked.** When an agent was already running, `Paused` after a pre-start failure, at `rateLimits`, or at `usageLimit`, its scheduled sweep was skipped and relied on the next schedule tick. In an event-driven model (GitHub webhooks), skipping would drop the work.
6. **Issue listing had a page limit.** `listOpenIssues` (`internal/github/issues.go`) let GitHub filter by label, and read up to 20 pages of 100. Removing the label filter to batch across agents would have missed open issues beyond the first 2,000 issues and pull requests.

We wanted a clean boundary between **work discovery** and **work processing** that:
- Batches GitHub polling across agents.
- Lets event-driven ingestion (GitHub webhooks) plug into the exact same processing pipeline later.
- Keeps the queue, router, and worker abstractions **source-agnostic**, so GitHub is the first observer/entity source rather than baked into the core workqueue types (making room for future sources such as alerts, other issue trackers, or scheduled maintenance entities).
- Preserves `hl-agents`' level-triggered guarantees and single-host, zero-external-broker simplicity.

## Decision

Introduce a **source-agnostic, key-based, deduplicating workqueue** (modeled after Chainguard's workqueue pattern) between discovery and execution, splitting the middle of `hl-agentd` into four stages:

```text
  [Source Observers: GitHub Poller / Webhooks (not built yet) / Future Sources]
                                │
                                ▼
                             Router (runs each agent's pure filters)
                                │
                                ▼
                            WorkQueue (opaque deduped keys + priority + RequeueAt)
                                │
                                ▼
                             Worker (Resolver.Resolve → Gate → WorkItem.Hooks + Run)
```

### 1. Source-Scoped Observer Config (GitHub first)

Avoid adding GitHub-specific fields directly to the top level of `fleet.Fleet`. Instead, scope observer settings under a per-source block, `sources.github`:

- **`sources.github.observerIdentity`** (host-only, read-only: `issues: read`, `pull_requests: read`, `contents: read`): required in every fleet with a `reconciler`, with no fallback to polling per agent. Its token never enters a microVM, and validation rejects `observerIdentity == agent.STSIdentity`. Polls never mint an agent's write-scoped `stsIdentity`.
- **`sources.github.pollInterval`** (optional, 2 minutes by default): controls how often the shared GitHub observer polls.
- Future entity sources (alerts, other trackers, etc.) add their own sibling source block with their own auth and polling/event settings, without changing the workqueue or worker loop.

### 2. Pluggable Source Observers (Discovery)

Replace the polling loops of agents with a `reconciler` with source-specific observers. An agent with a `schedule` can't have a `reconciler`. It has nothing to discover, so it keeps a timer of its own. The first implementation is a shared **GitHub Repo Observer** (`discovery.Poller`) watching the union of those agents' `repos`:

- Fetches the superset of open issues, open PRs, and default-branch git trees that its agents need **once per repo** using `sources.github.observerIdentity`.
- Reads every page of the lists, without a limit.
- Sends `If-None-Match` (ETags) and caches last-seen state so `304 Not Modified` responses do not consume GitHub API rate limits.
- Gives the lists to the Router, also when they haven't changed, without hydrated prompts or CI logs.

Receiving GitHub webhooks isn't built yet: see [ADR-002](0002-cloudevent-ingestion.md) for the design, and [#292](https://github.com/pdeslaur/hl-agents/issues/292).

### 3. Router (Downstream Filtering)

The Router evaluates each agent's pure in-memory trigger filters (`IssueFilter`, `PRFilter`, `GitHubPaths` globs, or future trigger predicates) against whole lists of items (`Router.Route`) and enqueues a lightweight, source-agnostic **`WorkKey`** for every matching agent:

```go
type WorkKey struct {
    Agent  string // target agent name
    Source string // e.g. "github" (namespacing keys across entity sources)
    Key    string // source-defined canonical item key, e.g. "owner/repo/issue-42"
}
```

- The workqueue treats `Key` as opaque; only the source's triggers interpret its structure (such as splitting `owner/repo` and `issue-42` for GitHub).
- Follow-ups, such as reading the answers to questions, don't go through the Router. The dispatcher does them for idle agents every 2 minutes, or every `pollInterval` if that's shorter, and before routine work if the last one is older than that. Answers are read with the agent's `questionIdentity`. An answered question enqueues `WorkKey{Agent, "github", "owner/repo/issue-N"}` with elevated priority.
- Manual commands don't use the queue. `hl-agentctl run` starts a run directly, and `hl-agentctl reconcile` searches GitHub itself.

### 4. Key-Based Workqueue

`internal/workqueue` has the following semantics:

- **Deduplication:** A key is queued at most once. The Router adds keys with `Queue.Add`, which leaves a key that is waiting, delayed or in flight as it is. Follow-ups use `Queue.Enqueue`, which makes the key ready now, keeps the higher priority, and gives an in-flight key another turn once its current one finishes.
- **Priority:** Keys from follow-ups, such as newly answered questions, dequeue ahead of routine work.
- **Pace:** Work starts as soon as the agent is free and its limits allow. `rateLimits` set its pace. Routine work is looked up at most once every 30 seconds for each key, or once per `pollInterval` if that's shorter, because lists don't show everything that makes an item need work.
- **Delayed requeue (`RequeueAt`):** When a worker cannot run a key yet, it returns the exact time to try again instead of dropping the key: `pause.Until` when the agent is `Paused`, the next free slot at `rateLimits`, and 10 minutes later at `usageLimit`, which is checked once for all of the agent's keys, or after a failed lookup. It doesn't wait for the plan's limit to reset, because a run can be allowed before that.
- **Persistence:** Queue state is persisted to a JSON file under `<stateDir>/workqueue.json` (matching the stores for quotas, questions, and audited paths) so queued work survives `hl-agentd` restarts and live config reloads. Delays are saved too, but `Queue.MakeReady` ends them when `hl-agentd` starts, when it loads another config, and when a run that started clears a pause, because their reasons may be gone. The time between lookups of a key, and between checks of a full `usageLimit`, still applies.
- **Per-agent concurrency:** The worker pool enforces per-agent concurrency (1, as before, and cleanly extensible later).

### 5. Level-Triggered `Resolver` (Building on `reconcile.Hooks`)

Look up queued work with single-key resolution instead of `reconcile.Source.Next()`. It returns a hydrated `*WorkItem` carrying its trigger's **`reconcile.Hooks`** (`Before`, `After`, `State` — per #278 and #281). `Source.Next()` remains for `hl-agentctl reconcile`.

```go
type Resolver interface {
    // Resolve re-checks live state for key and returns a hydrated WorkItem
    // (including WorkItem.Hooks), or (nil, nil) if the item is no longer
    // actionable.
    Resolve(ctx context.Context, key string) (*WorkItem, error)
}
```

- **The agent's own token:** `Resolve` takes only the `Key` of a `WorkKey`, and reads GitHub with the agent's `stsIdentity`, not the observer's identity.
- **Level-triggered:** By the time a key is dequeued (possibly after a delay), `Resolve` checks live source state (is the issue still open, unblocked, and without an open/merged PR? does the PR still have failing CI? has the directory `TreeSHA` changed?). Stale keys become no-ops.
- **Lazy hydration:** Expensive per-item calls (CI check logs, review threads, `mergedPR`, prior audit findings) happen inside `Resolve`, for one item at a time, once the agent can start.
- **Reuses `reconcile.Hooks`:** Trigger-specific pre/during/post run behavior (questions, audit findings, PR reviews) stays behind `WorkItem.Hooks` (`Before`, `After`, `State`) rather than introducing a second lifecycle abstraction.
- **Execution unchanged:** `runner.RexKrunRunner`, `harness.CLI`, `worktree.Manager`, `proxy.Handler`, `transcript`, and `finish` remain untouched.

## Alternatives Considered

### Shared HTTP cache under the existing per-agent `Source.Next()` loops
- **Pros:** Smaller initial diff; reduces duplicate GitHub API calls.
- **Cons:** Keeps discovery and processing coupled, cannot accept webhook events without a second code path, still drops work on `Pause`/quota, and leaves trigger-specific hooks inside `dispatcher.Server`.
- **Rejected:** Solves only the API call count without establishing the event-ready boundary.

### Enqueueing full `WorkItem` payloads instead of keys
- **Pros:** Workers would not need to call `Resolve(key)` before running.
- **Cons:** Edge-triggered payloads go stale while waiting behind quotas, pauses, or concurrency limits, and webhook bursts (e.g. multiple check runs or comments on one PR) are difficult to coalesce cleanly.
- **Rejected:** Key-based level-triggered reconciliation is strictly safer and simpler to deduplicate.

### External message broker (NATS, Redis, Cloud Pub/Sub)
- **Pros:** Off-the-shelf durability and multi-host fan-out.
- **Cons:** Adds an operational dependency to what is intentionally a single-host, rootless systemd deployment (`hl-agentd` + `hl-agents-proxy` + Rex).
- **Rejected:** An in-process, JSON-persisted workqueue fits `hl-agents`' existing state model (`quota.json`, `questions.json`) and can be swapped behind a queue interface if multi-host scheduling is ever needed.

## Consequences

### Positive
- **Event-ready:** The queue and the lookup before a run don't depend on how work was found, so webhooks ([#292](https://github.com/pdeslaur/hl-agents/issues/292)) can feed the same pipeline.
- **Lower GitHub API and token usage:** One paginated, ETag-cached poll per repo using a read-only identity. An agent's own token (`stsIdentity`) is never minted to poll. It's minted to look up queued work, for and after a run, and for `hl-agentctl reconcile`.
- **No lost work:** `Pause`, `rateLimits`, and `usageLimit` translate into `RequeueAt` delays instead of dropped sweeps.
- **Cleaner `dispatcher.Server`:** Combined with `reconcile.Hooks` (#278, #281), `dispatcher.Server` has no trigger-specific polling or double-`Next()` logic.

### Negative / Trade-offs
- **Required `observerIdentity`:** Every fleet with a `reconciler` must set it, and needs a read-only octo-sts trust policy for its repos. This broke existing configs.
- **Two ways to find work:** `hl-agentctl reconcile` still searches GitHub through `Source.Next()`, so each trigger has that search as well as its `Matcher` and `Resolver`.
- **Higher initial complexity than a ticker:** `internal/workqueue`, a router, and a shared observer are moving parts that need careful unit testing (deduplication, in-flight keys that are queued again, restart recovery, and live `UpdateAgents` reconciliation).
- **Pagination memory/latency:** Superset polling fetches all open issues/PRs per repo rather than only those with one label, without an upper bound. ETag caching mitigates repeat cost.

## Phased Rollout

Each step landed independently behind passing tests. Only webhooks are left:

| Step | Status |
|---|---|
| 1. **`internal/workqueue`:** the source-agnostic queue, saved to disk | Done in [#287](https://github.com/pdeslaur/hl-agents/issues/287) |
| 2. **Source-scoped GitHub observer config:** `observerIdentity` and `pollInterval` in `sources.github` | Done in [#288](https://github.com/pdeslaur/hl-agents/issues/288) |
| 3. **Single-key `reconcile.Resolver`:** looks up one item of a trigger, with its `WorkItem.Hooks` | Done in [#289](https://github.com/pdeslaur/hl-agents/issues/289) |
| 4. **Shared GitHub Observer and Router:** feed the queue, which `dispatcher.Server` runs agents from instead of polling per agent | Done in [#290](https://github.com/pdeslaur/hl-agents/issues/290) |
| 5. **Webhooks** | Designed in [ADR-002](0002-cloudevent-ingestion.md). Not built yet: [#292](https://github.com/pdeslaur/hl-agents/issues/292) |
