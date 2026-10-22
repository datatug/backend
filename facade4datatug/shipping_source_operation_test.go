package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func sourceOperationFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, ShippingSourceOperationOpenRequest) {
	t.Helper()
	s, a, _, _, _ := shippingEvidenceFixtureWithCase(t, false)
	operations, err := s.ShippingSourceOperations(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.NoError(t, err)
	if len(operations.Operations) != 1 {
		t.Fatal("actual initial receipt not discoverable", operations)
	}
	return s, a, ShippingSourceOperationOpenRequest{a.SpaceID, a.ProjectID, "demo", operations.Operations[0].Reference}
}
func TestShippingSourceOperationActualColdResetAndReadOnly(t *testing.T) {
	ctx := context.Background()
	s, a, request := sourceOperationFixture(t)
	initial, err := s.OpenShippingSourceOperation(ctx, "actor", request)
	assetAssert.NoError(t, err)
	correction := a
	correction.OperationID = "source-op-correct"
	correction.Action = "correct"
	correction.Expected = &initial.Receipt.Revision.ShippingPointer
	corrected, err := s.ShippingAction(ctx, "actor", correction)
	assetAssert.NoError(t, err)
	replay := a
	replay.OperationID = "source-op-replay"
	replay.Action = "replay"
	replay.OrderID = 11045
	replay.Expected = &corrected.Current
	applied, err := s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, err)
	replay.OperationID = "source-op-noop"
	replay.Expected = &applied.Current
	noop, err := s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, "already-applied", noop.Receipt.Outcome)
	noopRef, err := shippingOperationReference(a.SpaceID, a.ProjectID, noop.Receipt)
	assetAssert.NoError(t, err)
	noopRequest := request
	noopRequest.Reference = noopRef
	displayed, err := s.OpenShippingSourceOperation(ctx, "actor", noopRequest)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, noop.Receipt, displayed.Receipt)
	request.Reference, err = shippingOperationReference(a.SpaceID, a.ProjectID, applied.Receipt)
	assetAssert.NoError(t, err)
	first, err := s.OpenShippingSourceOperation(ctx, "actor", request)
	assetAssert.NoError(t, err)
	reset := a
	reset.OperationID = "source-op-reset"
	reset.Action = "reset"
	reset.Expected = &first.Receipt.Revision.ShippingPointer
	_, err = s.ShippingAction(ctx, "actor", reset)
	assetAssert.NoError(t, err)
	// A newly constructed service reopens the actual old receipt after reset.
	other, err := NewDetectiveService(s.project, nil)
	assetAssert.NoError(t, err)
	other.shippingSQL = true
	other.shippingSessions = s.shippingSessions
	other.shippingAccountDB = s.shippingAccountDB
	writes := 0
	other.project.db = shippingReaderNoWriteDB{DB: s.project.db, attempts: &writes}
	reopened, err := other.OpenShippingSourceOperation(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, reopened)
	listed, err := other.ShippingSourceOperations(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Len(t, listed.Operations, 5)
	assetAssert.NoError(t, other.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return other.authorizeIncidentRefs(ctx, tx, "actor", a.SpaceID, a.ProjectID, "demo", []incidents.ArtifactRef{{Kind: incidents.RefSourceOperation, SourceOperation: &request.Reference}})
	}))
	assetAssert.Equal(t, 0, writes)
	if path := os.Getenv("DATATUG_SOURCE_OPERATION_FIXTURE"); path != "" {
		raw, e := json.MarshalIndent(struct {
			Request   ShippingSourceOperationOpenRequest  `json:"request"`
			Open      ShippingSourceOperationOpenResponse `json:"open"`
			Discovery ShippingSourceOperationsResponse    `json:"discovery"`
		}{request, reopened, listed}, "", "  ")
		assetAssert.NoError(t, e)
		assetAssert.NoError(t, os.WriteFile(path, append(raw, '\n'), 0600))
	}
}
func TestShippingSourceOperationRejectsSpoofAndCorruption(t *testing.T) {
	for _, mode := range []string{"actor", "space", "project", "source", "store", "hash", "pointer", "missing", "receipt", "blob", "metadata"} {
		t.Run(mode, func(t *testing.T) {
			s, a, request := sourceOperationFixture(t)
			ctx := context.Background()
			switch mode {
			case "actor":
				request.Reference.ReceiptActorID = "other"
			case "space":
				request.Reference.SpaceID = "other"
			case "project":
				request.Reference.ProjectID = "other"
			case "source":
				request.Reference.SourceID = "other"
			case "store":
				request.Reference.StoreID = "other"
			case "hash":
				request.Reference.RequestSHA256 = shippingHash([]byte("other"))
			case "pointer":
				request.Reference.Result.Revision++
			default:
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if mode == "blob" {
						var b shippingBlob
						r, e := shippingGet(ctx, tx, shippingRevisionKey(a.SpaceID, a.ProjectID, request.Reference.Result.Generation, models4datatug.ShippingBlobCollection, 1), &b)
						if e != nil {
							return e
						}
						b.Bytes[0] ^= 1
						return tx.Set(ctx, r)
					}
					if mode == "metadata" {
						var m models4datatug.ShippingRevision
						r, e := shippingGet(ctx, tx, shippingRevisionKey(a.SpaceID, a.ProjectID, request.Reference.Result.Generation, "shippingRevisions", 1), &m)
						if e != nil {
							return e
						}
						m.ActorID = "other"
						return tx.Set(ctx, r)
					}
					var receipt models4datatug.ShippingReceipt
					r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingActionReceipts", shippingHash([]byte("actor\x00"+request.Reference.OperationID))), &receipt)
					if e != nil {
						return e
					}
					if mode == "missing" {
						return tx.Delete(ctx, r.Key())
					}
					receipt.Outcome = "invented"
					return tx.Set(ctx, r)
				}))
			}
			out, err := s.OpenShippingSourceOperation(ctx, "actor", request)
			if err == nil || !reflect.DeepEqual(out, ShippingSourceOperationOpenResponse{}) {
				t.Fatal("bad identity/content leaked", mode, err, out)
			}
		})
	}
}

