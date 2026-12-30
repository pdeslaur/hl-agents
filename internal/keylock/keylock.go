// Package keylock has a lock per key.
package keylock

import (
	"context"
	"sync"
)

// Locks has a lock per key. The zero value is ready to use.
type Locks struct {
	mu    sync.Mutex
	byKey map[string]chan struct{}
}

// Lock waits for key's lock, or returns an error when ctx ends first.
func (l *Locks) Lock(ctx context.Context, key string) (unlock func(), err error) {
	l.mu.Lock()
	if l.byKey == nil {
		l.byKey = map[string]chan struct{}{}
	}
	held, ok := l.byKey[key]
	if !ok {
		held = make(chan struct{}, 1)
		l.byKey[key] = held
	}
	l.mu.Unlock()
	select {
	case held <- struct{}{}:
		return func() { <-held }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
