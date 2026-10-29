package facade4datatug

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-cli/pkg/watch"
)

type watchCancelAtPermitContext struct {
	context.Context
	checks int
}

func (ctx *watchCancelAtPermitContext) Err() error {
	ctx.checks++
	if ctx.checks > 1 {
		return context.Canceled
	}
	return nil
}

func TestWatchProjectWriteAdmissionCancellationBeforeAndAtPermitNeverDispatches(t *testing.T) {
	a := new(watchProjectWriteAdmission)
	key := [2]string{"space", "project"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, ctx := range []context.Context{ctx, &watchCancelAtPermitContext{Context: context.Background()}} {
		release, err := a.acquire(ctx, key)
		if release != nil || !errors.Is(err, context.Canceled) || len(a.projects) != 0 {
			t.Fatalf("cancelled caller acquired/leaked permit: err=%v projects=%d", err, len(a.projects))
		}
	}
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	release, err := a.acquire(ctx, key)
	if err != nil {
		t.Fatal("cancellation lost the permit", err)
	}
	release()
}

func TestWatchProjectWriteAdmissionReleasesOnSDKErrorOrPanic(t *testing.T) {
	for _, mode := range []string{"error", "panic"} {
		t.Run(mode, func(t *testing.T) {
			a := new(watchProjectWriteAdmission)
			failure := errors.New("SDK transaction failed")
			db := watchProjectWriteDB{DB: watchWriteAdmissionDB{call: func(context.Context, dal.RWTxWorker, []dal.TransactionOption) error {
				if mode == "panic" {
					panic(failure)
				}
				return failure
			}}, admission: a, key: [2]string{"space", "project"}}
			panicked := false
			func() {
				defer func() {
					if recovered := recover(); recovered != nil {
						if recovered != failure {
							t.Fatal(recovered)
						}
						panicked = true
					}
				}()
				if err := db.RunReadwriteTransaction(context.Background(), nil); !errors.Is(err, failure) {
					t.Fatal("SDK error changed", err)
				}
			}()
			if panicked != (mode == "panic") || len(a.projects) != 0 {
				t.Fatalf("SDK failure leaked its admission: panic=%v projects=%d", panicked, len(a.projects))
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			release, err := a.acquire(ctx, db.key)
			if err != nil {
				t.Fatal("SDK failure lost permit", err)
			}
			release()
		})
	}
}

func TestWatchStoreWriteAdmissionUsesOneProjectGateAcrossEnvironments(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	key := [2]string{f.scope.SpaceID, f.scope.ProjectID}
	release, err := f.s.writeAdmission.acquire(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, environment := range []string{f.scope.Environment, "other-environment"} {
		scope := f.scope
		scope.Environment = environment
		authorized := false
		store, err := f.s.storeBeforeDefinition(scope, func(context.Context, dal.ReadTransaction) error { authorized = true; return nil }, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
		err = store.RegisterRunner(ctx, watch.RunnerIdentity{ID: "runner", Scope: scope.Scope()})
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || authorized {
			t.Fatalf("environment selected another gate or dispatched after deadline: environment=%s authorized=%v err=%v", environment, authorized, err)
		}
	}
	for _, other := range [][2]string{{key[0], "other-project"}, {"other-space", key[1]}} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		releaseOther, err := f.s.writeAdmission.acquire(ctx, other)
		cancel()
		if err != nil {
			t.Fatal("unrelated project serialized", err)
		}
		releaseOther()
	}
}

type watchWriteAdmissionDB struct {
	dal.DB
	call func(context.Context, dal.RWTxWorker, []dal.TransactionOption) error
}

func (db watchWriteAdmissionDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.call(ctx, worker, options)
}

func TestWatchProjectWriteAdmissionSerializesOnlySameProjectAndCleansIdleEntries(t *testing.T) {
	a := new(watchProjectWriteAdmission)
	key := [2]string{"space", "project"}
	release, err := a.acquire(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	otherRelease, err := a.acquire(context.Background(), [2]string{"space", "other"})
	if err != nil {
		t.Fatal(err)
	}
	otherRelease()
	var dispatched atomic.Int32
	db := watchProjectWriteDB{DB: watchWriteAdmissionDB{call: func(context.Context, dal.RWTxWorker, []dal.TransactionOption) error { dispatched.Add(1); return nil }}, admission: a, key: key}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if err := db.RunReadwriteTransaction(ctx, nil); !errors.Is(err, context.DeadlineExceeded) || dispatched.Load() != 0 {
		t.Fatalf("waiting request dispatched or extended its deadline: calls=%d err=%v", dispatched.Load(), err)
	}
	release()
	release() // Idempotent release cannot mint a second permit.
	if len(a.projects) != 0 {
		t.Fatal("idle project admission survived its last caller")
	}
	if err := db.RunReadwriteTransaction(context.Background(), nil); err != nil || dispatched.Load() != 1 {
		t.Fatal("project did not resume after cancellation", err)
	}
	if len(a.projects) != 0 {
		t.Fatal("completed project admission leaked")
	}
}

func TestWatchProjectWriteAdmissionNeverOverlapsSameProjectSDKTransactions(t *testing.T) {
	a := new(watchProjectWriteAdmission)
	var active, maximum atomic.Int32
	started := make(chan struct{})
	finish := make(chan struct{})
	base := watchWriteAdmissionDB{call: func(context.Context, dal.RWTxWorker, []dal.TransactionOption) error {
		current := active.Add(1)
		for old := maximum.Load(); current > old && !maximum.CompareAndSwap(old, current); old = maximum.Load() {
		}
		select {
		case started <- struct{}{}:
		case <-finish:
		}
		<-finish
		active.Add(-1)
		return nil
	}}
	db := watchProjectWriteDB{DB: base, admission: a, key: [2]string{"space", "project"}}
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := db.RunReadwriteTransaction(context.Background(), nil); err != nil {
				t.Error(err)
			}
		}()
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first SDK transaction not dispatched")
	}
	close(finish)
	group.Wait()
	if maximum.Load() != 1 || len(a.projects) != 0 {
		t.Fatalf("SDK transactions overlapped or leaked: max=%d projects=%d", maximum.Load(), len(a.projects))
	}
}

func TestWatchProjectWriteAdmissionKeepsCurrentSDKRetryContextAndOriginalDeadline(t *testing.T) {
	a := new(watchProjectWriteAdmission)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	wantDeadline, _ := ctx.Deadline()
	db := watchProjectWriteDB{DB: watchAdmissionDB{watchRetryContextDB{}}, admission: a, key: [2]string{"space", "project"}}
	attempts := 0
	err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, _ dal.ReadwriteTransaction) error {
		attempts++
		state := watchAdmission(ctx)
		deadline, ok := ctx.Deadline()
		if state == nil || state.reads != 0 || len(state.bundles) != 0 || !ok || !deadline.Equal(wantDeadline) {
			return errors.New("admission reused prior authority/budget or extended deadline")
		}
		state.reads = watchAdmissionReads
		state.bundles["stale"] = WatchExecutionBundle{}
		return nil
	})
	if err != nil || attempts != 2 || len(a.projects) != 0 {
		t.Fatalf("retry contract changed: attempts=%d err=%v", attempts, err)
	}
}
