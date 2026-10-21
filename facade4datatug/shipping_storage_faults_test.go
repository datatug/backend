package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

type shippingReadFaultDB struct {
	dal.DB
	collection string
	nth        int
	seen       *int
}
type shippingReadFaultTx struct {
	dal.ReadTransaction
	fault shippingReadFaultDB
}
type shippingReadFaultRW struct {
	dal.ReadwriteTransaction
	reader shippingReadFaultTx
}

func (d shippingReadFaultDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, o ...dal.TransactionOption) error {
	return d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, shippingReadFaultTx{ReadTransaction: tx, fault: d})
	}, o...)
}
func (d shippingReadFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, o ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, shippingReadFaultRW{ReadwriteTransaction: tx, reader: shippingReadFaultTx{ReadTransaction: tx, fault: d}})
	}, o...)
}
func (t shippingReadFaultTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == t.fault.collection {
		*t.fault.seen++
		if *t.fault.seen == t.fault.nth {
			return errors.New("scoped storage read unavailable")
		}
	}
	return t.ReadTransaction.Get(ctx, r)
}
func (t shippingReadFaultRW) Get(ctx context.Context, r record.Record) error {
	return t.reader.Get(ctx, r)
}
func TestShippingScopedStorageReadFailuresAndValidation(t *testing.T) {
	ctx := context.Background()
	for _, collection := range []string{"shippingSources", "shippingActionReceipts", "shippingRevisions", models4datatug.ShippingBlobCollection, "shippingGenerations"} {
		for _, nth := range []int{1, 2} {
			t.Run(collection+string(rune('0'+nth)), func(t *testing.T) {
				s, r := shippingTestFixture(t)
				init, err := s.ShippingAction(ctx, "actor", r)
				assetAssert.NoError(t, err)
				r.Action = "correct"
				r.OperationID = "next"
				r.Expected = &init.Current
				base := s.project.db
				seen := 0
				s.project.db = shippingReadFaultDB{DB: base, collection: collection, nth: nth, seen: &seen}
				_, err = s.ShippingAction(ctx, "actor", r)
				if seen >= nth {
					assetAssert.Error(t, err)
				}
				if collection == "shippingSources" || collection == "shippingRevisions" || collection == models4datatug.ShippingBlobCollection {
					seen = 0
					_, _, err = s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
					if seen >= nth {
						assetAssert.Error(t, err)
					}
				}
			})
		}
	}
	s, r := shippingTestFixture(t)
	_, _, err := s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, "unknown", nil)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	_, _, err = s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, &models4datatug.ShippingPointer{})
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	if shippingHex("xx") {
		t.Fatal("non-hex accepted")
	}
	init, err := s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	for _, modify := range []func(*models4datatug.ShippingRevision){func(m *models4datatug.ShippingRevision) { m.Artifacts = append(m.Artifacts, m.Artifacts[0]) }, func(m *models4datatug.ShippingRevision) { m.Artifacts[0].SHA256 = "forged" }} {
		m := init.Receipt.Revision
		m.Artifacts = append([]models4datatug.ShippingArtifact(nil), m.Artifacts...)
		modify(&m)
		if shippingValidRevision(m) {
			t.Fatal("invalid artifacts accepted")
		}
	}
	second := r
	second.OperationID = "new-initialize"
	_, err = s.ShippingAction(ctx, "actor", second)
	assetAssert.Error(t, err)
	s.now = func() time.Time { return time.Time{} }
	second.Action = "correct"
	second.Expected = &init.Current
	_, err = s.ShippingAction(ctx, "actor", second)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
}

