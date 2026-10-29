package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type lifecycleBoundaryDB struct {
	dal.DB
	mutate func(record.Record)
}
type lifecycleBoundaryTx struct {
	dal.ReadwriteTransaction
	mutate func(record.Record)
}

func (db lifecycleBoundaryDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, lifecycleBoundaryTx{tx, db.mutate})
	}, options...)
}
func (tx lifecycleBoundaryTx) Get(ctx context.Context, r record.Record) error {
	err := tx.ReadwriteTransaction.Get(ctx, r)
	if err == nil {
		tx.mutate(r)
	}
	return err
}

func TestProjectLifecycleExhaustedGenerationAndReservedProviderIdentityRollback(t *testing.T) {
	for _, mode := range []string{"generation exhausted", "reserved identity"} {
		t.Run(mode, func(t *testing.T) {
			f := newLifecyclePersistenceFixture(t)
			if mode == "reserved identity" {
				f.inventory.objects = append(f.inventory.objects, lifecycleHistory(f.query, projectLifecycleHash("reserved by invalid custom provider")))
			}
			request := f.request(f.query, "archive", "prepare-failure")
			if mode == "generation exhausted" {
				f.project.db = lifecycleBoundaryDB{DB: f.db, mutate: func(r record.Record) {
					if r.Key().Collection() == projectLifecycleCollection && r.Key().ID == "control" {
						doc := r.Data().(*m.DetectiveDocument)
						doc.Revision = math.MaxInt64
						doc.Payload = []byte(`{"version":1,"generation":9223372036854775807}`)
					}
				}}
				// Bind the review token to the same exhausted generation read by the
				// final transaction; arithmetic exhaustion must never wrap a fence.
				var view ProjectLifecycleInventoryView
				err := f.project.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					var e error
					_, view, _, e = f.store.load(ctx, tx, f.scope)
					return e
				})
				if err != nil {
					t.Fatal(err)
				}
				request.ExpectedRevision = view.Snapshot.Revision
			}
			out, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request)
			if err == nil || out != (datatug.ProjectLifecycleAck{}) {
				t.Fatal("invalid provider state committed", out, err)
			}
			f.project.db = f.db
			if got := f.review(f.query); got.Target.Archived {
				t.Fatal("failed plan archived source", got)
			}
		})
	}
}

func lifecycleBoundaryDocument(t *testing.T, f *lifecyclePersistenceFixture, collection, id string, revision int64, value any) {
	t.Helper()
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := m.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, collection, id)
		if err := prepareDetectiveDocument(doc, f.scope.SpaceID, f.scope.Project, collection, id, revision, value, sharedTestTime, time.Time{}); err != nil {
			return err
		}
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectLifecyclePublicBoundariesReturnZero(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	for _, mode := range []string{"nil store", "nil project", "missing inventory", "invalid scope", "invalid object", "authority", "hidden", "provider", "missing target", "favorite scan"} {
		t.Run(mode, func(t *testing.T) {
			copyStore := *f.store
			store, scope, object := &copyStore, f.scope, f.query
			copyInventory := *f.inventory
			copyInventory.access = map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{f.query: {CanRead: true, CanManage: true}}
			copyStore.inventory = &copyInventory
			copyProject := *f.project
			copyStore.project = &copyProject
			switch mode {
			case "nil store":
				store = nil
			case "nil project":
				copyStore.project = nil
			case "missing inventory":
				copyStore.inventory = nil
			case "invalid scope":
				scope.Storage = "github"
			case "invalid object":
				object.ID = "../private"
			case "authority":
				scope.ActorID = "unrelated"
			case "hidden":
				copyInventory.access = nil
			case "provider":
				copyInventory.err = errUsageReader
			case "missing target":
				copyInventory.objects = nil
			case "favorite scan":
				copyProject.db = sharedQueryReadFaultDB{DB: f.db, listQueryErr: errUsageReader}
			}
			if out, err := store.ReviewProjectLifecycle(f.ctx, scope, object); err == nil || !reflect.DeepEqual(out, datatug.ProjectLifecycleReview{}) {
				t.Fatalf("failed review leaked state: %+v %v", out, err)
			}
			if mode == "nil store" || mode == "invalid scope" || mode == "authority" {
				if out, err := store.ListProjectLifecycle(f.ctx, scope, false); err == nil || !reflect.DeepEqual(out, datatug.ProjectLifecycleCatalog{}) {
					t.Fatalf("failed catalog leaked state: %+v %v", out, err)
				}
			}
			if mode == "nil store" || mode == "invalid scope" || mode == "authority" || mode == "invalid object" {
				request := datatug.ProjectLifecycleWrite{OperationID: "boundary", ExpectedRevision: "r", Change: datatug.ProjectLifecycleChange{Object: object, Action: "archive"}}
				if out, err := store.ChangeProjectLifecycle(f.ctx, scope, request); err == nil || out != (datatug.ProjectLifecycleAck{}) {
					t.Fatalf("failed mutation acknowledged: %+v %v", out, err)
				}
			}
		})
	}
	if boundedLifecycleInventory([]datatug.ProjectObjectUsage{{Ref: f.query, References: []datatug.ProjectObjectRef{{Kind: "query", ID: strings.Repeat("x", 1<<20)}}}}) {
		t.Fatal("unbounded edge accepted")
	}
}

