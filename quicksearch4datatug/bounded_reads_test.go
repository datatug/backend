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
	// Status reads persisted state only: neither provider nor source admission.
	if st, err := s.Status(context.Background(), "owner", scope); err != nil || st.DocumentCount != 2 {
		t.Fatal(st, err)
	}
	if a.calls != before {
		t.Fatal("search/status admitted items")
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

func TestSearchDisableWhileProviderSearchIsInFlight(t *testing.T) {
	s, _, p, _, scope := setup()
	if _, err := s.Index(context.Background(), "owner", scope, snapshot("Customers"), true); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	p.searchHook = func() {
		select {
		case <-entered:
		default:
			close(entered)
			<-release
		}
	}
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
	p.searchHook = nil
	if _, err := s.Disable(context.Background(), "owner", scope); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}
