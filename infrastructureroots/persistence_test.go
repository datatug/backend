package infrastructureroots

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	firebase "github.com/sneat-co/sneat-go-core/firestorepolicy"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestInfrastructureRootsMemoryPersistence(t *testing.T) {
	db, err := firebase.ProtectRootCollections(sneatcoretesting.NewMemoryDB())
	if err != nil {
		t.Fatal(err)
	}
	infrastructurePersistenceContract(t, db)
}

// The same durable lifecycle runs through the default placement policy against
// Firestore-profile memory and the real native SDK. Every assertion reloads the
// stored record, including the complete Core CheckRun and pending Alert shapes.
func infrastructurePersistenceContract(t *testing.T, db dal.DB) {
	t.Helper()
	ctx := context.Background()
	f := setupWithDB(t, db)
	baseline := append(append([]string(nil), f.m.registry.ApprovedRoots...), f.m.registry.LegacyRoots...)
	f.names = baseline
	evidence := func() Evidence {
		t.Helper()
		s := f.state(t)
		var e Evidence
		key := record.NewKeyWithParentAndID(rootKey(), "infrastructureEvidence", fmt.Sprintf("roots-%d", s.Fence))
		if err := db.Get(ctx, record.NewRecordWithData(key, &e)); err != nil {
			t.Fatal(err)
		}
		if e.RegistryDigest != f.m.digest || e.CatalogDigest != f.m.o.CatalogDigest || e.CatalogRevision != f.m.o.CatalogRevision {
			t.Fatal("evidence lost evaluated identity")
		}
		return e
	}
	deliver := func() {
		t.Helper()
		if sent, err := f.m.DeliverPending(ctx); !sent || err != nil {
			t.Fatal(sent, err)
		}
		if len(f.state(t).Pending) != 0 {
			t.Fatal("acknowledged alert still pending")
		}
	}
	f.run(t)
	s := f.state(t)
	if s.Status != "healthy" || s.Fence != 1 || s.Sequence != 0 || len(s.Pending) != 0 || !s.LastSuccess.Equal(f.now) || s.SuccessRegistryDigest != f.m.digest || s.SuccessCatalogDigest != f.m.o.CatalogDigest || s.SuccessCatalogRevision != f.m.o.CatalogRevision {
		t.Fatal("initial durable state/pins incorrect")
	}
	e := evidence()
	if e.Status != "healthy" || len(e.Legacy) != len(f.m.registry.LegacyRoots) || len(e.Unexpected) != 0 || e.Run == nil || e.Run.ExecutionStatus != "completed" || e.Run.Outcome != "pass" || len(e.Run.Steps) != 1 || len(e.Run.Definition.Steps) != 1 || e.Run.Definition.Steps[0].Validators[0].Expected == nil || e.Run.Definition.Steps[0].Validators[0].Expected.Str != "0" {
		t.Fatalf("baseline evidence did not roundtrip: %+v", e)
	}
	if ran, err := f.m.RunDue(ctx); ran || err != nil {
		t.Fatal("unchanged schedule ran", err)
	}
	f.now = f.now.Add(24 * time.Hour)
	f.names = append(append([]string(nil), baseline...), "unapproved-test-root")
	f.run(t)
	e = evidence()
	s = f.state(t)
	if e.Run == nil || e.Run.Outcome != "fail" || len(e.Run.Steps[0].Validators) != 1 || e.Run.Steps[0].RowCount != 1 || len(s.Pending) != 1 || len(s.Pending[0].Unexpected) != 1 || s.Pending[0].CatalogRevision != f.m.o.CatalogRevision {
		t.Fatal("unknown alert/evaluation did not roundtrip")
	}
	id := s.Pending[0].ID
	f.errorSend = errors.New("test provider unavailable")
	if sent, err := f.m.DeliverPending(ctx); !sent || err == nil {
		t.Fatal("provider failure not returned")
	}
	if s = f.state(t); len(s.Pending) != 1 || s.Pending[0].ID != id || !s.DeliveryLeaseUntil.IsZero() {
		t.Fatal("failed send lost retry")
	}
	// Reconstruct the monitor over the same durable store before retrying.
	restarted, err := New(f.m.o)
	if err != nil {
		t.Fatal(err)
	}
	f.m = restarted
	f.errorSend = nil
	deliver()
	if len(f.sent) != 2 || f.sent[0].ID != f.sent[1].ID || f.state(t).DeliveryFence != 2 {
		t.Fatal("retry identity/fence changed")
	}
	f.now = f.now.Add(24 * time.Hour)
	f.run(t)
	if len(f.state(t).Pending) != 0 {
		t.Fatal("unchanged unknown roots duplicated alert")
	}
	f.now = f.now.Add(24 * time.Hour)
	f.names = baseline
	f.run(t)
	if s = f.state(t); s.Status != "healthy" || len(s.Pending) != 1 || s.Pending[0].Kind != "healthy" {
		t.Fatal("recovery missing")
	}
	deliver()
	lastSuccess := f.state(t).LastSuccess
	observerOptions := f.m.o
	observerOptions.ListRoots = nil
	observer, err := NewObserver(observerOptions)
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(30 * time.Hour)
	if err = observer.CheckFreshness(ctx); err != nil {
		t.Fatal(err)
	}
	if s = f.state(t); !s.Stale || len(s.Pending) != 1 || s.Pending[0].Kind != "stale" || !s.LastSuccess.Equal(lastSuccess) {
		t.Fatal("independent freshness altered source success")
	}
	sequence := s.Sequence
	if err = observer.CheckFreshness(ctx); err != nil {
		t.Fatal(err)
	}
	if f.state(t).Sequence != sequence {
		t.Fatal("freshness duplicated")
	}
	deliver()
	f.sourceErr = errors.New("test partial source failure")
	if ran, err := f.m.RunDue(ctx); !ran || err == nil {
		t.Fatal("source failure not returned")
	}
	if s = f.state(t); !s.LastSuccess.Equal(lastSuccess) || s.Status != "source-failure" || !s.NextRun.Equal(f.now.Add(15*time.Minute)) {
		t.Fatal("source failure lost last success/retry")
	}
	if e = evidence(); e.Run != nil || e.Status != "source-failure" {
		t.Fatal("source failure became healthy evidence")
	}
	deliver()
	f.now = f.now.Add(15 * time.Minute)
	f.sourceErr = nil
	f.run(t)
	deliver()
	if err = observer.CheckFreshness(ctx); err != nil {
		t.Fatal(err)
	}
	if s = f.state(t); s.Stale || len(s.Pending) != 1 || s.Pending[0].Kind != "freshness-recovered" {
		t.Fatal("freshness recovery missing")
	}
	deliver()
	// An expired owner must not overwrite a takeover's real durable result.
	originalList := f.m.o.ListRoots
	entered := false
	f.now = f.now.Add(24 * time.Hour)
	f.m.o.ListRoots = func(ctx context.Context, p, d string) ([]string, error) {
		if !entered {
			entered = true
			if ran, err := f.m.RunDue(ctx); ran || err != nil {
				t.Fatal("concurrent live lease acquired", err)
			}
			f.now = f.now.Add(leaseDuration)
			if _, err := f.m.RunDue(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return originalList(ctx, p, d)
	}
	if _, err := f.m.RunDue(ctx); !errors.Is(err, ErrFenced) {
		t.Fatal("expired source fence accepted", err)
	}
	if s = f.state(t); s.Status != "healthy" || !s.LeaseUntil.IsZero() || len(s.Pending) != 0 {
		t.Fatal("takeover state overwritten")
	}
}

// Corrupt signed values and exhausted counters cannot create/reuse an owner or
// alert ID. Calls leave the durable record and provider untouched on rejection.
func TestPersistedCounterBounds(t *testing.T) {
	for _, field := range []string{"scan", "sequence", "delivery"} {
		for _, value := range []int64{-1} {
			t.Run(fmt.Sprintf("%s/%d", field, value), func(t *testing.T) {
				f := setup(t)
				s := State{Pending: []Alert{{ID: "existing"}}}
				switch field {
				case "scan":
					s.Fence = value
				case "sequence":
					s.Sequence = value
				case "delivery":
					s.DeliveryFence = value
				}
				f.put(t, s)
				var err error
				switch field {
				case "scan":
					_, err = f.m.RunDue(context.Background())
				case "sequence":
					err = f.m.CheckFreshness(context.Background())
				case "delivery":
					_, err = f.m.DeliverPending(context.Background())
				}
				if !errors.Is(err, ErrInvalidState) {
					t.Fatal("invalid/exhausted counter accepted", err)
				}
				after := f.state(t)
				if after.Fence != s.Fence || after.Sequence != s.Sequence || after.DeliveryFence != s.DeliveryFence || len(after.Pending) != 1 || len(f.sent) != 0 || f.calls != 0 {
					t.Fatal("rejected state changed or external call occurred")
				}
			})
		}
	}
}

func TestCounterExhaustionDoesNotWrap(t *testing.T) {
	counter := int64(1<<63 - 1)
	if err := advanceCounter(&counter); !errors.Is(err, ErrInvalidState) || counter != 1<<63-1 {
		t.Fatal("counter wrapped", counter, err)
	}
}

// The memory adapter's JSON clone cannot preserve MaxInt64 (it converts through
// float64). Inject an exact decoded snapshot to exercise overflow handling at
// each business entrypoint; the native test additionally persists this value.
type exhaustedCounterDB struct {
	dal.DB
	state State
}

func (d exhaustedCounterDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, _ ...dal.TransactionOption) error {
	return worker(ctx, exhaustedCounterTx{state: d.state})
}

type exhaustedCounterTx struct {
	dal.ReadwriteTransaction
	state State
}

func (tx exhaustedCounterTx) Get(_ context.Context, r record.Record) error {
	*r.Data().(*State) = tx.state
	return nil
}
func TestCounterExhaustionRejectsBusinessOperations(t *testing.T) {
	for _, field := range []string{"scan", "sequence", "delivery"} {
		t.Run(field, func(t *testing.T) {
			f := setup(t)
			s := State{Pending: []Alert{{ID: "existing"}}}
			switch field {
			case "scan":
				s.Fence = 1<<63 - 1
			case "sequence":
				s.Sequence = 1<<63 - 1
			case "delivery":
				s.DeliveryFence = 1<<63 - 1
			}
			f.m.o.DB = exhaustedCounterDB{state: s}
			var err error
			switch field {
			case "scan":
				_, err = f.m.RunDue(context.Background())
			case "sequence":
				err = f.m.CheckFreshness(context.Background())
			case "delivery":
				_, err = f.m.DeliverPending(context.Background())
			}
			if !errors.Is(err, ErrInvalidState) || len(f.sent) != 0 || f.calls != 0 {
				t.Fatal("exhausted state attempted work", err)
			}
		})
	}
}
