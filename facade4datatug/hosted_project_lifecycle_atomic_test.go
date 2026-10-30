package facade4datatug

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type hostedLifecycleFaultDB struct {
	dal.DB
	fail string
}
type hostedLifecycleFaultTx struct {
	dal.ReadwriteTransaction
	db    *hostedLifecycleFaultDB
	wrote bool
}

func (db *hostedLifecycleFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &hostedLifecycleFaultTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}
func (tx *hostedLifecycleFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.wrote {
		return errors.New("read after write")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx *hostedLifecycleFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if tx.wrote {
		return nil, errors.New("query after write")
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func (tx *hostedLifecycleFaultTx) Set(ctx context.Context, r record.Record) error {
	tx.wrote = true
	if r.Key().Collection() == projectLifecycleCollection && (tx.db.fail == "fence" && r.Key().ID == "control" || tx.db.fail == "tombstone" && r.Key().ID != "control") {
		return errors.New("lifecycle write fault")
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}
func (tx *hostedLifecycleFaultTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	tx.wrote = true
	if tx.db.fail == "receipt" && r.Key().Collection() == projectLifecycleReceipts {
		return errors.New("receipt fault")
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, options...)
}
func (tx *hostedLifecycleFaultTx) Delete(ctx context.Context, key *record.Key) error {
	tx.wrote = true
	if tx.db.fail == "delete" {
		return errors.New("source delete fault")
	}
	return tx.ReadwriteTransaction.Delete(ctx, key)
}

func TestHostedLifecycleDeleteAtomicRollbackAllPhysicalWrites(t *testing.T) {
	for _, failure := range []string{"fence", "tombstone", "delete", "receipt"} {
		t.Run(failure, func(t *testing.T) {
			base, project := newHostedLifecycleProject(t)
			db := &hostedLifecycleFaultDB{DB: base}
			project.db = db
			services, err := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			created, err := services.Project.Create(ctx, sharedCommand())
			if err != nil {
				t.Fatal(err)
			}
			f := hostedLifecycleFixture{services: services, scope: datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}, db: db}
			query := bootstrapLifecycleDefinition("query").(*datatug.QueryDefWithFolderPath)
			r, q := m.NewSharedProjectQueryRecord(created.SpaceID, created.ProjectID, query.FolderPath, query.ID)
			*q = m.SharedProjectQuery{Version: 1, SpaceID: created.SpaceID, ProjectID: created.ProjectID, FolderPath: query.FolderPath, QueryID: query.ID, Query: *query, Revision: m.SharedProjectQueryRevision(*query), UpdatedAt: sharedTestTime}
			if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
				t.Fatal(err)
			}
			ref := datatug.ProjectObjectRef{Kind: "query", ID: query.ID}
			before := f.review(t, ref)
			request := datatug.ProjectLifecycleWrite{OperationID: "delete-atomic", ExpectedRevision: before.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "delete"}}
			db.fail = failure
			ack, err := services.Lifecycle.ChangeProjectLifecycle(ctx, f.scope, request)
			if err == nil || ack.OperationID != "" {
				t.Fatal("failure returned success", ack, err)
			}
			db.fail = ""
			after := f.review(t, ref)
			if before.Revision != after.Revision || !after.Complete || !after.CanDelete {
				t.Fatalf("partial lifecycle writes survived %s: %+v", failure, after)
			}
			receipt, _ := m.NewDetectiveDocumentRecord(created.SpaceID, created.ProjectID, projectLifecycleReceipts, lifecycleReceiptID("actor", request.OperationID))
			if err = db.Get(ctx, receipt); !record.IsNotFound(err) {
				t.Fatal("failed delete kept receipt", err)
			}
			if _, err = services.Lifecycle.ChangeProjectLifecycle(ctx, f.scope, request); err != nil {
				t.Fatal("clean retry failed", err)
			}
		})
	}
}

func TestHostedLifecycleRealProviderIncomingWriterArchiveRace(t *testing.T) {
	for attempt := 0; attempt < 8; attempt++ {
		f := newHostedLifecycleFixture(t)
		ctx := context.Background()
		query := datatug.ProjectObjectRef{Kind: "query", ID: "customers"}
		before := f.review(t, query)
		request := datatug.ProjectLifecycleWrite{OperationID: "racing-archive", ExpectedRevision: before.Revision, Change: datatug.ProjectLifecycleChange{Object: query, Action: "archive"}}
		card := datatug.Card{ID: "racing-card", Title: "Racing card", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "customers"}}}}
		start := make(chan struct{})
		var group sync.WaitGroup
		group.Add(2)
		var archiveErr, writerErr error
		go func() {
			defer group.Done()
			<-start
			_, archiveErr = f.services.Lifecycle.ChangeProjectLifecycle(ctx, f.scope, request)
		}()
		go func() {
			defer group.Done()
			<-start
			writerErr = f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				store, err := assetItemsStore(tx, f.scope.SpaceID, f.scope.Project)
				if err != nil {
					return err
				}
				persist, err := f.services.Project.prepareDefinitionWrite(ctx, tx, f.scope, datatug.ProjectObjectRef{Kind: "card", ID: card.ID}, &card, sharedTestTime)
				if err != nil {
					return err
				}
				if err = store.SaveCard(ctx, &card); err != nil {
					return err
				}
				return persist()
			})
		}()
		close(start)
		group.Wait()
		if archiveErr == nil && writerErr == nil {
			t.Fatal("archive and incoming reference both committed")
		}
		review := f.review(t, query)
		if archiveErr == nil {
			if !review.Target.Archived || !errors.Is(writerErr, datatug.ErrProjectObjectReferenced) {
				t.Fatal("archive won without fencing writer", writerErr)
			}
		} else if writerErr == nil {
			if review.Target.Archived || review.CanArchive || (!errors.Is(archiveErr, datatug.ErrProjectLifecycleConflict) && !errors.Is(archiveErr, datatug.ErrProjectObjectReferenced)) {
				t.Fatal("writer won without protecting target", archiveErr)
			}
		} else {
			t.Fatal("neither valid transaction committed", archiveErr, writerErr)
		}
	}
}
