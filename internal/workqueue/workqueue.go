// Package workqueue keeps work that agents can't start yet, saved to disk.
package workqueue

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/statefile"
)

// WorkKey names one item for one agent to work on. Only its Source knows what Key means.
type WorkKey struct {
	Agent  string `json:"agent"`
	Source string `json:"source"`
	Key    string `json:"key"`
}

type turn struct {
	Priority int       `json:"priority"`
	QueuedAt time.Time `json:"queuedAt"`
	ReadyAt  time.Time `json:"readyAt"`
	// undelayed is set when MakeReady was called while the key was processed.
	undelayed bool
}

type savedEntry struct {
	WorkKey
	turn
}

// Queue holds at most one waiting entry per WorkKey, in a JSON file.
type Queue struct {
	mu   sync.Mutex
	path string
	// A key that was found again while it's processed is in both maps.
	waiting    map[WorkKey]turn
	processing map[WorkKey]turn
	limits     map[string]int
	changed    chan struct{}
}

// Open loads the Queue saved at path, or starts an empty one.
func Open(path string) (*Queue, error) {
	q := &Queue{
		path:       path,
		waiting:    map[WorkKey]turn{},
		processing: map[WorkKey]turn{},
		changed:    make(chan struct{}, 1),
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return q, nil
		}
		return nil, fmt.Errorf("read workqueue file %s: %w", path, err)
	}
	var saved []savedEntry
	if err := json.Unmarshal(raw, &saved); err != nil {
		return nil, fmt.Errorf("parse workqueue file %s: %w", path, err)
	}
	for _, e := range saved {
		addTurn(q.waiting, e.WorkKey, e.turn)
	}
	return q, nil
}

// Enqueue makes key ready now. Of the keys that are ready, those with a higher priority go
// first, then those that were queued first.
// A key that's already waiting keeps the higher of both priorities, and one that's
// being processed gets another turn afterwards. On an error, the queue is unchanged.
func (q *Queue) Enqueue(key WorkKey, priority int) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	old, waited := q.waiting[key]
	now := time.Now().UTC()
	addTurn(q.waiting, key, turn{Priority: priority, QueuedAt: now, ReadyAt: now})
	if err := q.saveLocked(); err != nil {
		if waited {
			q.waiting[key] = old
		} else {
			delete(q.waiting, key)
		}
		return err
	}
	q.wake()
	return nil
}

// Add makes those of keys that aren't in the queue yet ready now, in this order and with
// priority 0. A key that's waiting, postponed or being processed stays as it is. On an
// error, the queue is unchanged.
func (q *Queue) Add(keys []WorkKey) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	now := time.Now().UTC()
	var added []WorkKey
	for _, key := range keys {
		_, waiting := q.waiting[key]
		_, processing := q.processing[key]
		if waiting || processing {
			continue
		}
		// A nanosecond apart, because equally old keys have no order.
		q.waiting[key] = turn{QueuedAt: now.Add(time.Duration(len(added))), ReadyAt: now}
		added = append(added, key)
	}
	if len(added) == 0 {
		return nil
	}
	if err := q.saveLocked(); err != nil {
		for _, key := range added {
			delete(q.waiting, key)
		}
		return err
	}
	q.wake()
	return nil
}

// MakeReady ends the delay of every postponed key, for when the reasons for them may be gone. A key that's being
// processed isn't delayed either if that postpones it. The next save has the change.
func (q *Queue) MakeReady() {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now().UTC()
	for key, t := range q.waiting {
		if t.ReadyAt.After(now) {
			t.ReadyAt = now
			q.waiting[key] = t
		}
	}
	for key, t := range q.processing {
		t.undelayed = true
		q.processing[key] = t
	}
	q.wake()
}

// SetLimits replaces how many keys of each agent Run works on at once. An agent that isn't in limits has 1. Don't
// change limits afterwards.
func (q *Queue) SetLimits(limits map[string]int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.limits = limits
	q.wake()
}

// HasReady reports whether a key of agent with at least this priority is ready and waits for its turn. One that's
// still being processed can't have another turn yet.
func (q *Queue) HasReady(agent string, priority int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	for key, t := range q.waiting {
		if _, processing := q.processing[key]; !processing && key.Agent == agent && t.Priority >= priority && !t.ReadyAt.After(now) {
			return true
		}
	}
	return false
}

type requeueError struct{ at time.Time }

func (e *requeueError) Error() string { return "try again at " + e.at.UTC().Format(time.RFC3339) }

