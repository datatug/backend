package facade4datatug

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func shippingTestFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction) {
	t.Helper()
	s, i := incidentMessageFixture(t)
	s.now = func() time.Time { return time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC) }
	assetAssert.NoError(t, s.ConfigureShippingOriginalLogs(testOriginalLogOpener))
	return s, models4datatug.ShippingAction{SpaceID: i.SpaceID, ProjectID: i.Project, SourceID: models4datatug.ShippingSourceID, OperationID: "initialize", Action: "initialize"}
}
func shippingTestSQL(t *testing.T, b []byte, query string) int64 {
	t.Helper()
	path := filepath.Join(t.TempDir(), "copy.sqlite")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int64
	if err = db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func TestShippingDurableRecoveryAndRetryAcrossReset(t *testing.T) {
	ctx := context.Background()
	s, r := shippingTestFixture(t)
	init, err := s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.NotEqual(t, models4datatug.ShippingBaseSHA256, init.Current.SHA256)
	// A separately constructed service reads exactly the accepted persisted bytes.
	other, err := NewDetectiveService(s.project, nil)
	assetAssert.NoError(t, err)
	meta, base, err := other.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, init.Receipt.Revision, meta)
	assetAssert.Equal(t, init.Current.SHA256, shippingHash(base))
	assetAssert.Equal(t, int64(0), shippingTestSQL(t, base, "SELECT count(*) FROM assignments WHERE assignment_id='assignment-11045'"))
	_, err = s.ShippingAction(ctx, "stranger", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	retry, err := s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, init, retry)
	premature := r
	premature.OperationID = "premature-replay"
	premature.Action = "replay"
	premature.OrderID = 11045
	premature.Expected = &init.Current
	_, err = s.ShippingAction(ctx, "actor", premature)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	correct := r
	correct.OperationID = "correct"
	correct.Action = "correct"
	correct.Expected = &init.Current
	fixed, err := s.ShippingAction(ctx, "actor", correct)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, int64(18), fixed.Receipt.Revision.Configuration)
	_, bytes, err := s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, int64(0), shippingTestSQL(t, bytes, "SELECT count(*) FROM assignments WHERE assignment_id='assignment-11045'"))
	replay := correct
	replay.OperationID = "replay-11045"
	replay.Action = "replay"
	replay.OrderID = 11045
	replay.Expected = &fixed.Current
	accepted, err := s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, err)
	assetAssert.Len(t, accepted.Receipt.Revision.Artifacts, 2)
	_, bytes, err = s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, int64(1), shippingTestSQL(t, bytes, "SELECT count(*) FROM assignments WHERE assignment_id='assignment-11045'"))
	assetAssert.Equal(t, int64(3), shippingTestSQL(t, bytes, "SELECT count(*) FROM events WHERE attempt_id='attempt-11045-2'"))
	noop := replay
	noop.OperationID = "replay-again"
	noop.Expected = &accepted.Current
	duplicate, err := s.ShippingAction(ctx, "actor", noop)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, "already-applied", duplicate.Receipt.Outcome)
	assetAssert.Equal(t, accepted.Current, duplicate.Current)
	changed := replay
	changed.OrderID = 11062
	_, err = s.ShippingAction(ctx, "actor", changed)
	assetAssert.ErrorIs(t, err, dto.ErrOperationConflict)
	reset := correct
	reset.OperationID = "reset"
	reset.Action = "reset"
	reset.Expected = &accepted.Current
	restored, err := s.ShippingAction(ctx, "actor", reset)
	assetAssert.NoError(t, err)
	assetAssert.NotEqual(t, accepted.Current.Generation, restored.Current.Generation)
	lost, err := s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, accepted.Receipt, lost.Receipt)
	assetAssert.Equal(t, restored.Current, lost.Current)
	old, oldbytes, err := other.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, &accepted.Current)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, accepted.Receipt.Revision, old)
	assetAssert.Equal(t, int64(1), shippingTestSQL(t, oldbytes, "SELECT count(*) FROM assignments WHERE assignment_id='assignment-11045'"))
	_, err = s.ShippingAction(ctx, "actor", noop)
	assetAssert.NoError(t, err) // existing receipt precedes stale generation
	stale := noop
	stale.OperationID = "new-stale"
	_, err = s.ShippingAction(ctx, "actor", stale)
	assetAssert.ErrorIs(t, err, dto.ErrAssetRevisionConflict)
}

type shippingFaultDB struct {
	dal.DB
	before func()
	fail   string
}
type shippingFaultTx struct {
	dal.ReadwriteTransaction
	wrote bool
	fail  string
}

