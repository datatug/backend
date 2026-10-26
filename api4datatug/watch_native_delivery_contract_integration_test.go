//go:build integration

package api4datatug

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
)

// watchNativeDeliveries models HTTP delivery acknowledgement, not a deployed
// queue retry configuration. Cloud Tasks removes 2xx responses and retries other
// responses: https://docs.cloud.google.com/tasks/docs/reference/rest/v2/projects.locations.queues.tasks#HttpRequest
// This finite fixture policy deliberately fails on saturation or exhaustion.
// Each accepted enqueue has its own delivery identity, even for the same event.
type watchNativeDeliveryPolicy struct {
	capacity, concurrency, maxFailures int
	retryDelay                         time.Duration
	// Optional pure backoff for receiver failures. Cancellation retains the fixed
	// retryDelay and does not consume a failure; fixture bounds remain unchanged.
	failureRetryDelay func(failures int) time.Duration
}
type watchNativeDeliveryStats struct {
	Attempts, Acks, Failures, Exhaustions, CapacityFailures, Cancellations, Pending, HighWater int
}
type watchNativeDelivery struct {
	id                  uint64
	event               string
	due                 time.Time
	failures            int
	inflight, exhausted bool
}
type watchNativeDeliveryEpoch struct {
	ctx     context.Context
	cancel  context.CancelFunc
	process func(context.Context, uint64, string) error
	workers sync.WaitGroup
}
type watchNativeDeliveries struct {
	ctx             context.Context
	cancel          context.CancelFunc
	mu              sync.Mutex
	lifecycle       sync.Mutex
	pending         map[uint64]*watchNativeDelivery
	next            uint64
	activeWorkers   int
	schedulerPasses uint64
	epoch           *watchNativeDeliveryEpoch
	policy          watchNativeDeliveryPolicy
	stats           watchNativeDeliveryStats
	wake            chan struct{}
	done            chan struct{}
	ack             func(string)
	failure         func(error)
}

func newWatchNativeDeliveries(ctx context.Context, policy watchNativeDeliveryPolicy, ack func(string), failure func(error)) *watchNativeDeliveries {
	if policy.capacity < 1 || policy.concurrency < 1 || policy.maxFailures < 1 || policy.retryDelay <= 0 {
		panic("invalid fixture delivery bounds")
	}
	ctx, cancel := context.WithCancel(ctx)
	q := &watchNativeDeliveries{ctx: ctx, cancel: cancel, policy: policy, pending: make(map[uint64]*watchNativeDelivery), wake: make(chan struct{}, 1), done: make(chan struct{}), ack: ack, failure: failure}
	go q.schedule()
	return q
}
func (q *watchNativeDeliveries) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}
func (q *watchNativeDeliveries) enqueue(event string, delay time.Duration) error {
	q.mu.Lock()
	if q.ctx.Err() != nil {
		q.mu.Unlock()
		return q.ctx.Err()
	}
	if len(q.pending) >= q.policy.capacity {
		q.stats.CapacityFailures++
		q.mu.Unlock()
		err := errors.New("fixture delivery capacity exhausted")
		if q.failure != nil {
			q.failure(err)
		}
		return err
	}
	q.next++
	q.pending[q.next] = &watchNativeDelivery{id: q.next, event: event, due: time.Now().Add(delay)}
	if len(q.pending) > q.stats.HighWater {
		q.stats.HighWater = len(q.pending)
	}
	q.mu.Unlock()
	q.signal()
	return nil
}
func (q *watchNativeDeliveries) snapshot() watchNativeDeliveryStats {
	q.mu.Lock()
	defer q.mu.Unlock()
	s := q.stats
	s.Pending = len(q.pending)
	return s
}