// RequeueAt returns an error with which processing postpones its key until t. It can be wrapped,
// to add the reason. Keys that are postponed to exactly the same time keep their order.
func RequeueAt(t time.Time) error { return &requeueError{at: t} }

// Run processes ready keys, with their priority, until ctx ends, then waits for the
// calls to process that are still going. It works on as many keys of each agent at once as SetLimits
// allows. Only one Run may be active at a time.
//
// A key is done when process returns nil or any error but RequeueAt, which is
// only logged. Once ctx has ended, the key is kept whatever process returns, because
// its work may not be over.
func (q *Queue) Run(ctx context.Context, process func(ctx context.Context, key WorkKey, priority int) error) {
	var workers sync.WaitGroup
	defer workers.Wait()
	for ctx.Err() == nil {
		key, priority, readyAt, ok := q.next()
		if ok {
			workers.Go(func() { q.finish(ctx, key, process(ctx, key, priority)) })
			continue
		}
		var ready <-chan time.Time
		if !readyAt.IsZero() {
			ready = time.After(time.Until(readyAt))
		}
		select {
		case <-ctx.Done():
		case <-q.changed:
		case <-ready:
		}
	}
}

// next takes the key to process now. Without one, it returns when the first
// postponed key is ready, or zero if there's none.
func (q *Queue) next() (key WorkKey, priority int, readyAt time.Time, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	busy := map[string]int{}
	for k := range q.processing {
		busy[k.Agent]++
	}
	now := time.Now()
	for k, t := range q.waiting {
		if _, processing := q.processing[k]; processing || busy[k.Agent] >= max(q.limits[k.Agent], 1) {
			continue
		}
		if t.ReadyAt.After(now) {
			if readyAt.IsZero() || t.ReadyAt.Before(readyAt) {
				readyAt = t.ReadyAt
			}
			continue
		}
		if !ok || goesBefore(t, q.waiting[key]) {
			key, ok = k, true
		}
	}
	if ok {
		q.processing[key] = q.waiting[key]
		delete(q.waiting, key)
	}
	return key, q.processing[key].Priority, readyAt, ok
}

func (q *Queue) finish(ctx context.Context, key WorkKey, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	log := clog.FromContext(ctx).With("agent", key.Agent, "source", key.Source, "key", key.Key)
	t := q.processing[key]
	delete(q.processing, key)
	requeue, postponed := errors.AsType[*requeueError](err)
	switch {
	case postponed:
		log.Info("work postponed", "reason", err)
		t.ReadyAt = requeue.at.UTC()
		if t.undelayed {
			t.ReadyAt, t.undelayed = time.Now().UTC(), false
		}
		addTurn(q.waiting, key, t)
	case ctx.Err() != nil:
		t.undelayed = false
		addTurn(q.waiting, key, t)
	case err != nil:
		log.Error("work failed", "err", err)
	}
	// The file still has the key, so a restart repeats work rather than losing it.
	if err := q.saveLocked(); err != nil {
		log.Error("save finished work failed", "err", err)
	}
	q.wake()
}

// addTurn keeps the higher priority and the earlier times of t and a turn that key already has.
func addTurn(turns map[WorkKey]turn, key WorkKey, t turn) {
	if old, ok := turns[key]; ok {
		t.Priority = max(t.Priority, old.Priority)
		if old.ReadyAt.Before(t.ReadyAt) {
			t.ReadyAt = old.ReadyAt
		}
		if old.QueuedAt.Before(t.QueuedAt) {
			t.QueuedAt = old.QueuedAt
		}
	}
	turns[key] = t
}

func goesBefore(a, b turn) bool {
	return cmp.Or(cmp.Compare(b.Priority, a.Priority), a.QueuedAt.Compare(b.QueuedAt)) < 0
}

func (q *Queue) wake() {
	select {
	case q.changed <- struct{}{}:
	default:
	}
}

// saveLocked saves keys that are processed as waiting, so that a crash doesn't lose them.
func (q *Queue) saveLocked() error {
	turns := maps.Clone(q.waiting)
	for key, t := range q.processing {
		addTurn(turns, key, t)
	}
	saved := make([]savedEntry, 0, len(turns))
	for key, t := range turns {
		saved = append(saved, savedEntry{key, t})
	}
	slices.SortFunc(saved, func(a, b savedEntry) int {
		return cmp.Or(cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Source, b.Source), cmp.Compare(a.Key, b.Key))
	})
	if err := statefile.WriteJSON(q.path, saved, 0o750, 0o640); err != nil {
		return fmt.Errorf("save workqueue file: %w", err)
	}
	return nil
}