func (db shippingFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, o ...dal.TransactionOption) error {
	if db.before != nil {
		db.before()
	}
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, &shippingFaultTx{ReadwriteTransaction: tx, fail: db.fail})
	}, o...)
}
func (tx *shippingFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.wrote {
		return errors.New("read after write")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx *shippingFaultTx) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	tx.wrote = true
	if r.Key().Collection() == tx.fail {
		return errors.New("injected insert failure")
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, o...)
}
func (tx *shippingFaultTx) Set(ctx context.Context, r record.Record) error {
	tx.wrote = true
	if r.Key().Collection() == tx.fail {
		return errors.New("injected set failure")
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}
func TestShippingAtomicFailuresAndStateChangesDuringPreparation(t *testing.T) {
	ctx := context.Background()
	for _, collection := range []string{"shippingRevisions", models4datatug.ShippingBlobCollection, "shippingGenerations", "shippingSources", "shippingActionReceipts"} {
		t.Run(collection, func(t *testing.T) {
			s, r := shippingTestFixture(t)
			base := s.project.db
			s.project.db = shippingFaultDB{DB: base, fail: collection}
			_, err := s.ShippingAction(ctx, "actor", r)
			assetAssert.Error(t, err)
			s.project.db = base
			_, _, err = s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
			assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
			s.project.db = shippingFaultDB{DB: base}
			_, err = s.ShippingAction(ctx, "actor", r)
			assetAssert.NoError(t, err)
		})
	}
	for _, mode := range []string{"reset", "revoke"} {
		t.Run(mode, func(t *testing.T) {
			s, r := shippingTestFixture(t)
			initial, err := s.ShippingAction(ctx, "actor", r)
			assetAssert.NoError(t, err)
			base := s.project.db
			correction := r
			correction.Action = "correct"
			correction.OperationID = "correction"
			correction.Expected = &initial.Current
			s.project.db = shippingFaultDB{DB: base, before: func() {
				s.project.db = base
				if mode == "reset" {
					reset := correction
					reset.Action = "reset"
					reset.OperationID = "racing-reset"
					_, e := s.ShippingAction(ctx, "actor", reset)
					assetAssert.NoError(t, e)
				} else {
					err := base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						rec, d := models4datatug.NewDetectiveDemoAdmissionRecord(r.SpaceID, r.ProjectID)
						if e := tx.Get(ctx, rec); e != nil {
							return e
						}
						d.ActorID = "revoked"
						return tx.Set(ctx, rec)
					})
					assetAssert.NoError(t, err)
				}
			}}
			_, err = s.ShippingAction(ctx, "actor", correction)
			assetAssert.Error(t, err)
			s.project.db = base
			if mode == "revoke" {
				_, err = s.ShippingAction(ctx, "actor", r)
				assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
				_, _, err = s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, &initial.Current)
				assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
			} else {
				meta, _, e := s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
				assetAssert.NoError(t, e)
				assetAssert.Equal(t, int64(17), meta.Configuration)
			}
		})
	}
}
func TestShippingCapacitiesAndCorruption(t *testing.T) {
	ctx := context.Background()
	t.Run("generation", func(t *testing.T) {
		s, r := shippingTestFixture(t)
		result, err := s.ShippingAction(ctx, "actor", r)
		assetAssert.NoError(t, err)
		for i := 1; i < 4; i++ {
			r.Action = "reset"
			r.Expected = &result.Current
			r.OperationID = fmt.Sprintf("reset-%d", i)
			result, err = s.ShippingAction(ctx, "actor", r)
			assetAssert.NoError(t, err)
		}
		r.OperationID = "overflow"
		r.Expected = &result.Current
		_, err = s.ShippingAction(ctx, "actor", r)
		assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	})
	for _, kind := range []string{"revision", "receipt", "hash", "blob", "generation", "metadata"} {
		t.Run(kind, func(t *testing.T) {
			s, r := shippingTestFixture(t)
			result, err := s.ShippingAction(ctx, "actor", r)
			assetAssert.NoError(t, err)
			err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				switch kind {
				case "revision", "receipt", "generation":
					var gen shippingGeneration
					rec, _ := shippingGet(ctx, tx, shippingKey(r.SpaceID, r.ProjectID, "shippingGenerations", result.Current.Generation), &gen)
					switch kind {
					case "receipt":
						gen.Receipts = 32
					case "generation":
						gen.Revisions = 0
					default:
						gen.Revisions = 16
						var source shippingSource
						sr, _ := shippingGet(ctx, tx, shippingKey(r.SpaceID, r.ProjectID, "shippingSources", ""), &source)
						source.Current.Revision = 16
						meta := result.Receipt.Revision
						meta.Revision = 16
						var blob shippingBlob
						_, e := shippingGet(ctx, tx, shippingRevisionKey(r.SpaceID, r.ProjectID, result.Current.Generation, models4datatug.ShippingBlobCollection, 1), &blob)
						if e != nil {
							return e
						}
						if e = tx.Set(ctx, record.NewRecordWithData(shippingRevisionKey(r.SpaceID, r.ProjectID, result.Current.Generation, "shippingRevisions", 16), &meta)); e != nil {
							return e
						}
						if e = tx.Set(ctx, record.NewRecordWithData(shippingRevisionKey(r.SpaceID, r.ProjectID, result.Current.Generation, models4datatug.ShippingBlobCollection, 16), &blob)); e != nil {
							return e
						}
						if e = tx.Set(ctx, record.NewRecordWithData(sr.Key(), &source)); e != nil {
							return e
						}
						result.Current = source.Current
					}
					return tx.Set(ctx, rec)
				case "hash", "blob":
					var blob shippingBlob
					rec, e := shippingGet(ctx, tx, shippingRevisionKey(r.SpaceID, r.ProjectID, result.Current.Generation, models4datatug.ShippingBlobCollection, 1), &blob)
					if e != nil {
						return e
					}
					if kind == "hash" {
						blob.Bytes[0] ^= 1
					} else {
						blob.Bytes = nil
					}
					return tx.Set(ctx, rec)
				default:
					var meta models4datatug.ShippingRevision
					rec, e := shippingGet(ctx, tx, shippingRevisionKey(r.SpaceID, r.ProjectID, result.Current.Generation, "shippingRevisions", 1), &meta)
					if e != nil {
						return e
					}
					meta.FixtureCommit = "forged"
					return tx.Set(ctx, rec)
				}
			})
			assetAssert.NoError(t, err)
			r.Action = "correct"
			r.OperationID = "next"
			r.Expected = &result.Current
			_, err = s.ShippingAction(ctx, "actor", r)
			if kind == "receipt" || kind == "revision" {
				assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
			} else {
				assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
			}
		})
	}
}
func TestShippingPreparationRejectsCorruptAndUnsupportedInputs(t *testing.T) {
	ctx := context.Background()
	base, err := shippingFixture.ReadFile(shippingFixturePath + "base.sqlite")
	assetAssert.NoError(t, err)
	for _, b := range [][]byte{nil, []byte("not sqlite"), make([]byte, models4datatug.ShippingMaxBytes+1)} {
		_, _, _, err = prepareShipping(ctx, b, "g", "correct", 0)
		assetAssert.Error(t, err)
	}
	_, _, _, err = prepareShipping(ctx, base, "wrong-generation", "correct", 0)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	_, _, _, err = prepareShipping(ctx, base, "shipping-base-v1", "replay", 11045)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	_, _, _, err = prepareShipping(ctx, base, "shipping-base-v1", "replay", 99999)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	s, r := shippingTestFixture(t)
	for _, modify := range []func(*models4datatug.ShippingAction){func(r *models4datatug.ShippingAction) { r.SourceID = "unknown" }, func(r *models4datatug.ShippingAction) { r.OperationID = "" }, func(r *models4datatug.ShippingAction) { r.Action = "sql" }, func(r *models4datatug.ShippingAction) { r.Action = "correct" }, func(r *models4datatug.ShippingAction) { r.OrderID = 11045 }, func(r *models4datatug.ShippingAction) {
		r.Action = "replay"
		r.Expected = &models4datatug.ShippingPointer{}
	}} {
		bad := r
		modify(&bad)
		_, err = s.ShippingAction(ctx, "actor", bad)
		assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	}
	_, err = (*DetectiveService)(nil).ShippingAction(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
}

func TestShippingSupportedRequestsSeparateArtifactsAndRealReceiptCapacity(t *testing.T) {
	ctx := context.Background()
	s, r := shippingTestFixture(t)
	result, err := s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	r.Action = "correct"
	r.OperationID = "correct"
	r.Expected = &result.Current
	result, err = s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	_, bytes, err := s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
	assetAssert.NoError(t, err)
	// The pinned ambiguous, disabled, missing and mismatched-message controls
	// remain authored business records after publishing configuration18.
	assetAssert.Equal(t, int64(2), shippingTestSQL(t, bytes, "SELECT count(*) FROM current_routes WHERE order_id=90002"))
	assetAssert.Equal(t, int64(0), shippingTestSQL(t, bytes, "SELECT count(*) FROM assignments WHERE attempt_id<>'attempt-11038-1'"))
	r.Action = "replay"
	r.OperationID = "replay-11062"
	r.OrderID = 11062
	r.Expected = &result.Current
	originalRequest := r
	originalExpected := *r.Expected
	originalRequest.Expected = &originalExpected
	result, err = s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Len(t, result.Receipt.Revision.Artifacts, 2)
	assetAssert.Equal(t, "logs/recovery-11062.jsonl", result.Receipt.Revision.Artifacts[1].ID)
	_, bytes, err = s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, int64(1), shippingTestSQL(t, bytes, "SELECT count(*) FROM assignments WHERE attempt_id='attempt-11062-2'"))
	assetAssert.Equal(t, int64(0), shippingTestSQL(t, bytes, "SELECT count(*) FROM attempts WHERE attempt_id='attempt-11045-2'"))
	accepted := result.Current
	for i := 3; i < models4datatug.ShippingMaxReceipts; i++ {
		r.OperationID = fmt.Sprintf("same-request-%02d", i)
		r.Expected = &accepted
		result, err = s.ShippingAction(ctx, "actor", r)
		assetAssert.NoError(t, err)
		assetAssert.Equal(t, "already-applied", result.Receipt.Outcome)
		assetAssert.Equal(t, accepted, result.Current)
	}
	r.OperationID = "receipt-overflow"
	_, err = s.ShippingAction(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	// The exact original success is replayable at capacity.
	retry, err := s.ShippingAction(ctx, "actor", originalRequest)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, accepted, retry.Current)
	assetAssert.Equal(t, "replay-11062", retry.Receipt.OperationID)
}