// start/stop serialize coordinator generations. Stop clears the dispatcher under
// the same mutex as Add, cancels and joins every old worker before returning.
// Pending deliveries belong to q, not the replaceable coordinator generation.
func (q *watchNativeDeliveries) start(ctx context.Context, process func(context.Context, uint64, string) error) func() {
	q.lifecycle.Lock()
	defer q.lifecycle.Unlock()
	q.mu.Lock()
	if q.epoch != nil {
		q.mu.Unlock()
		panic("fixture delivery coordinator already attached")
	}
	ctx, cancel := context.WithCancel(ctx)
	epoch := &watchNativeDeliveryEpoch{ctx: ctx, cancel: cancel, process: process}
	q.epoch = epoch
	q.mu.Unlock()
	q.signal()
	var once sync.Once
	return func() {
		once.Do(func() {
			q.lifecycle.Lock()
			defer q.lifecycle.Unlock()
			q.mu.Lock()
			if q.epoch == epoch {
				q.epoch = nil
			}
			epoch.cancel()
			q.mu.Unlock()
			epoch.workers.Wait()
			q.signal()
		})
	}
}
func (q *watchNativeDeliveries) close() {
	q.cancel()
	q.signal()
	<-q.done
	q.lifecycle.Lock()
	defer q.lifecycle.Unlock()
	q.mu.Lock()
	epoch := q.epoch
	q.epoch = nil
	if epoch != nil {
		epoch.cancel()
	}
	q.mu.Unlock()
	if epoch != nil {
		epoch.workers.Wait()
	}
}
func (q *watchNativeDeliveries) schedule() {
	defer close(q.done)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		q.mu.Lock()
		q.schedulerPasses++
		if q.ctx.Err() != nil {
			q.mu.Unlock()
			return
		}
		delay := time.Hour
		if epoch := q.epoch; epoch != nil && epoch.ctx.Err() == nil {
			now := time.Now()
			for _, d := range q.pending {
				if d.inflight || d.exhausted {
					continue
				}
				if !d.due.After(now) && q.activeWorkers < q.policy.concurrency {
					d.inflight = true
					q.stats.Attempts++
					q.activeWorkers++
					epoch.workers.Add(1)
					go q.deliver(epoch, d)
				} else if q.activeWorkers < q.policy.concurrency && d.due.Sub(now) < delay {
					delay = d.due.Sub(now)
				}
			}
		}
		q.mu.Unlock()
		if delay < 0 {
			delay = 0
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(delay)
		select {
		case <-q.ctx.Done():
			return
		case <-q.wake:
		case <-timer.C:
		}
	}
}
func (q *watchNativeDeliveries) deliver(epoch *watchNativeDeliveryEpoch, d *watchNativeDelivery) {
	// A slot covers receiver processing AND acknowledgement/exhaustion callbacks.
	// Those callbacks run outside mu and may block or enqueue additional work.
	// Pending/inflight accounting alone cannot bound the full worker lifecycle.
	defer func() {
		q.mu.Lock()
		q.activeWorkers--
		q.mu.Unlock()
		q.signal()
		epoch.workers.Done()
	}()
	err := epoch.process(epoch.ctx, d.id, d.event)
	q.mu.Lock()
	d.inflight = false
	acknowledged := err == nil
	exhausted := false
	if acknowledged {
		delete(q.pending, d.id)
		q.stats.Acks++
	} else if epoch.ctx.Err() != nil || q.ctx.Err() != nil {
		q.stats.Cancellations++
		d.due = time.Now().Add(q.policy.retryDelay)
	} else {
		q.stats.Failures++
		d.failures++
		if d.failures >= q.policy.maxFailures {
			d.exhausted = true
			q.stats.Exhaustions++
			exhausted = true
		} else {
			delay := q.policy.retryDelay
			if q.policy.failureRetryDelay != nil {
				delay = q.policy.failureRetryDelay(d.failures)
			}
			d.due = time.Now().Add(delay)
		}
	}
	q.mu.Unlock()
	if acknowledged && q.ack != nil {
		q.ack(d.event)
	}
	if exhausted && q.failure != nil {
		q.failure(fmt.Errorf("fixture delivery %d exhausted after %d failures", d.id, d.failures))
	}
	q.signal()
}