// The hook fires AFTER the actual first readonly transaction, never replacing
// its authorization/receipt reads. Mutations use the real owning DAL before the
// endpoint's independent final transaction.
type sourceOperationMovingDB struct {
	dal.DB
	fired  bool
	change func()
}

func (db *sourceOperationMovingDB) RunReadonlyTransaction(ctx context.Context, work dal.ROTxWorker, opts ...dal.TransactionOption) error {
	err := db.DB.RunReadonlyTransaction(ctx, work, opts...)
	if err == nil && !db.fired {
		db.fired = true
		db.change()
	}
	return err
}
func TestShippingSourceOperationFinalFencesProtectOpenAndDiscovery(t *testing.T) {
	for _, list := range []bool{false, true} {
		for _, mode := range []string{"account", "rights", "publication", "source", "receipt", "blob", "cancel"} {
			t.Run(mode+map[bool]string{true: "-list", false: "-open"}[list], func(t *testing.T) {
				if list && mode == "blob" {
					return
				}
				s, a, request := sourceOperationFixture(t)
				base := s.project.db
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				moving := &sourceOperationMovingDB{DB: base}
				moving.change = func() {
					if mode == "account" {
						s.shippingSessions.options.ActiveAccount = func(context.Context, string) error { return ErrDetectiveUnauthorized }
						return
					}
					if mode == "cancel" {
						cancel()
						return
					}
					assetAssert.NoError(t, base.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						if mode == "rights" {
							r, v := models4datatug.NewDetectiveDemoAdmissionRecord(a.SpaceID, a.ProjectID)
							if e := tx.Get(ctx, r); e != nil {
								return e
							}
							v.ActorID = "revoked"
							return tx.Set(ctx, r)
						}
						if mode == "publication" {
							var v models4datatug.ShippingPublication
							r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingPublications", "demo"), &v)
							if e != nil {
								return e
							}
							v.Enabled = false
							return tx.Set(ctx, r)
						}
						if mode == "source" {
							var v shippingSource
							r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingSources", ""), &v)
							if e != nil {
								return e
							}
							v.Current.Revision++
							return tx.Set(ctx, r)
						}
						if mode == "blob" {
							// Discovery intentionally does not read blobs; its references
							// remain lookup requests, while actual open must rehash bytes.
							if list {
								return nil
							}
							var v shippingBlob
							r, e := shippingGet(ctx, tx, shippingRevisionKey(a.SpaceID, a.ProjectID, request.Reference.Result.Generation, models4datatug.ShippingBlobCollection, 1), &v)
							if e != nil {
								return e
							}
							v.Bytes[0] ^= 1
							return tx.Set(ctx, r)
						}
						var v models4datatug.ShippingReceipt
						r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingActionReceipts", shippingHash([]byte("actor\x00"+request.Reference.OperationID))), &v)
						if e != nil {
							return e
						}
						v.RequestSHA256 = shippingHash([]byte("changed"))
						return tx.Set(ctx, r)
					}))
				}
				s.project.db = moving
				if list {
					out, err := s.ShippingSourceOperations(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
					if err == nil || out.Operations != nil {
						t.Fatal("list metadata escaped", err, out)
					}
				} else {
					out, err := s.OpenShippingSourceOperation(ctx, "actor", request)
					if err == nil || !reflect.DeepEqual(out, ShippingSourceOperationOpenResponse{}) {
						t.Fatal("open escaped", err, out)
					}
				}
				if !moving.fired {
					t.Fatal("did not cross actual fence")
				}
			})
		}
	}
}
func TestShippingSourceOperationDiscoveryNeverReadsBlobsAndBounds(t *testing.T) {
	s, a, _ := sourceOperationFixture(t)
	seen := 0
	base := s.project.db
	s.project.db = shippingReadFaultDB{DB: base, collection: models4datatug.ShippingBlobCollection, nth: 1, seen: &seen}
	out, err := s.ShippingSourceOperations(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Len(t, out.Operations, 1)
	assetAssert.Equal(t, 0, seen)
	s.project.db = base
	// A valid receipt belonging to another actor is never disclosed, even when
	// that actor was capable of writing. The same-actor rule is independent of ACL.
	var original models4datatug.ShippingReceipt
	r := record.NewRecordWithData(shippingKey(a.SpaceID, a.ProjectID, "shippingActionReceipts", shippingHash([]byte("actor\x00initialize"))), &original)
	assetAssert.NoError(t, base.Get(context.Background(), r))
	if !r.Exists() {
		t.Fatal("missing seed")
	}
	assetAssert.NoError(t, base.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < models4datatug.ShippingMaxGenerations*models4datatug.ShippingMaxReceipts; i++ {
			v := original
			v.OperationID = fmt.Sprintf("other-receipt-%d", i)
			v.ActorID = "other"
			v.Revision.ActorID = "other"
			key := shippingKey(a.SpaceID, a.ProjectID, "shippingActionReceipts", shippingHash([]byte(v.ActorID+"\x00"+v.OperationID)))
			if err := tx.Set(ctx, record.NewRecordWithData(key, &v)); err != nil {
				return err
			}
		}
		return nil
	}))
	out, err = s.ShippingSourceOperations(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo")
	if err == nil || out.Operations != nil {
		t.Fatal("exhaustion became partial success", err)
	}
}

