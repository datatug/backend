package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

var errNativeCoverageRead = errors.New("native shipping read failure")

// Delegate genuine transactions and inject one documented DAL read failure.
// Counting the successful read path gives each failure an actual owning read,
// including the final reauthorization transaction, rather than a fake result.
type nativeCoverageDB struct {
	dal.DB
	calls, failAt int
}

func (db *nativeCoverageDB) read() error {
	db.calls++
	if db.calls == db.failAt {
		return errNativeCoverageRead
	}
	return nil
}
func (db *nativeCoverageDB) Get(ctx context.Context, r record.Record) error {
	if e := db.read(); e != nil {
		return e
	}
	return db.DB.Get(ctx, r)
}
func (db *nativeCoverageDB) RunReadonlyTransaction(ctx context.Context, w dal.ROTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(c context.Context, tx dal.ReadTransaction) error {
		return w(c, nativeCoverageRO{ReadTransaction: tx, db: db})
	}, o...)
}
func (db *nativeCoverageDB) RunReadwriteTransaction(ctx context.Context, w dal.RWTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(c context.Context, tx dal.ReadwriteTransaction) error {
		return w(c, nativeCoverageRW{ReadwriteTransaction: tx, db: db})
	}, o...)
}

type nativeCoverageRO struct {
	dal.ReadTransaction
	db *nativeCoverageDB
}