func watchNativeDeliveryTestQueue(t *testing.T, capacity, failures int, ack func(string), fail func(error)) *watchNativeDeliveries {
	t.Helper()
	q := newWatchNativeDeliveries(t.Context(), watchNativeDeliveryPolicy{capacity: capacity, concurrency: 2, maxFailures: failures, retryDelay: time.Millisecond}, ack, fail)
	t.Cleanup(q.close)
	return q
}
func watchNativeDeliveryAwait(t *testing.T, q *watchNativeDeliveries, condition func(watchNativeDeliveryStats) bool) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		s := q.snapshot()
		if condition(s) {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("delivery condition: %+v", s)
		case <-tick.C:
		}
	}
}
func TestWatchNativeDeliveryRetryIdentityDelayAndNoFailureCredit(t *testing.T) {
	var credit atomic.Int32
	q := watchNativeDeliveryTestQueue(t, 8, 3, func(string) { credit.Add(1) }, func(err error) { t.Error(err) })
	var mu sync.Mutex
	var identities []uint64
	var events []string
	first := make(chan struct{})
	stop := q.start(t.Context(), func(_ context.Context, id uint64, event string) error {
		mu.Lock()
		defer mu.Unlock()
		identities = append(identities, id)
		events = append(events, event)
		if len(identities) == 1 {
			close(first)
			return errors.New("retryable receiver failure")
		}
		return nil
	})
	defer stop()
	started := time.Now()
	if err := q.enqueue("same-event", 30*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
		if time.Since(started) < 30*time.Millisecond {
			t.Fatal("initial delay lost")
		}
	case <-time.After(time.Second):
		t.Fatal("first delivery missing")
	}
	watchNativeDeliveryAwait(t, q, func(s watchNativeDeliveryStats) bool { return s.Acks == 1 })
	stop()
	s := q.snapshot()
	mu.Lock()
	defer mu.Unlock()
	if len(identities) != 2 || identities[0] != identities[1] || events[0] != "same-event" || events[1] != events[0] || s.Attempts != 2 || s.Failures != 1 || credit.Load() != 1 {
		t.Fatalf("identity/accounting: %+v %v credit=%d", s, identities, credit.Load())
	}
}
func TestWatchNativeDeliveryCancelRestartAndJoin(t *testing.T) {
	q := watchNativeDeliveryTestQueue(t, 8, 2, nil, func(err error) { t.Error(err) })
	entered := make(chan uint64, 1)
	joined := make(chan struct{})
	stop := q.start(t.Context(), func(ctx context.Context, id uint64, _ string) error {
		entered <- id
		<-ctx.Done()
		defer close(joined)
		return ctx.Err()
	})
	if err := q.enqueue("pending", 0); err != nil {
		t.Fatal(err)
	}
	var original uint64
	select {
	case original = <-entered:
	case <-time.After(time.Second):
		t.Fatal("worker missing")
	}
	stop()
	select {
	case <-joined:
	default:
		t.Fatal("old worker not joined")
	}
	if s := q.snapshot(); s.Pending != 1 || s.Acks != 0 || s.Cancellations != 1 || s.Exhaustions != 0 {
		t.Fatalf("cancellation: %+v", s)
	}
	stop = q.start(t.Context(), func(_ context.Context, id uint64, event string) error {
		if id != original || event != "pending" {
			t.Errorf("replacement lost identity")
		}
		return nil
	})
	defer stop()
	watchNativeDeliveryAwait(t, q, func(s watchNativeDeliveryStats) bool { return s.Acks == 1 })
}

