package infrastructureroots

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
)

var errInjected = errors.New("injected storage failure")

type faultDB struct {
	dal.DB
	call, failCall, failSet int
	failGet                 bool
}

func (d *faultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	d.call++
	call := d.call
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if call == d.failCall {
			return worker(ctx, &faultTx{ReadwriteTransaction: tx, failGet: d.failGet, failSet: d.failSet})
		}
		return worker(ctx, tx)
	}, opts...)
}

type faultTx struct {
	dal.ReadwriteTransaction
	failGet       bool
	failSet, sets int
}

func (tx *faultTx) Get(ctx context.Context, r record.Record) error {
	if tx.failGet {
		return errInjected
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx *faultTx) Set(ctx context.Context, r record.Record) error {
	tx.sets++
	if tx.sets == tx.failSet {
		return errInjected
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}
func TestStorageFaultsRemainRetryable(t *testing.T) {
	for _, tc := range []struct {
		name      string
		method    string
		call, set int
		get       bool
	}{
		{"acquire-read", "run", 1, 0, true}, {"acquire-write", "run", 1, 1, false}, {"commit-read", "run", 2, 0, true}, {"evidence-write", "run", 2, 1, false}, {"state-write", "run", 2, 2, false},
		{"fresh-read", "fresh", 1, 0, true}, {"fresh-write", "fresh", 1, 1, false},
		{"deliver-read", "send", 1, 0, true}, {"deliver-write", "send", 1, 1, false}, {"ack-read", "send", 2, 0, true}, {"ack-write", "send", 2, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			if tc.method == "send" {
				f.names = []string{"new"}
				f.run(t)
			}
			raw := f.m.o.DB
			f.m.o.DB = &faultDB{DB: raw, failCall: tc.call, failSet: tc.set, failGet: tc.get}
			var e error
			switch tc.method {
			case "run":
				_, e = f.m.RunDue(ctx)
			case "fresh":
				e = f.m.CheckFreshness(ctx)
			case "send":
				_, e = f.m.DeliverPending(ctx)
			}
			if !errors.Is(e, errInjected) {
				t.Fatal(e)
			}
			f.m.o.DB = raw
			f.now = f.now.Add(leaseDuration)
			switch tc.method {
			case "run":
				f.run(t)
			case "fresh":
				if e = f.m.CheckFreshness(ctx); e != nil {
					t.Fatal(e)
				}
			case "send":
				if _, e = f.m.DeliverPending(ctx); e != nil {
					t.Fatal(e)
				}
			}
		})
	}
}
func TestRunLeaseTakeoverFencesOldResult(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	original := f.m.o.ListRoots
	f.m.o.ListRoots = func(ctx context.Context, p, d string) ([]string, error) {
		// A competitor cannot acquire a live lease.
		if ran, e := f.m.RunDue(ctx); ran || e != nil {
			t.Fatal(ran, e)
		}
		f.now = f.now.Add(leaseDuration)
		f.m.o.ListRoots = original
		f.names = []string{"newer"}
		f.run(t)
		return []string{"older"}, nil
	}
	if _, e := f.m.RunDue(ctx); !errors.Is(e, ErrFenced) {
		t.Fatal(e)
	}
	s := f.state(t)
	if s.Fence != 2 || len(s.Pending) != 1 || s.Pending[0].Unexpected[0] != "newer" {
		t.Fatalf("%+v", s)
	}
}
func TestDeliveryLeaseTakeoverFencesOldAck(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.names = []string{"new"}
	f.run(t)
	original := f.m.o.SendAlert
	f.m.o.SendAlert = func(ctx context.Context, a Alert) error {
		if sent, e := f.m.DeliverPending(ctx); sent || e != nil {
			t.Fatal(sent, e)
		}
		f.now = f.now.Add(leaseDuration)
		f.m.o.SendAlert = original
		if _, e := f.m.DeliverPending(ctx); e != nil {
			t.Fatal(e)
		}
		return nil
	}
	if _, e := f.m.DeliverPending(ctx); !errors.Is(e, ErrFenced) {
		t.Fatal(e)
	}
	if len(f.state(t).Pending) != 0 {
		t.Fatal("new ack overwritten")
	}
}
func TestCapacityAndExpiry(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	s := State{Pending: make([]Alert, maxPending)}
	f.put(t, s)
	if _, e := f.m.RunDue(ctx); !errors.Is(e, ErrOutboxFull) {
		t.Fatal(e)
	}
	if e := f.m.CheckFreshness(ctx); !errors.Is(e, ErrOutboxFull) {
		t.Fatal(e)
	}
	s.Pending = nil
	f.put(t, s)
	original := f.m.o.ListRoots
	f.m.o.ListRoots = func(ctx context.Context, p, d string) ([]string, error) {
		s := f.state(t)
		s.Pending = make([]Alert, maxPending)
		f.put(t, s)
		return []string{"new"}, nil
	}
	if _, e := f.m.RunDue(ctx); !errors.Is(e, ErrOutboxFull) {
		t.Fatal(e)
	}
	f.m.o.ListRoots = original
	s = State{}
	f.put(t, s)
	f.m.o.ListRoots = func(context.Context, string, string) ([]string, error) {
		f.now = f.now.Add(leaseDuration)
		return nil, nil
	}
	if _, e := f.m.RunDue(ctx); !errors.Is(e, ErrFenced) {
		t.Fatal(e)
	}
	f.m.o.ListRoots = original
	s = State{}
	f.put(t, s)
	f.names = []string{"new"}
	f.run(t)
	f.m.o.SendAlert = func(context.Context, Alert) error { f.now = f.now.Add(leaseDuration); return nil }
	if _, e := f.m.DeliverPending(ctx); !errors.Is(e, ErrFenced) {
		t.Fatal(e)
	}
}
func TestConcurrentWorkersAcquireOneLease(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	f.m.o.ListRoots = func(context.Context, string, string) ([]string, error) {
		close(started)
		<-release
		return []string{"new"}, nil
	}
	go func() { _, e := f.m.RunDue(ctx); done <- e }()
	<-started
	if ran, e := f.m.RunDue(ctx); ran || e != nil {
		t.Fatal(ran, e)
	}
	close(release)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	if s := f.state(t); s.Fence != 1 || len(s.Pending) != 1 {
		t.Fatalf("%+v", s)
	}
}
func TestEvaluationFailurePreservesSuccess(t *testing.T) {
	f := setup(t)
	f.m.check.ID = "invalid"
	if _, e := f.m.RunDue(context.Background()); e == nil {
		t.Fatal("invalid evaluation accepted")
	}
	if s := f.state(t); s.Status != "source-failure" || !s.LastSuccess.IsZero() {
		t.Fatal(s)
	}
}
