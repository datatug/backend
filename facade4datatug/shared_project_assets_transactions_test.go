package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
)

type assetOrderDB struct {
	dal.DB
	failReceipt    bool
	failCollection string
	failWrite      bool
}
type assetOrderTx struct {
	dal.ReadwriteTransaction
	wrote bool
	fault assetOrderDB
}

func (db assetOrderDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &assetOrderTx{ReadwriteTransaction: tx, fault: db})
	}, options...)
}
func (tx *assetOrderTx) Get(ctx context.Context, r record.Record) error {
	if tx.wrote {
		return errors.New("read after write")
	}
	if !tx.fault.failWrite && r.Key().Collection() == tx.fault.failCollection {
		return errors.New("read fault")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx *assetOrderTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if tx.wrote {
		return nil, errors.New("query after write")
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func (tx *assetOrderTx) Set(ctx context.Context, r record.Record) error {
	tx.wrote = true
	if tx.fault.failWrite && r.Key().Collection() == tx.fault.failCollection {
		return errors.New("write fault")
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}
func (tx *assetOrderTx) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	tx.wrote = true
	if tx.fault.failReceipt && r.Key().Collection() == projectAssetReceipts {
		return errors.New("receipt write fault")
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, o...)
}
func TestSharedAssetAtomicReceiptRollbackAndReadsBeforeWrites(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	db := s.project.db
	s.project.db = assetOrderDB{DB: db, failReceipt: true}
	_, err := s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.Error(t, err)
	rec, storeErr := assetItemsStore(db, space, r.ProjectID)
	assetAssert.NoError(t, storeErr)
	_, err = rec.LoadBoard(ctx, r.Board.ID)
	if !record.IsNotFound(err) {
		t.Fatalf("asset survived receipt failure: %v", err)
	}
	s.project.db = assetOrderDB{DB: db}
	saved, err := s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.NoError(t, err)
	r.IfNoneMatch = false
	r.IfMatch = saved.Revision
	r.OperationID = "guarded-update"
	r.Board.Title = "Updated"
	_, err = s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.NoError(t, err)
}
func TestSharedAssetStorageFailuresReturnNoSuccess(t *testing.T) {
	for _, collection := range []string{projectAssetReceipts, "boards", "queries"} {
		for _, write := range []bool{false, true} {
			t.Run(collection+map[bool]string{false: "read", true: "write"}[write], func(t *testing.T) {
				s, r, space := assetFixture(t)
				base := s.project.db
				s.project.db = assetOrderDB{DB: base, failCollection: collection, failWrite: write, failReceipt: write && collection == projectAssetReceipts}
				result, err := s.SaveProjectBoard(context.Background(), "actor", space, r)
				if write && collection == "queries" {
					assetAssert.NoError(t, err)
					return
				}
				assetAssert.Error(t, err)
				assetAssert.Empty(t, result.Board.ID)
			})
		}
	}
}

func TestSharedAssetReadFaultsAndUnavailableScope(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	base := s.project.db
	for _, read := range []func() error{
		func() error { _, e := s.ReadProjectBoard(ctx, "", space, r.ProjectID, "demo", "b"); return e },
		func() error { _, e := s.ListProjectBoards(ctx, "", space, r.ProjectID, "demo"); return e },
		func() error { _, e := s.ReadProjectEntity(ctx, "", space, r.ProjectID, "demo", "e"); return e },
		func() error { _, e := s.ListProjectEntities(ctx, "", space, r.ProjectID, "demo"); return e },
	} {
		assetAssert.Error(t, read())
	}
	for _, collection := range []string{"boards", "entities"} {
		s.project.db = detectivePersistenceFaultDB{DB: base, collection: collection, err: errors.New("read fault")}
		if collection == "boards" {
			_, err := s.ReadProjectBoard(ctx, "actor", space, r.ProjectID, "demo", "b")
			assetAssert.Error(t, err)
		} else {
			_, err := s.ReadProjectEntity(ctx, "actor", space, r.ProjectID, "demo", "e")
			assetAssert.Error(t, err)
		}
	}
	s.project.db = base
	assetAssert.Error(t, assetRequestScope(s, "actor", space, r.ProjectID, "bad/env"))
	assetAssert.ErrorIs(t, assetFailure(dalgostore.ErrAssetInvalid), ErrDetectiveInvalid)
	assetAssert.ErrorIs(t, assetFailure(dalgostore.ErrAssetLimit), ErrDetectiveCapacity)
	er := dto.SaveEntityRequest{}
	_, err := s.SaveProjectEntity(ctx, "actor", space, er)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	r.Board.Title = strings.Repeat("x", 257<<10)
	_, err = s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	r.Board.Title = strings.Repeat("x", 255<<10)
	_, err = s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.Error(t, err)
	s.now = func() time.Time { return time.Time{} }
	r.Board.Title = "valid"
	_, err = s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
}
func TestSharedAssetCorruptReceiptRefused(t *testing.T) {
	for _, kind := range []string{"board", "entity"} {
		for _, corrupt := range []string{"missing", "revision", "invalid-body"} {
			t.Run(kind+"/"+corrupt, func(t *testing.T) {
				s, r, space := assetFixture(t)
				ctx := context.Background()
				e := datatug.Entity{}
				e.ID = "entity"
				e.Title = "Entity"
				er := dto.SaveEntityRequest{AssetWriteCondition: r.AssetWriteCondition, Entity: e}
				if kind == "board" {
					_, err := s.SaveProjectBoard(ctx, "actor", space, r)
					assetAssert.NoError(t, err)
				} else {
					_, err := s.SaveProjectEntity(ctx, "actor", space, er)
					assetAssert.NoError(t, err)
				}
				err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					id := models4datatug.DetectiveProjectScopeKey("asset-operation", "actor", r.OperationID)
					rr, doc, err := readDetectiveDocument(ctx, tx, space, r.ProjectID, projectAssetReceipts, id)
					if err != nil {
						return err
					}
					var receipt sharedAssetReceipt
					if err = strictAssetDecode(doc.Payload, &receipt); err != nil {
						return err
					}
					if kind == "board" {
						switch corrupt {
						case "missing":
							receipt.Board = nil
						case "revision":
							receipt.Board.Revision = "wrong"
						case "invalid-body":
							receipt.Board.Board.ID = ""
						}
					} else {
						switch corrupt {
						case "missing":
							receipt.Entity = nil
						case "revision":
							receipt.Entity.Revision = "wrong"
						case "invalid-body":
							receipt.Entity.Entity.ID = ""
						}
					}
					doc.Payload, err = json.Marshal(receipt)
					if err != nil {
						return err
					}
					return tx.Set(ctx, rr)
				})
				assetAssert.NoError(t, err)
				if kind == "board" {
					out, err := s.SaveProjectBoard(ctx, "actor", space, r)
					assetAssert.Error(t, err)
					assetAssert.Empty(t, out.Board.ID)
				} else {
					out, err := s.SaveProjectEntity(ctx, "actor", space, er)
					assetAssert.Error(t, err)
					assetAssert.Empty(t, out.Entity.ID)
				}
			})
		}
	}
}

type assetQueryFaultDB struct{ dal.DB }
type assetQueryFaultRead struct{ dal.ReadTransaction }

func (db assetQueryFaultDB) RunReadonlyTransaction(ctx context.Context, w dal.ROTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error { return w(ctx, assetQueryFaultRead{tx}) }, o...)
}
func (tx assetQueryFaultRead) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return nil, errors.New("list query fault")
}
func TestSharedAssetListQueryFailuresAndMissingParent(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	db := s.project.db
	s.project.db = assetQueryFaultDB{db}
	boards, err := s.ListProjectBoards(ctx, "actor", space, r.ProjectID, "demo")
	assetAssert.Error(t, err)
	assetAssert.Nil(t, boards)
	entities, err := s.ListProjectEntities(ctx, "actor", space, r.ProjectID, "demo")
	assetAssert.Error(t, err)
	assetAssert.Nil(t, entities)
	_, err = s.ReadProjectEntity(ctx, "stranger", space, r.ProjectID, "demo", "e")
	assetAssert.Error(t, err)
	s.project.db = db
	parent, _ := models4datatug.NewSharedLinkedProjectRecord(space, r.ProjectID)
	assetAssert.NoError(t, db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, parent.Key()) }))
	_, err = s.ReadProjectBoard(ctx, "actor", space, r.ProjectID, "demo", "b")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
}
func TestSharedAssetPayloadAndReceiptLimits(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	r.Board.Parameters = []datatug.ParameterDef{{ID: "large", Type: "string", DefaultValue: ""}}
	base, err := json.Marshal(r.Board)
	assetAssert.NoError(t, err)
	r.Board.Parameters[0].DefaultValue = strings.Repeat("x", dalgostore.MaxProjectAssetBytes-len(base)-100)
	_, err = s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	r.Board.Parameters[0].DefaultValue = strings.Repeat("x", dalgostore.MaxProjectAssetBytes)
	_, err = s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	r.Board.Parameters = nil
	assetAssert.ErrorIs(t, s.saveProjectAsset(ctx, "", space, r.AssetWriteCondition, "board", &r.Board, new(dto.SaveBoardResponse), nil, nil), ErrDetectiveInvalid)
}

func TestSharedBoardCorruptQueryRefused(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		a, e := s.assetAccess(ctx, tx, "actor", space, r.ProjectID, "demo", false)
		if e != nil {
			return e
		}
		return s.admitBoard(ctx, messageCorruptQueryRead{tx}, "actor", space, r.ProjectID, "demo", &r.Board, a)
	})
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
}
