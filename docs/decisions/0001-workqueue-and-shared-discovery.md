# ADR-001: Decouple Work Discovery and Processing with a Key-Based Workqueue

## Status

Proposed

## Date

2026-12-22

## Context

`hl-agents` currently discovers and executes work inside a single per-agent polling loop in `dispatcher.Server`:

1. **Redundant per-agent polling.** Each agent with a `schedule` runs its own `runScheduleLoop` goroutine (`internal/dispatcher/dispatcher.go`). Every tick instantiates a fresh `GitHubPoller`, mints an `octo-sts` token per repo, and calls GitHub with no shared cache or ETags. Multiple agents watching the same repo redundantly fetch the same `/issues` and `/pulls` endpoints.
2. **Write-scoped tokens used for read-only polling.** Polling currently uses each agent's `stsIdentity` — the same identity minted for the microVM's `GH_TOKEN`. Empty ticks still mint write-capable tokens.
3. **`reconcile.Source.Next()` conflates discovery, selection, and hydration.** A single call scans all configured repos, picks one winning item, discards the rest, and performs expensive per-item hydration (CI checks, review threads, merged-PR checks, prior audit findings). There is no way to hydrate a single item by key.
4. **Question prioritization still relies on a double-`Next()` poll.** While #278 and #281 move trigger-specific run lifecycle behavior behind `reconcile.Hooks` (`Before`, `After`, `State`) on `WorkItem.Hooks`, discovery itself is still pull-only via `Source.Next()`.
5. **Events cannot be queued when an agent is blocked.** When an agent is already running, `Paused` after a pre-start failure, at `dailyCap`, or at `usageLimit`, `Reconcile()` simply skips the sweep and relies on the next schedule tick. In an event-driven model (GitHub webhooks), skipping drops the work.
6. **Superset issue listing is not paginated.** `GitHubPoller.listIssues` relies on the `labels` query parameter and fetches a single page (`per_page=30`). Removing the label filter to batch across agents would silently miss open issues beyond the first 30.

We want a clean boundary between **work discovery** and **work processing** that:
- Batches GitHub polling across agents today.
- Lets event-driven ingestion (GitHub webhooks) plug into the exact same processing pipeline later.
- Keeps the queue, router, and worker abstractions **source-agnostic**, so GitHub is the first observer/entity source rather than baked into the core workqueue types (making room for future sources such as alerts, other issue trackers, or scheduled maintenance entities).
- Preserves `hl-agents`' level-triggered guarantees and single-host, zero-external-broker simplicity.

## Decision

