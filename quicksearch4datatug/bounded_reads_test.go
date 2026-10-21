package quicksearch4datatug

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

func TestReadBatchBoundedOverlapOrderedAndJoined(t *testing.T) {
	entered := make(chan struct{}, 32)
	release := make(chan struct{})
	done := make(chan []error, 1)
	var active, peak atomic.Int32
	sentinel := errors.New("one denied")
	go func() {
		done <- ReadBatch(context.Background(), 32, func(i int) error {
			n := active.Add(1)
			for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
			}
			entered <- struct{}{}
			<-release
			active.Add(-1)
			if i == 17 {
				return sentinel
			}
			return nil
		})
	}()
	for i := 0; i < ReadConcurrency; i++ {
		<-entered
	}
	if n := active.Load(); n != ReadConcurrency {
		t.Fatal(n)
	}
	close(release)
	outcomes := <-done
	if active.Load() != 0 || peak.Load() != ReadConcurrency || outcomes[17] != sentinel {
		t.Fatal(peak.Load(), outcomes)
	}
	for i, err := range outcomes {
		if i != 17 && err != nil {
			t.Fatal(i, err)
		}
	}
}

func TestReadBatchCancelledStartsNoSourcesAndEmpty(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, err := range ReadBatch(ctx, 20, func(int) error { t.Fatal("source after cancellation"); return nil }) {
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	if len(ReadBatch(ctx, 0, nil)) != 0 {
		t.Fatal("empty batch")
	}
}

type batchTestAuthority struct {
	*testAuthority
	batch func(context.Context, []Document) []error
	calls int
}

func (a *batchTestAuthority) AdmitBatch(ctx context.Context, _ string, _ Access, docs []Document) []error {
	a.calls++
	return a.batch(ctx, docs)
}

func TestBatchAdmissionDeniedBeforeClaimAndMalformedProviderBeforeSource(t *testing.T) {
	s, store, p, base, scope := setup()
	a := &batchTestAuthority{testAuthority: base, batch: func(_ context.Context, docs []Document) []error {
		out := make([]error, len(docs))
		out[len(out)-1] = ErrDenied
		return out
	}}
	s.authority = a
	if _, err := s.Index(context.Background(), "owner", scope, snapshot("Customers", "Orders"), true); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if p.calls != 0 || len(store.data) != 0 {
		t.Fatal("denied batch wrote", p.calls, store.data)
	}
	// A malformed optional batch implementation also fails closed.
	a.batch = func(context.Context, []Document) []error { return nil }
	if _, err := s.Index(context.Background(), "owner", scope, snapshot("Customers"), true); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	a.batch = func(_ context.Context, docs []Document) []error { return make([]error, len(docs)) }
	if _, err := s.Index(context.Background(), "owner", scope, snapshot("Customers", "Orders"), true); err != nil {
		t.Fatal(err)
	}
	p.mutate = func(docs []ProviderDocument) []ProviderDocument { docs[len(docs)-1].Partition = "foreign"; return docs }
	before := a.calls
	if _, err := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"}); !errors.Is(err, ErrProvider) {
		t.Fatal(err)
	}
	if _, err := s.Status(context.Background(), "owner", scope); !errors.Is(err, ErrProvider) {
		t.Fatal(err)
	}
	if a.calls != before {
		t.Fatal("source admission before complete envelope validation")
	}
}

func TestBatchAdmissionFinalRevocationSuppressesAllMetadata(t *testing.T) {
	for _, operation := range []string{"status", "search"} {
		t.Run(operation, func(t *testing.T) {
			s, _, _, base, scope := setup()
			if _, err := s.Index(context.Background(), "owner", scope, snapshot("Customers"), true); err != nil {
				t.Fatal(err)
			}
			a := &batchTestAuthority{testAuthority: base, batch: func(_ context.Context, docs []Document) []error {
				base.mu.Lock()
				base.denied = true
				base.mu.Unlock()
				return make([]error, len(docs))
			}}
			s.authority = a
			if operation == "status" {
				r, e := s.Status(context.Background(), "owner", scope)
				if !errors.Is(e, ErrDenied) || r.DocumentCount != 0 {
					t.Fatal(r, e)
				}
			} else {
				r, e := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"})
				if !errors.Is(e, ErrDenied) || len(r.Items) != 0 {
					t.Fatal(r, e)
				}
			}
		})
	}
}

func TestBatchCancellationReturnsNoStatusOrHits(t *testing.T) {
	for _, op := range []string{"status", "search"} {
		t.Run(op, func(t *testing.T) {
			s, _, _, base, scope := setup()
			if _, err := s.Index(context.Background(), "owner", scope, snapshot("Customers"), true); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s.authority = &batchTestAuthority{testAuthority: base, batch: func(_ context.Context, docs []Document) []error { cancel(); return make([]error, len(docs)) }}
			if op == "status" {
				r, err := s.Status(ctx, "owner", scope)
				if !errors.Is(err, context.Canceled) || r.DocumentCount != 0 {
					t.Fatal(r, err)
				}
			} else {
				r, err := s.Search(ctx, "owner", scope, Query{Q: "Customers"})
				if !errors.Is(err, context.Canceled) || len(r.Items) != 0 {
					t.Fatal(r, err)
				}
			}
		})
	}
}

func TestBatchIndexCancellationBeforeClaim(t *testing.T) {
	s, store, p, base, scope := setup()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.authority = &batchTestAuthority{testAuthority: base, batch: func(_ context.Context, docs []Document) []error { cancel(); return make([]error, len(docs)) }}
	if _, err := s.Index(ctx, "owner", scope, snapshot("Customers"), true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(store.data) != 0 || p.calls != 0 {
		t.Fatal("cancelled request claimed or wrote")
	}
}

func TestBatchSearchDisableWhileReadsAreInFlight(t *testing.T) {
	s, _, _, base, scope := setup()
	if _, err := s.Index(context.Background(), "owner", scope, snapshot("Customers"), true); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	s.authority = &batchTestAuthority{testAuthority: base, batch: func(_ context.Context, docs []Document) []error {
		close(entered)
		<-release
		return make([]error, len(docs))
	}}
	done := make(chan error, 1)
	go func() {
		r, err := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"})
		if len(r.Items) != 0 {
			done <- errors.New("disabled metadata escaped")
			return
		}
		done <- err
	}()
	<-entered
	if _, err := s.Disable(context.Background(), "owner", scope); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}