func TestShippingReceiptCorruptionAndInFlightIdenticalRetry(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"invalid-receipt", "missing-revision", "mismatched-revision", "invalid-source", "orphan-generation"} {
		t.Run(mode, func(t *testing.T) {
			s, r := shippingTestFixture(t)
			var original models4datatug.ShippingActionResponse
			if mode != "orphan-generation" {
				var err error
				original, err = s.ShippingAction(ctx, "actor", r)
				assetAssert.NoError(t, err)
			}
			err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				switch mode {
				case "invalid-receipt", "mismatched-revision":
					var receipt models4datatug.ShippingReceipt
					rec, e := shippingGet(ctx, tx, shippingKey(r.SpaceID, r.ProjectID, "shippingActionReceipts", shippingHash([]byte("actor\x00"+r.OperationID))), &receipt)
					if e != nil {
						return e
					}
					if mode == "invalid-receipt" {
						receipt.Outcome = "fabricated"
					} else {
						receipt.Revision.Configuration = 18
					}
					return tx.Set(ctx, rec)
				case "missing-revision":
					return tx.Delete(ctx, shippingRevisionKey(r.SpaceID, r.ProjectID, original.Current.Generation, "shippingRevisions", original.Current.Revision))
				case "invalid-source":
					var source shippingSource
					rec, e := shippingGet(ctx, tx, shippingKey(r.SpaceID, r.ProjectID, "shippingSources", ""), &source)
					if e != nil {
						return e
					}
					source.Generations = 0
					return tx.Set(ctx, rec)
				default:
					id := shippingHash([]byte("actor\x00" + r.OperationID))
					generation := "g-" + shippingHash([]byte("shipping-generation/v1\x00" + r.SpaceID + "\x00" + r.ProjectID + "\x00" + id))[:32]
					return tx.Set(ctx, record.NewRecordWithData(shippingKey(r.SpaceID, r.ProjectID, "shippingGenerations", generation), &shippingGeneration{Revisions: 1, Receipts: 1}))
				}
			})
			assetAssert.NoError(t, err)
			_, err = s.ShippingAction(ctx, "actor", r)
			assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
		})
	}
	s, r := shippingTestFixture(t)
	base := s.project.db
	var winner models4datatug.ShippingActionResponse
	s.project.db = shippingFaultDB{DB: base, before: func() {
		s.project.db = base
		var err error
		winner, err = s.ShippingAction(ctx, "actor", r)
		assetAssert.NoError(t, err)
	}}
	retry, err := s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, winner, retry)
	// Receipt replay still resolves its immutable referenced revision under the
	// serving transaction; a storage error must not become a successful retry.
	seen := 0
	s.project.db = shippingReadFaultDB{DB: base, collection: "shippingRevisions", nth: 1, seen: &seen}
	_, err = s.ShippingAction(ctx, "actor", r)
	assetAssert.Error(t, err)
}

func TestShippingPaidProjectAuthorityAndWrongDemoPin(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
	ref, err := project.Create(ctx, sharedCommand())
	assetAssert.NoError(t, err)
	s, err := NewDetectiveService(project, nil)
	assetAssert.NoError(t, err)
	r := models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "init", Action: "initialize"}
	_, err = s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	_, _, err = s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
	assetAssert.NoError(t, err)
	_, err = s.ShippingAction(ctx, "foreign", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	s.project.ownerLinks = nil
	_, err = s.ShippingAction(ctx, "actor", r)
	assetAssert.Error(t, err)
	demo, q := shippingTestFixture(t)
	err = demo.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		rec, m := models4datatug.NewDetectiveDemoAdmissionRecord(q.SpaceID, q.ProjectID)
		if e := tx.Get(ctx, rec); e != nil {
			return e
		}
		m.TemplateCommit = "unpinned"
		return tx.Set(ctx, rec)
	})
	assetAssert.NoError(t, err)
	_, err = demo.ShippingAction(ctx, "actor", q)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
}

func TestShippingAlreadyAppliedRevisionReadFailure(t *testing.T) {
	ctx := context.Background()
	s, r := shippingTestFixture(t)
	result, err := s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	r.Action = "correct"
	r.OperationID = "correction"
	r.Expected = &result.Current
	result, err = s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	r.Action = "replay"
	r.OperationID = "replay"
	r.OrderID = 11045
	r.Expected = &result.Current
	result, err = s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	seen := 0
	s.project.db = shippingReadFaultDB{DB: s.project.db, collection: "shippingRevisions", nth: 3, seen: &seen}
	r.OperationID = "already-applied"
	r.Expected = &result.Current
	_, err = s.ShippingAction(ctx, "actor", r)
	assetAssert.Error(t, err)
	if seen != 3 {
		t.Fatalf("wanted final guarded read failure, got %d reads", seen)
	}
}