Introduce a **source-agnostic, key-based, deduplicating workqueue** (modeled after Chainguard's workqueue pattern) between discovery and execution, splitting the middle of `hl-agentd` into four stages:

```text
  [Source Observers: GitHub Poller / Webhooks / Future Sources]
                                │
                                ▼
                             Router (runs each agent's pure filters)
                                │
                                ▼
                            WorkQueue (opaque deduped keys + priority + RequeueAfter)
                                │
                                ▼
                             Worker (Resolver.Resolve → Gate → WorkItem.Hooks + Run)
```

### 1. Source-Scoped Observer Config (GitHub first)

Avoid adding GitHub-specific fields directly to the top level of `fleet.Fleet`. Instead, scope observer settings under a per-source block (e.g. `fleet.GitHub` or `fleet.Sources.GitHub`):

- **`github.observerIdentity`** (host-only, read-only: `issues: read`, `pull_requests: read`, `contents: read`): never enters a microVM, and validation rejects `observerIdentity == agent.STSIdentity`. Empty ticks never mint an agent's write-scoped `stsIdentity`.
- **`github.pollInterval`** (optional): controls the shared GitHub observer cadence (and later, the slow resync interval once webhooks are enabled).
- Future entity sources (alerts, other trackers, etc.) add their own sibling source block with their own auth and polling/event settings, without changing the workqueue or worker loop.

### 2. Pluggable Source Observers (Discovery)

Replace per-agent polling loops with source-specific observers. The first implementation is a shared **GitHub Repo Observer** watching the union of all agents' `repos`:

- Fetches the superset of open issues, open PRs, and default-branch git trees **once per repo** using `github.observerIdentity`.
- Paginates list endpoints (so repos with >30 open issues/PRs are never truncated).
- Sends `If-None-Match` (ETags) and caches last-seen state so `304 Not Modified` responses do not consume GitHub API rate limits.
- Emits lightweight candidate notifications (not hydrated prompts or CI logs) to the Router.
- When GitHub webhooks are added later, the webhook receiver emits the same candidate notifications into the Router, and the observer's interval can be dialed back to a slow resync (e.g. 15–30m) to catch missed deliveries and drive `githubPaths` rotation.

### 3. Router (Downstream Filtering)

The Router evaluates each agent's pure in-memory trigger filters (`IssueFilter`, `PRFilter`, `GitHubPaths` globs, or future trigger predicates) against observed events and enqueues a lightweight, source-agnostic **`WorkKey`** for every matching agent:

```go
type WorkKey struct {
    Agent  string // target agent name
    Source string // e.g. "github" (namespacing keys across entity sources)
    Key    string // source-defined canonical item key, e.g. "owner/repo/issue-42"
}
```

- The workqueue treats `Key` as opaque; only the source's Observer and `Handler` interpret its structure (such as splitting `owner/repo` and `issue-42` for GitHub).
- Answering a question (via `issue_comment` event or question sweeper) simply enqueues `WorkKey{Agent, "github", "owner/repo/issue-N"}` with elevated priority, removing the double-`Next()` pass in `Server.Reconcile()`.
- Manual `hl-agentctl run` / `hl-agentctl reconcile` can enqueue directly into the same queue (or dispatch synchronously for interactive `-async=false` calls).

### 4. Key-Based Workqueue

Add `internal/workqueue` with the following semantics:

- **Deduplication:** Enqueueing a key that is already queued keeps the higher priority and earlier ready-time without duplicating the entry. Enqueueing an in-flight key marks it dirty so it re-runs once the current run finishes.
- **Priority:** Higher-priority keys (e.g., newly answered questions, explicit CLI requests) dequeue ahead of routine sweeps and path audits.
- **Delayed requeue (`RequeueAfter`):** When a worker cannot run a key because the agent is `Paused`, at `dailyCap`, or at `usageLimit`, it returns a typed requeue delay (`pause.Until`, next UTC day, or `window.ResetsAt`) instead of dropping the key.
- **Persistence:** Queue state is persisted to a JSON file under `<stateDir>/workqueue.json` (matching `quota.Store`, `question.Store`, and `PathStore`) so queued events survive `hl-agentd` restarts and live config reloads.
- **Per-agent concurrency:** The worker pool enforces per-agent concurrency (default 1, matching current behavior, and cleanly extensible later).

### 5. Level-Triggered `Resolver` (Building on `reconcile.Hooks`)

Replace `reconcile.Source.Next()` with single-key resolution that returns a hydrated `*WorkItem` carrying its trigger's **`reconcile.Hooks`** (`Before`, `After`, `State` — per #278 and #281):

```go
type Resolver interface {
    // Resolve re-checks live state for key and returns a hydrated WorkItem
    // (including WorkItem.Hooks), or (nil, nil) if the item is no longer
    // actionable.
    Resolve(ctx context.Context, key WorkKey) (*WorkItem, error)
}
```

- **Level-triggered:** By the time a key is dequeued (possibly after a `RequeueAfter` delay or burst of webhooks), `Resolve` checks live source state (is the issue still open, unblocked, and without an open/merged PR? does the PR still have failing CI? has the directory `TreeSHA` changed?). Stale keys become no-ops.
- **Lazy hydration:** Expensive per-item calls (CI check logs, review threads, `mergedPR`, prior audit findings) happen only inside `Resolve` for the single item about to run.
- **Reuses `reconcile.Hooks`:** Trigger-specific pre/during/post run behavior (questions, audit findings, future PR reviews) stays behind `WorkItem.Hooks` (`Before`, `After`, `State`) rather than introducing a second lifecycle abstraction.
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
- **Event-ready:** Adding a GitHub webhook receiver becomes a thin producer calling `router.HandleEvent(...)` → `queue.Enqueue(key)`.
- **Lower GitHub API and token usage:** One paginated, ETag-cached poll per repo using a read-only identity; write tokens (`stsIdentity`) are minted only when a microVM actually boots.
- **No lost work:** `Pause`, `dailyCap`, and `usageLimit` translate into deterministic `RequeueAfter` delays instead of dropped sweeps.
- **Cleaner `dispatcher.Server`:** Combined with `reconcile.Hooks` (#278, #281), `dispatcher.Server` becomes a pure worker + execution loop with no trigger-specific polling or double-`Next()` logic.

### Negative / Trade-offs
- **New `observerIdentity` configuration:** Operators who want batched polling must configure a read-only octo-sts trust policy on their repos.
- **Higher initial complexity than a ticker:** Introducing `internal/workqueue`, a router, and a shared observer adds moving parts that need careful unit testing (deduplication, dirty in-flight keys, restart recovery, and live `UpdateAgents` reconciliation).
- **Pagination memory/latency:** Superset polling fetches all open issues/PRs per repo rather than only one label's first 30; ETag caching mitigates repeat cost, and repos with very large backlogs may need sensible upper bounds.

## Proposed Phased Rollout

Each step can land independently behind passing tests:

1. **Add `internal/workqueue`:** Source-agnostic, in-memory + JSON-persisted key-based workqueue with `WorkKey{Agent, Source, Key}`, deduplication, dirty-on-inflight, priority, `RequeueAfter`, and per-agent worker pool.
2. **Add source-scoped GitHub observer config (`fleet.Sources.GitHub`):** CUE schema for `observerIdentity` (host-only, validated to differ from `stsIdentity`) and `pollInterval`, compiled into `fleet.Config`.
3. **Add single-key `reconcile.Resolver` (builds on #278 / #281):** Implement `Resolve(ctx, key) (*WorkItem, error)` returning `WorkItem` with `WorkItem.Hooks` for `githubIssues`, `githubPRs`, and `githubPaths`, separating per-item hydration from full-repo scanning.
4. **Build shared GitHub Observer + Router:** Paginated, ETag-aware per-repo poller feeding pure in-memory agent filters → `WorkQueue.Enqueue`. Wire `dispatcher.Server` to consume from the workqueue (replacing per-agent `runScheduleLoop` polling).
5. **Add event ingestion (follow-up):** Webhook / event endpoint feeding the same Router, with the shared observer acting as a periodic resync.
