package proxy

import (
	"context"
	"sync"
)

type outcomeTracker struct {
	mu      sync.Mutex
	outcome Outcome
}

func (t *outcomeTracker) Set(outcome Outcome) {
	t.mu.Lock()
	t.outcome = outcome
	t.mu.Unlock()
}

func (t *outcomeTracker) Get() Outcome {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.outcome
}

type trackerContextKey struct{}

func withTracker(ctx context.Context, tracker *outcomeTracker) context.Context {
	return context.WithValue(ctx, trackerContextKey{}, tracker)
}

func trackerFromContext(ctx context.Context) *outcomeTracker {
	tracker, _ := ctx.Value(trackerContextKey{}).(*outcomeTracker)
	return tracker
}