type sourceOperationCloseReader struct {
	dal.RecordsReader
	cancel context.CancelFunc
}

func (r sourceOperationCloseReader) Close() error {
	if r.cancel != nil {
		r.cancel()
	}
	return fmt.Errorf("receipt reader close failed")
}
func TestShippingSourceOperationDiscoveryReaderFailures(t *testing.T) {
	for _, mode := range []string{"query", "next", "close", "malformed", "wrong-key", "metadata"} {
		t.Run(mode, func(t *testing.T) {
			s, a, request := sourceOperationFixture(t)
			base := s.project.db
			original, err := s.OpenShippingSourceOperation(context.Background(), "actor", request)
			assetAssert.NoError(t, err)
			key := shippingKey(a.SpaceID, a.ProjectID, "shippingActionReceipts", shippingHash([]byte("actor\x00"+original.Receipt.OperationID)))
			row := record.NewRecordWithData(key, &original.Receipt)
			reader := dal.NewRecordsReader([]record.Record{row})
			fault := shippingScopeQueryFaultDB{DB: base, reader: reader}
			switch mode {
			case "query":
				fault.queryErr = fmt.Errorf("receipt query failed")
			case "next":
				fault.reader = failReader{err: fmt.Errorf("receipt next failed")}
			case "close":
				fault.reader = sourceOperationCloseReader{RecordsReader: reader}
			case "malformed":
				fault.reader = dal.NewRecordsReader([]record.Record{record.NewRecordWithData(key, &shippingSource{})})
			case "wrong-key":
				fault.reader = dal.NewRecordsReader([]record.Record{record.NewRecordWithData(shippingKey(a.SpaceID, a.ProjectID, "shippingActionReceipts", "forged-key"), &original.Receipt)})
			case "metadata":
				assetAssert.NoError(t, base.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Delete(ctx, shippingRevisionKey(a.SpaceID, a.ProjectID, request.Reference.Result.Generation, "shippingRevisions", 1))
				}))
			}
			s.project.db = fault
			out, err := s.ShippingSourceOperations(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo")
			if err == nil || out.Operations != nil {
				t.Fatal("partial discovery escaped reader failure", mode, err, out)
			}
		})
	}
}