func (tx nativeCoverageRO) Get(ctx context.Context, r record.Record) error {
	if e := tx.db.read(); e != nil {
		return e
	}
	return tx.ReadTransaction.Get(ctx, r)
}
func (tx nativeCoverageRO) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if e := tx.db.read(); e != nil {
		return nil, e
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

type nativeCoverageRW struct {
	dal.ReadwriteTransaction
	db *nativeCoverageDB
}

func (tx nativeCoverageRW) Get(ctx context.Context, r record.Record) error {
	if e := tx.db.read(); e != nil {
		return e
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx nativeCoverageRW) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if e := tx.db.read(); e != nil {
		return nil, e
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

func nativeCoverageEveryRead(t *testing.T, s *DetectiveService, run func() (any, error)) {
	t.Helper()
	base := s.project.db
	defer func() { s.project.db = base }()
	count := &nativeCoverageDB{DB: base}
	s.project.db = count
	_, err := run()
	assetAssert.NoError(t, err)
	if count.calls == 0 {
		t.Fatal("no genuine reads observed")
	}
	for n := 1; n <= count.calls; n++ {
		t.Run(fmt.Sprintf("read-%d", n), func(t *testing.T) {
			db := &nativeCoverageDB{DB: base, failAt: n}
			s.project.db = db
			out, e := run()
			if e == nil || !reflect.ValueOf(out).IsZero() {
				t.Fatalf("read failure published partial value: read=%d error=%v type=%T", n, e, out)
			}
		})
	}
}
func TestNativeCoveragePublicOperationsRefuseEveryStorageReadFailure(t *testing.T) {
	ctx := context.Background()
	s, a, m := nativeSemanticMappingFixture(t)
	operations := []struct {
		name string
		run  func() (any, error)
	}{
		{"schema", func() (any, error) {
			return s.ReadNativeSemanticSchema(ctx, "actor", a.SpaceID, a.ProjectID, "demo", a.SourceID)
		}},
		{"browse", func() (any, error) {
			return s.BrowseNativeSemantic(ctx, "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: m.NativeSemanticScope, SchemaToken: m.Selection.SchemaToken, Collection: "requests"})
		}},
		{"resolve", func() (any, error) { return s.ResolveNativeSemantic(ctx, "actor", m.NativeSemanticSelectionRequest) }},
		{"related", func() (any, error) { return s.RelatedNativeSemantic(ctx, "actor", m.NativeSemanticSelectionRequest) }},
		{"applicable", func() (any, error) { return s.ApplicableNativeSemantic(ctx, "actor", m.NativeSemanticSelectionRequest) }},
	}
	for _, op := range operations {
		t.Run(op.name, func(t *testing.T) { nativeCoverageEveryRead(t, s, op.run) })
	}
}
func TestNativeCoverageOriginalAndOperationOpenRefuseEveryStorageReadFailure(t *testing.T) {
	ctx := context.Background()
	t.Run("original", func(t *testing.T) {
		s, _, r, _, _ := shippingOriginalFixture(t)
		nativeCoverageEveryRead(t, s, func() (any, error) { return s.OpenShippingEvidence(ctx, "actor", r) })
	})
	t.Run("source-open", func(t *testing.T) {
		s, _, r := sourceOperationFixture(t)
		nativeCoverageEveryRead(t, s, func() (any, error) { return s.OpenShippingSourceOperation(ctx, "actor", r) })
	})
	t.Run("source-list", func(t *testing.T) {
		s, a, _ := sourceOperationFixture(t)
		nativeCoverageEveryRead(t, s, func() (any, error) {
			return s.ShippingSourceOperations(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
		})
	})
	t.Run("comparison", func(t *testing.T) {
		s, _, r, _ := comparisonFixture(t)
		_, e := s.RunSavedQuery(ctx, "actor", r)
		assetAssert.NoError(t, e)
		nativeCoverageEveryRead(t, s, func() (any, error) { return s.RunSavedQuery(ctx, "actor", r) })
	})
}
func TestNativeCoverageMappingReadFailuresNeverPublishOrWrite(t *testing.T) {
	ctx := context.Background()
	s, _, r := nativeSemanticMappingFixture(t)
	counter := &nativeCoverageDB{DB: s.project.db}
	s.project.db = counter
	_, err := s.AddNativeSemanticMapping(ctx, "actor", r)
	assetAssert.NoError(t, err)
	for n := 1; n <= counter.calls; n++ {
		t.Run(fmt.Sprintf("read-%d", n), func(t *testing.T) {
			current, _, request := nativeSemanticMappingFixture(t)
			base := current.project.db
			before, e := current.ReadProjectEntity(ctx, "actor", request.SpaceID, request.ProjectID, "demo", request.EntityID)
			assetAssert.NoError(t, e)
			current.project.db = &nativeCoverageDB{DB: base, failAt: n}
			out, e := current.AddNativeSemanticMapping(ctx, "actor", request)
			if e == nil || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
				t.Fatal("mapping read failure acknowledged", e)
			}
			current.project.db = base
			after, e := current.ReadProjectEntity(ctx, "actor", request.SpaceID, request.ProjectID, "demo", request.EntityID)
			assetAssert.NoError(t, e)
			assetAssert.Equal(t, before, after)
		})
	}
}

// A cancellation can arrive after the owning transaction's successful return.
// No original/operation/query DTO may escape from that final admission window.
type nativeCoverageCompletionDB struct {
	dal.DB
	calls, at int
	readOnly  bool
	cancel    context.CancelFunc
}

func (db *nativeCoverageCompletionDB) RunReadonlyTransaction(ctx context.Context, w dal.ROTxWorker, o ...dal.TransactionOption) error {
	e := db.DB.RunReadonlyTransaction(ctx, w, o...)
	if e == nil && db.readOnly {
		db.calls++
		if db.calls == db.at {
			db.cancel()
		}
	}
	return e
}
func (db *nativeCoverageCompletionDB) RunReadwriteTransaction(ctx context.Context, w dal.RWTxWorker, o ...dal.TransactionOption) error {
	e := db.DB.RunReadwriteTransaction(ctx, w, o...)
	if e == nil && !db.readOnly {
		db.calls++
		if db.calls == db.at {
			db.cancel()
		}
	}
	return e
}
func TestNativeCoverageFinalCompletionCancellationPublishesNothing(t *testing.T) {
	for _, mode := range []string{"original", "source-open", "source-list", "fresh-comparison"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var s *DetectiveService
			var run func() (any, error)
			if mode == "original" {
				service, _, request, _, _ := shippingOriginalFixture(t)
				s = service
				run = func() (any, error) { return s.OpenShippingEvidence(ctx, "actor", request) }
			} else if mode == "fresh-comparison" {
				service, _, r, _ := comparisonFixture(t)
				s = service
				run = func() (any, error) { return s.RunSavedQuery(ctx, "actor", r) }
			} else {
				service, a, r := sourceOperationFixture(t)
				s = service
				if mode == "source-open" {
					run = func() (any, error) { return s.OpenShippingSourceOperation(ctx, "actor", r) }
				} else {
					run = func() (any, error) { return s.ShippingSourceOperations(ctx, "actor", a.SpaceID, a.ProjectID, "demo") }
				}
			}
			db := &nativeCoverageCompletionDB{DB: s.project.db, at: 2, readOnly: mode != "fresh-comparison", cancel: cancel}
			s.project.db = db
			out, e := run()
			assetAssert.ErrorIs(t, e, context.Canceled)
			if !reflect.ValueOf(out).IsZero() {
				t.Fatal("final canceled admission published payload")
			}
		})
	}
}

func TestNativeCoverageRelatedReadAndCompletedCheckRefuseEveryStorageReadFailure(t *testing.T) {
	ctx := context.Background()
	t.Run("related-read", func(t *testing.T) {
		s, _, mapping := nativeSemanticMappingFixture(t)
		_, e := s.AddNativeSemanticMapping(ctx, "actor", mapping)
		assetAssert.NoError(t, e)
		offers, e := s.RelatedNativeSemantic(ctx, "actor", mapping.NativeSemanticSelectionRequest)
		assetAssert.NoError(t, e)
		if len(offers.Lookups) == 0 {
			t.Fatal("real declared Related lookup absent")
		}
		request := models4datatug.NativeSemanticRelatedReadRequest{NativeSemanticSelectionRequest: mapping.NativeSemanticSelectionRequest, Lookup: offers.Lookups[0]}
		nativeCoverageEveryRead(t, s, func() (any, error) { return s.ReadNativeSemanticRelated(ctx, "actor", request) })
	})
	t.Run("completed-check-retry", func(t *testing.T) {
		s, _, action, _ := shippingOriginalCheckFixture(t)
		nativeCoverageEveryRead(t, s, func() (any, error) { return s.Action(ctx, "actor", action) })
	})
	t.Run("check-original", func(t *testing.T) {
		s, _, _, request := shippingOriginalCheckFixture(t)
		nativeCoverageEveryRead(t, s, func() (any, error) { return s.OpenShippingEvidence(ctx, "actor", request) })
	})
}
func TestNativeCoverageComparisonComponentFinalReceiptFailureRollsBack(t *testing.T) {
	s, a, _ := shippingPublishedFixture(t)
	s.project.db = componentFaultDB{DB: s.project.db, failWrite: 15}
	request := componentRequest(a)
	out, e := s.InstallShippingComponent(context.Background(), "actor", request)
	if e == nil || !reflect.DeepEqual(out, models4datatug.ShippingComponentInstallation{}) {
		t.Fatal("unreceipted nine-query installation acknowledged")
	}
	assertComponentNotInstalled(t, s, request)
}