func TestWatchNativeDeliveryFailureRetryPolicyUsesConsecutiveFailures(t *testing.T) {
	q := watchNativeDeliveryTestQueue(t, 8, 3, nil, func(err error) { t.Error(err) })
	var attempts []time.Time
	var failures []int
	q.policy.failureRetryDelay = func(count int) time.Duration {
		failures = append(failures, count)
		return time.Duration(count) * 20 * time.Millisecond
	}
	stop := q.start(t.Context(), func(context.Context, uint64, string) error {
		attempts = append(attempts, time.Now())
		if len(attempts) <= 2 {
			return errors.New("retryable receiver failure")
		}
		return nil
	})
	defer stop()
	if err := q.enqueue("backoff", 0); err != nil {
		t.Fatal(err)
	}
	watchNativeDeliveryAwait(t, q, func(s watchNativeDeliveryStats) bool { return s.Acks == 1 })
	stop()
	if len(failures) != 2 || failures[0] != 1 || failures[1] != 2 || len(attempts) != 3 || q.snapshot().Failures != 2 {
		t.Fatalf("retry policy lost failure accounting: failures=%v attempts=%d stats=%+v", failures, len(attempts), q.snapshot())
	}
	for i, count := range failures {
		if elapsed := attempts[i+1].Sub(attempts[i]); elapsed < time.Duration(count)*20*time.Millisecond {
			t.Fatalf("failure %d retried before its policy delay: %s", count, elapsed)
		}
	}
}
func TestWatchNativeDeliveryCapacityExhaustionAndEnqueueDuringProcessing(t *testing.T) {
	var reported atomic.Int32
	var credit atomic.Int32
	q := watchNativeDeliveryTestQueue(t, 2, 2, func(string) { credit.Add(1) }, func(error) { reported.Add(1) })
	if err := q.enqueue("exhaust", 0); err != nil {
		t.Fatal(err)
	}
	if err := q.enqueue("occupied", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := q.enqueue("overflow", 0); err == nil {
		t.Fatal("capacity was silently accepted")
	}
	stop := q.start(t.Context(), func(context.Context, uint64, string) error {
		// A receiver can publish while it is processing. Saturation must return,
		// never block a worker waiting for its own in-flight slot to become free.
		if err := q.enqueue("receiver-published", 0); err == nil {
			t.Error("capacity not enforced during processing")
		}
		return errors.New("receiver failed")
	})
	defer stop()
	watchNativeDeliveryAwait(t, q, func(s watchNativeDeliveryStats) bool { return s.Exhaustions == 1 })
	stop()
	s := q.snapshot()
	if s.Attempts != 2 || s.Failures != 2 || s.CapacityFailures != 3 || s.Acks != 0 || s.Pending != 2 || credit.Load() != 0 || reported.Load() != 4 {
		t.Fatalf("bounded failure accounting: %+v reported=%d", s, reported.Load())
	}
}
func TestWatchNativeDeliveryEnqueueDuringProcessingAndConcurrentDuplicates(t *testing.T) {
	q := watchNativeDeliveryTestQueue(t, 128, 3, nil, func(err error) { t.Error(err) })
	var seen sync.Map
	var duplicateID atomic.Bool
	stop := q.start(t.Context(), func(_ context.Context, id uint64, event string) error {
		if _, loaded := seen.LoadOrStore(id, true); loaded {
			duplicateID.Store(true)
		}
		if event == "parent" {
			return q.enqueue("child", 0)
		}
		return nil
	})
	defer stop()
	var writers sync.WaitGroup
	for range 32 {
		writers.Go(func() {
			if err := q.enqueue("duplicate-event", 0); err != nil {
				t.Error(err)
			}
		})
	}
	if err := q.enqueue("parent", 0); err != nil {
		t.Fatal(err)
	}
	writers.Wait()
	watchNativeDeliveryAwait(t, q, func(s watchNativeDeliveryStats) bool { return s.Acks == 34 })
	if duplicateID.Load() || q.snapshot().HighWater > 128 {
		t.Fatal("enqueue identities/bound violated")
	}
}
func TestWatchNativeDeliveryRealServiceAckLossDuplicateAndRevocation(t *testing.T) {
	service, scope := cloudWatchHTTPFixture(t)
	ctx := t.Context()
	sources, err := service.Sources(ctx, "alice", scope)
	if err != nil || len(sources) == 0 {
		t.Fatalf("actual source inventory: %v count=%d", err, len(sources))
	}
	ids := make([]string, 0, len(sources))
	for _, source := range sources {
		ids = append(ids, source.ID)
	}
	request := facade4datatug.WatchEnrollmentRequest{OperationID: "delivery-ack-loss", SourceIDs: ids, Capabilities: []string{}}
	// The actual service resolves the current project owner and persists one
	// operation-bound enrollment. An intentionally lost ack retries that operation.
	var firstID string
	var calls atomic.Int32
	q := watchNativeDeliveryTestQueue(t, 8, 3, nil, func(err error) { t.Error(err) })
	stop := q.start(ctx, func(ctx context.Context, _ uint64, _ string) error {
		result, err := service.EnrollRunner(ctx, "alice", scope, request)
		if err != nil {
			return err
		}
		if calls.Add(1) == 1 {
			firstID = result.Enrollment.ID
			return errors.New("ack lost after persisted enrollment")
		}
		if result.Enrollment.ID != firstID {
			return errors.New("duplicate enrollment identity changed")
		}
		return nil
	})
	if err := q.enqueue("same-domain-operation", 0); err != nil {
		t.Fatal(err)
	}
	watchNativeDeliveryAwait(t, q, func(s watchNativeDeliveryStats) bool { return s.Acks == 1 })
	// A separate delivery for the same event is not silently suppressed.
	if err := q.enqueue("same-domain-operation", 0); err != nil {
		t.Fatal(err)
	}
	watchNativeDeliveryAwait(t, q, func(s watchNativeDeliveryStats) bool { return s.Acks == 2 })
	stop()
	page, err := service.ListEnrollments(ctx, "alice", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Enrollments) != 1 || calls.Load() != 3 {
		t.Fatalf("service idempotence count=%d calls=%d", len(page.Enrollments), calls.Load())
	}
	// Admission on redelivery uses the real service's current enrollment authority.
	// The first successful registration loses its ack, then the owner revokes it.
	enrolled, err := service.EnrollRunner(ctx, "alice", scope, facade4datatug.WatchEnrollmentRequest{OperationID: "delivery-revoke", SourceIDs: request.SourceIDs, Capabilities: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	var statusesMu sync.Mutex
	var statuses []int
	var exhausted atomic.Int32
	revokedQueue := watchNativeDeliveryTestQueue(t, 4, 2, nil, func(error) { exhausted.Add(1) })
	stop = revokedQueue.start(ctx, func(ctx context.Context, _ uint64, _ string) error {
		response := watchHTTPRequest(service, "POST", "/v0/datatug/watch/space/project/demo/v1/watch/runner/register", `{}`, "Bearer "+enrolled.Token)
		statusesMu.Lock()
		statuses = append(statuses, response.Code)
		n := len(statuses)
		statusesMu.Unlock()
		if n == 1 {
			if response.Code != 200 {
				return fmt.Errorf("initial registration status %d", response.Code)
			}
			_, err := service.ChangeEnrollment(ctx, "alice", scope, facade4datatug.WatchEnrollmentMutation{ID: enrolled.Enrollment.ID, ExpectedRevision: enrolled.Enrollment.Revision}, true)
			if err != nil {
				return err
			}
			return errors.New("ack lost; owner revoked before redelivery")
		}
		if response.Code != 403 {
			t.Errorf("new registration after revocation status=%d", response.Code)
		}
		return errors.New("current service authority denied revoked registration")
	})
	defer stop()
	if err := revokedQueue.enqueue("register-retry", 0); err != nil {
		t.Fatal(err)
	}
	watchNativeDeliveryAwait(t, revokedQueue, func(s watchNativeDeliveryStats) bool { return s.Exhaustions == 1 })
	stop()
	statusesMu.Lock()
	defer statusesMu.Unlock()
	if len(statuses) != 2 || statuses[0] != 200 || statuses[1] != 403 || revokedQueue.snapshot().Acks != 0 || exhausted.Load() != 1 {
		t.Fatalf("real revocation outcomes=%v stats=%+v", statuses, revokedQueue.snapshot())
	}
}

func TestWatchNativeDeliveryFixtureCloseJoinsBoundedWorkers(t *testing.T) {
	q := watchNativeDeliveryTestQueue(t, 8, 2, nil, func(err error) { t.Error(err) })
	entered := make(chan struct{}, 8)
	var active, high atomic.Int32
	stop := q.start(t.Context(), func(ctx context.Context, _ uint64, _ string) error {
		n := active.Add(1)
		for previous := high.Load(); n > previous; previous = high.Load() {
			if high.CompareAndSwap(previous, n) {
				break
			}
		}
		defer active.Add(-1)
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	defer stop()
	for range 8 {
		if err := q.enqueue("pending", 0); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("bounded worker not started")
		}
	}
	if high.Load() != 2 {
		t.Fatalf("worker bound %d", high.Load())
	}
	q.close()
	if active.Load() != 0 || q.snapshot().Acks != 0 {
		t.Fatal("fixture close did not join unacknowledged workers")
	}
	if err := q.enqueue("after-close", 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("closed enqueue %v", err)
	}
	select {
	case <-q.done:
	default:
		t.Fatal("scheduler not joined")
	}
}

// Force a scheduler pass after enqueue while both callback slots are held.
// Observing the pass under mu means dispatch decisions for that pass finished;
// this does not rely on a sleep or absence of scheduling to prove the bound.
func TestWatchNativeDeliveryCallbacksRetainWorkerSlots(t *testing.T) {
	for _, exhaust := range []bool{false, true} {
		name := "acknowledgement"
		if exhaust {
			name = "exhaustion"
		}
		t.Run(name, func(t *testing.T) {
			entered := make(chan struct{}, 8)
			release := make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			callback := func() { entered <- struct{}{}; <-release }
			ack := func(string) { callback() }
			fail := func(error) { callback() }
			if exhaust {
				ack = nil
			} else {
				fail = func(err error) { t.Error(err) }
			}
			q := watchNativeDeliveryTestQueue(t, 8, 1, ack, fail)
			stop := q.start(t.Context(), func(context.Context, uint64, string) error {
				if exhaust {
					return errors.New("receiver failure exhausting finite policy")
				}
				return nil
			})
			// Release callbacks before joining, including on Fatal/Goexit.
			defer func() { unblock(); stop() }()
			for range 2 {
				if err := q.enqueue("held", 0); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("callback missing")
				}
			}
			if err := q.enqueue("third", 0); err != nil {
				t.Fatal(err)
			}
			q.mu.Lock()
			before := q.schedulerPasses
			q.mu.Unlock()
			// Require a fresh full pass after third is already pending, even
			// if its enqueue wakeup was consumed before reading the counter.
			q.signal()
			deadline := time.NewTimer(3 * time.Second)
			defer deadline.Stop()
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			for {
				q.mu.Lock()
				passed := q.schedulerPasses > before
				active := q.activeWorkers
				attempts := q.stats.Attempts
				q.mu.Unlock()
				if passed {
					if attempts != 2 || active != 2 {
						t.Fatalf("callback worker bound attempts=%d active=%d", attempts, active)
					}
					break
				}
				select {
				case <-deadline.C:
					t.Fatal("scheduler did not evaluate third delivery")
				case <-tick.C:
				}
			}
			unblock()
			watchNativeDeliveryAwait(t, q, func(s watchNativeDeliveryStats) bool { return s.Attempts == 3 })
			stop()
			q.mu.Lock()
			active := q.activeWorkers
			q.mu.Unlock()
			if active != 0 {
				t.Fatalf("callback worker slot leaked: %d", active)
			}
		})
	}
}