func TestProjectLifecycleRejectsCorruptStateWithoutPartialCatalog(t *testing.T) {
	for _, mode := range []string{"control schema", "coverage identity", "history digest", "archive without history", "deleted unsupported", "archived missing source", "history missing source", "overlay capacity"} {
		t.Run(mode, func(t *testing.T) {
			f := newLifecyclePersistenceFixture(t)
			switch mode {
			case "control schema":
				lifecycleBoundaryDocument(t, f, projectLifecycleCollection, "control", 1, projectLifecycleControl{Version: 2, Generation: 1})
			case "coverage identity":
				lifecycleBoundaryDocument(t, f, projectLifecycleCollection, "control", 1, projectLifecycleControl{Version: 1, Generation: 1, Coverage: &hostedLifecycleCoverage{}})
			default:
				lifecycleBoundaryDocument(t, f, projectLifecycleCollection, "control", 1, projectLifecycleControl{Version: 1, Generation: 1})
				bucket := projectLifecycleBucket{Version: 1, History: []projectLifecycleHistoryIndex{{Object: f.query, Digest: projectLifecycleHash("history")}}}
				switch mode {
				case "history digest":
					bucket.History[0].Digest = "not a digest"
				case "archive without history":
					bucket.History = []projectLifecycleHistoryIndex{}
					bucket.Archived = []datatug.ProjectObjectRef{f.query}
				case "deleted unsupported":
					bucket.Deleted = []datatug.ProjectObjectRef{{Kind: "entity", ID: "unknown"}}
				case "archived missing source":
					bucket.Archived = []datatug.ProjectObjectRef{f.query}
					f.inventory.objects = nil
				case "history missing source":
					f.inventory.objects = nil
				case "overlay capacity":
					for i := 0; i < 9999; i++ {
						f.inventory.objects = append(f.inventory.objects, datatug.ProjectObjectUsage{Ref: datatug.ProjectObjectRef{Kind: "run", ID: fmt.Sprint(i)}, ContentRevision: "r"})
					}
				}
				lifecycleBoundaryDocument(t, f, projectLifecycleCollection, "archive-"+string(projectLifecycleShard(f.query)), 1, bucket)
			}
			if out, err := f.store.ListProjectLifecycle(f.ctx, f.scope, false); err == nil || !reflect.DeepEqual(out, datatug.ProjectLifecycleCatalog{}) {
				t.Fatalf("corrupt state returned catalog: %+v %v", out, err)
			}
		})
	}
}

func TestProjectLifecycleMutationEncodingAndPersistFailuresRollback(t *testing.T) {
	for _, mode := range []string{"receipt read", "receipt schema", "zero clock", "bucket exhaustion", "receipt encoding", "persist failure", "legacy restore", "duplicate archive"} {
		t.Run(mode, func(t *testing.T) {
			f := newLifecyclePersistenceFixture(t)
			action := "archive"
			if mode == "legacy restore" {
				f.inventory.objects[0].Archived = true
				action = "restore"
			}
			if mode == "duplicate archive" {
				f.change(f.query, "archive", "first")
			}
			request := f.request(f.query, action, "boundary-mutation")
			switch mode {
			case "receipt read":
				f.project.db = sharedQueryWriteFaultDB{DB: f.db, collection: projectLifecycleReceipts, err: errUsageReader}
			case "receipt schema":
				lifecycleBoundaryDocument(t, f, projectLifecycleReceipts, lifecycleReceiptID(f.scope.ActorID, request.OperationID), 1, map[string]any{"future": true})
			case "bucket exhaustion":
				lifecycleBoundaryDocument(t, f, projectLifecycleCollection, "archive-"+string(projectLifecycleShard(f.query)), math.MaxInt64, projectLifecycleBucket{Version: 1, History: []projectLifecycleHistoryIndex{}})
				request.ExpectedRevision = f.review(f.query).Revision
			case "zero clock", "receipt encoding":
				calls := 0
				f.project.now = func() time.Time {
					calls++
					if calls == 1 {
						return sharedTestTime
					}
					if mode == "zero clock" {
						return time.Time{}
					}
					return time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
				}
			case "persist failure":
				f.project.db = sharedQueryWriteFaultDB{DB: f.db, setErrCollection: projectLifecycleCollection}
			}
			if out, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request); err == nil || out != (datatug.ProjectLifecycleAck{}) {
				t.Fatalf("failed transition acknowledged: %+v %v", out, err)
			}
			f.project.db = f.db
			f.project.now = func() time.Time { return sharedTestTime }
			if mode == "zero clock" || mode == "receipt encoding" || mode == "persist failure" {
				if got := f.review(f.query); got.Target.Archived || got.Revision != request.ExpectedRevision {
					t.Fatal("failed operation changed state", got)
				}
			}
		})
	}
}

