package quicksearch4datatug

import (
	"context"
	"sync"
	"time"
)

// Timings records stage durations only: no query text, scope, metadata or tokens.
type Timings struct {
	mu     sync.Mutex
	stages map[string]time.Duration
}
type timingsKey struct{}
type searchPathKey struct{}

// WithTimings returns a context whose Service calls record stage durations into the recorder.
func WithTimings(ctx context.Context) (context.Context, *Timings) {
	t := &Timings{stages: map[string]time.Duration{}}
	return context.WithValue(ctx, timingsKey{}, t), t
}

// Add accumulates a stage duration.
func (t *Timings) Add(stage string, d time.Duration) {
	t.mu.Lock()
	t.stages[stage] += d
	t.mu.Unlock()
}

// Stage returns the accumulated duration of a stage (zero when it never ran).
func (t *Timings) Stage(stage string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stages[stage]
}

// stage starts timing a stage; call the result to stop. A context without a recorder is a no-op.
func stage(ctx context.Context, name string) func() {
	t, _ := ctx.Value(timingsKey{}).(*Timings)
	if t == nil {
		return func() {}
	}
	start := time.Now()
	return func() { t.Add(name, time.Since(start)) }
}

// IsSearchPath reports whether the authority is being resolved for a search request,
// which needs repository visibility and the actor's read access but not the manifest
// or management rights.
func IsSearchPath(ctx context.Context) bool {
	v, _ := ctx.Value(searchPathKey{}).(bool)
	return v
}

type actorKey struct{}

func withActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, actorKey{}, actor)
}
func actorFrom(ctx context.Context) string {
	v, _ := ctx.Value(actorKey{}).(string)
	return v
}