func TestProjectReferenceGenerationClosureOwnsContextAndOneCommit(t *testing.T) {
	for _, mode := range []string{"invalid source", "invalid target", "generation exhaustion", "bucket exhaustion", "preserving invalid", "encode generation", "nil context", "cancelled", "repeated", "preserving read", "missing bucket", "bucket encode", "generation encode", "generation persist", "existing bucket persist", "deleted ordering"} {
		t.Run(mode, func(t *testing.T) {
			f := newLifecyclePersistenceFixture(t)
			checked := false
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				state, err := readProjectLifecycleState(ctx, tx, f.scope, nil)
				if err != nil {
					return err
				}
				var persist func() error
				switch mode {
				case "invalid source":
					persist, err = PrepareProjectReferenceWrite(ctx, tx, f.scope, datatug.ProjectObjectRef{}, nil, sharedTestTime)
				case "invalid target":
					persist, err = PrepareProjectReferenceWrite(ctx, tx, f.scope, f.query, []datatug.ProjectObjectRef{{Kind: "query", ID: ".."}}, sharedTestTime)
				case "encode generation":
					persist, err = state.prepareGeneration(ctx, tx, f.scope, time.Time{})
				case "generation exhaustion":
					state.generation = math.MaxInt64
					persist, err = state.prepareGeneration(ctx, tx, f.scope, sharedTestTime)
				case "bucket exhaustion":
					state.buckets[projectLifecycleShard(f.query)].stored.Revision = math.MaxInt64
					persist, err = state.prepareArchive(ctx, tx, f.scope, f.query, true, projectLifecycleHash("h"), sharedTestTime)
				case "preserving invalid":
					persist, err = prepareReferencePreservingProjectWrite(ctx, tx, f.scope, time.Time{})
				case "nil context":
					var missingContext context.Context
					persist, err = state.prepareGeneration(missingContext, tx, f.scope, sharedTestTime)
				case "cancelled":
					cancelCtx, cancel := context.WithCancel(ctx)
					persist, err = state.prepareGeneration(cancelCtx, tx, f.scope, sharedTestTime)
					cancel()
				case "repeated":
					persist, err = state.prepareGeneration(ctx, tx, f.scope, sharedTestTime)
					if err == nil {
						if err = persist(); err != nil {
							return err
						}
					}
				case "preserving read":
					_, err = prepareReferencePreservingProjectWrite(ctx, sharedQueryWriteFaultTx{ReadwriteTransaction: tx, collection: projectLifecycleCollection, err: errUsageReader}, f.scope, sharedTestTime)
				case "missing bucket":
					delete(state.buckets, projectLifecycleShard(f.query))
					persist, err = state.prepareArchive(ctx, tx, f.scope, f.query, true, projectLifecycleHash("h"), sharedTestTime)
				default:
					shard := projectLifecycleShard(f.query)
					if mode == "deleted ordering" {
						for i := 0; len(state.deleted) < 3; i++ {
							ref := datatug.ProjectObjectRef{Kind: "card", ID: fmt.Sprintf("deleted-%d", i)}
							if projectLifecycleShard(ref) == shard {
								state.deleted[ref] = true
							}
						}
					}
					at := sharedTestTime
					if mode == "bucket encode" {
						at = time.Time{}
					}
					if mode == "generation encode" {
						state.control.stored.WorkItemID = "illegal-owned-envelope"
					}
					if mode == "generation persist" {
						tx = sharedQueryWriteFaultTx{ReadwriteTransaction: tx, setErrCollection: projectLifecycleCollection}
					}
					if mode == "existing bucket persist" {
						bucket := state.buckets[shard]
						bucket.record.SetError(nil)
						state.buckets[shard] = bucket
						tx = sharedQueryWriteFaultTx{ReadwriteTransaction: tx, setErrCollection: projectLifecycleCollection}
					}
					persist, err = state.prepareArchive(ctx, tx, f.scope, f.query, true, projectLifecycleHash("h"), at)
				}
				if err == nil && persist != nil {
					err = persist()
				}
				if mode == "deleted ordering" {
					return err
				}
				if err == nil {
					t.Fatal("invalid preparation/commit accepted", mode)
				}
				checked = true
				// Roll back intentional mutation attempts, including the first repeated call.
				return errors.New("boundary rollback")
			})
			if mode == "deleted ordering" && err != nil {
				t.Fatal(err)
			}
			if mode != "deleted ordering" && !checked {
				t.Fatal("precondition failed before target boundary", err)
			}
		})
	}
}
