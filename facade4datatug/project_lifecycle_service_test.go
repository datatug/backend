package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// This is a controlled inventory double, not a production completeness adapter.
// Real provider composition remains disabled until every source/writer is covered.
type lifecycleInventoryFixture struct {
	complete bool
	objects  []datatug.ProjectObjectUsage
	access   map[datatug.ProjectObjectRef]ProjectLifecyclePermissions
	err      error
}

func (f *lifecycleInventoryFixture) ReadProjectLifecycleInventory(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectLifecycleInventoryView, error) {
	return ProjectLifecycleInventoryView{Snapshot: datatug.ProjectUsageSnapshot{Complete: f.complete, Objects: f.objects}, Access: f.access}, f.err
}

type lifecyclePersistenceFixture struct {
	t         *testing.T
	ctx       context.Context
	db        dal.DB
	project   *SharedProjectService
	store     *SharedProjectLifecycleStore
	scope     datatug.ProjectLifecycleScope
	inventory *lifecycleInventoryFixture
	query     datatug.ProjectObjectRef
}

func newLifecyclePersistenceFixture(t *testing.T) *lifecyclePersistenceFixture {
	t.Helper()
	db, project := sharedProjectQueryServiceFixture(t)
	created, err := project.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	request := sharedQuerySaveRequest(created.ProjectID, "lifecycle-fixture-query")
	request.Query.ConnectionID = ""
	saved, err := project.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request)
	if err != nil {
		t.Fatal(err)
	}
	ref := datatug.ProjectObjectRef{Kind: "query", ID: "customers"}
	inventory := &lifecycleInventoryFixture{complete: true, objects: []datatug.ProjectObjectUsage{{Ref: ref, Title: "Customers", ContentRevision: saved.Revision}}, access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{ref: {CanRead: true, CanManage: true}}}
	store, err := NewSharedProjectLifecycleStore(project, inventory)
	if err != nil {
		t.Fatal(err)
	}
	return &lifecyclePersistenceFixture{t: t, ctx: context.Background(), db: db, project: project, store: store, scope: datatug.ProjectLifecycleScope{Storage: models4datatug.FirestoreStoreID, ActorID: "actor", SpaceID: created.SpaceID, Project: created.ProjectID, Environment: "demo"}, inventory: inventory, query: ref}
}
func (f *lifecyclePersistenceFixture) review(ref datatug.ProjectObjectRef) datatug.ProjectLifecycleReview {
	f.t.Helper()
	r, err := f.store.ReviewProjectLifecycle(f.ctx, f.scope, ref)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}
func (f *lifecyclePersistenceFixture) request(ref datatug.ProjectObjectRef, action, operation string) datatug.ProjectLifecycleWrite {
	f.t.Helper()
	return datatug.ProjectLifecycleWrite{OperationID: operation, ExpectedRevision: f.review(ref).Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: action}}
}
func (f *lifecyclePersistenceFixture) change(ref datatug.ProjectObjectRef, action, operation string) datatug.ProjectLifecycleAck {
	f.t.Helper()
	ack, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, f.request(ref, action, operation))
	if err != nil {
		f.t.Fatal(err)
	}
	return ack
}

func TestProjectLifecyclePersistsArchiveRestoreAndRetainedReceiptsWithoutChangingDefinitions(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	before, err := f.project.ReadSharedProjectQuery(f.ctx, "actor", f.scope.SpaceID, f.scope.Project, "~", "customers")
	if err != nil {
		t.Fatal(err)
	}
	request := f.request(f.query, "archive", "archive-customers")
	ack, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request)
	if err != nil || ack.Revision == request.ExpectedRevision {
		t.Fatalf("archive: %+v %v", ack, err)
	}
	// Construct a fresh facade over the persisted database; no in-process archive cache.
	f.store, err = NewSharedProjectLifecycleStore(f.project, f.inventory)
	if err != nil {
		t.Fatal(err)
	}
	r := f.review(f.query)
	if !r.Target.Archived || r.Revision != ack.Revision || !r.CanRestore || r.CanArchive || r.CanDelete || len(r.Incoming) != 0 {
		t.Fatalf("persisted review: %+v", r)
	}
	for _, archived := range []bool{false, true} {
		catalog, err := f.store.ListProjectLifecycle(f.ctx, f.scope, archived)
		if err != nil {
			t.Fatal(err)
		}
		if archived && (len(catalog.Items) != 1 || catalog.Items[0].Ref != f.query) || !archived && len(catalog.Items) != 0 {
			t.Fatalf("catalog: %+v", catalog)
		}
	}
	restored := f.change(f.query, "restore", "restore-customers")
	if restored.Revision == ack.Revision || f.review(f.query).Target.Archived {
		t.Fatal("restore was not persisted")
	}
	replay, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request)
	if err != nil || replay != ack || f.review(f.query).Target.Archived || f.review(f.query).Revision != restored.Revision {
		t.Fatalf("replay re-applied archive: %+v %v", replay, err)
	}
	after, err := f.project.ReadSharedProjectQuery(f.ctx, "actor", f.scope.SpaceID, f.scope.Project, "~", "customers")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("lifecycle changed definition: %v", err)
	}
}

func TestProjectLifecycleRestoreDoesNotConsumeHistoryInventoryCapacity(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	for i := 0; i < 9998; i++ {
		f.inventory.objects = append(f.inventory.objects, datatug.ProjectObjectUsage{Ref: datatug.ProjectObjectRef{Kind: "run", ID: fmt.Sprintf("run-%d", i)}, Historical: true, ContentRevision: "r"})
	}
	f.change(f.query, "archive", "archive-at-capacity")
	r := f.review(f.query)
	if !r.CanRestore {
		t.Fatal("archive consumed capacity needed to restore")
	}
	f.change(f.query, "restore", "restore-at-capacity")
	// Repeat transitions at full graph capacity: only the rolling history digest
	// changes, while both immutable operation receipts remain independently stored.
	f.change(f.query, "archive", "archive-again-at-capacity")
	f.change(f.query, "restore", "restore-again-at-capacity")
	if got := f.review(f.query); got.Target.Archived || len(got.Incoming) != 0 {
		t.Fatalf("history projection grew or restore failed: %+v", got)
	}
	for _, operation := range []string{"archive-at-capacity", "restore-at-capacity", "archive-again-at-capacity", "restore-again-at-capacity"} {
		r, _ := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, projectLifecycleReceipts, lifecycleReceiptID(f.scope.ActorID, operation))
		if err := f.db.Get(f.ctx, r); err != nil {
			t.Fatalf("immutable receipt missing: %s: %v", operation, err)
		}
	}
}

func TestProjectLifecycleRefusesNewHistoryBeyondCapacityAndIncompleteIndex(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	for i := 0; i < 9999; i++ {
		f.inventory.objects = append(f.inventory.objects, datatug.ProjectObjectUsage{Ref: datatug.ProjectObjectRef{Kind: "run", ID: fmt.Sprintf("run-%d", i)}, Historical: true, ContentRevision: "r"})
	}
	if f.review(f.query).CanArchive {
		t.Fatal("archive offered without room for identity audit index")
	}
	if _, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, f.request(f.query, "archive", "overflow")); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatalf("capacity overflow: %v", err)
	}
	f.inventory.objects = f.inventory.objects[:1]
	f.change(f.query, "archive", "archive-before-corruption")
	// A pre-index bucket cannot silently establish complete history coverage.
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		id := "archive-" + string(projectLifecycleShard(f.query))
		r, doc, err := readDetectiveDocument(ctx, tx, f.scope.SpaceID, f.scope.Project, projectLifecycleCollection, id)
		if err != nil {
			return err
		}
		if err = prepareDetectiveDocument(doc, f.scope.SpaceID, f.scope.Project, projectLifecycleCollection, id, doc.Revision+1, projectLifecycleBucket{Version: 1, Archived: []datatug.ProjectObjectRef{f.query}}, sharedTestTime, time.Time{}); err != nil {
			return err
		}
		return tx.Set(ctx, r)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.ReviewProjectLifecycle(f.ctx, f.scope, f.query); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatalf("missing history index trusted: %v", err)
	}
}

func TestProjectLifecycleReviewMatchesFirstArchiveByteCapacity(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	object := &f.inventory.objects[0]
	// The source graph fits, but adding its first permanent history projection
	// does not. Review must not offer a transition that write admission rejects.
	available := (4 << 20) - 128 - 6*(len(object.Ref.Kind)+len(object.Ref.ID)+len(object.ContentRevision))
	object.Title = strings.Repeat("x", available/6-20)
	if !boundedLifecycleInventory(f.inventory.objects) {
		t.Fatal("source fixture must fit the inventory budget")
	}
	r := f.review(f.query)
	if r.CanArchive {
		t.Fatal("archive offered without room for its permanent history index")
	}
	request := datatug.ProjectLifecycleWrite{OperationID: "byte-capacity", ExpectedRevision: r.Revision, Change: datatug.ProjectLifecycleChange{Object: f.query, Action: "archive"}}
	if _, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatalf("archive exceeded byte capacity: %v", err)
	}
}

func TestProjectLifecycleFreshReferencesPermissionsAndIncompleteInventory(t *testing.T) {
	for _, failure := range []string{"incomplete", "new reference", "permission revoked", "oversized graph"} {
		t.Run(failure, func(t *testing.T) {
			f := newLifecyclePersistenceFixture(t)
			request := f.request(f.query, "archive", "archive-attempt")
			beforeRecord, beforeControl := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, projectLifecycleCollection, "control")
			if err := f.db.Get(f.ctx, beforeRecord); err != nil {
				t.Fatal(err)
			}
			switch failure {
			case "incomplete":
				f.inventory.complete = false
			case "new reference":
				f.inventory.objects = append(f.inventory.objects, datatug.ProjectObjectUsage{Ref: datatug.ProjectObjectRef{Kind: "board", ID: "active-board"}, ContentRevision: "b1", References: []datatug.ProjectObjectRef{f.query}})
			case "permission revoked":
				f.inventory.access[f.query] = ProjectLifecyclePermissions{CanRead: true}
			case "oversized graph":
				f.inventory.objects[0].Title = strings.Repeat("x", 1<<20)
			}
			if _, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request); err == nil {
				t.Fatal("unverified/stale/unauthorized archive succeeded")
			}
			r, afterControl := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, projectLifecycleCollection, "control")
			if err := f.db.Get(f.ctx, r); err != nil || !reflect.DeepEqual(beforeControl, afterControl) {
				t.Fatalf("refused operation changed lifecycle state: %v", err)
			}
			if failure == "new reference" {
				r := f.review(f.query)
				if r.CanArchive || r.CanDelete || len(r.Incoming) != 1 || !r.Incoming[0].Restricted {
					t.Fatalf("hidden active reference: %+v", r)
				}
				request.ExpectedRevision = r.Revision
				if _, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request); !errors.Is(err, datatug.ErrProjectObjectReferenced) {
					t.Fatalf("fresh active reference ignored: %v", err)
				}
			}
		})
	}
}

func TestProjectLifecycleRestoreChecksDependenciesAndNeverReactivatesLegacyState(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	dependency := datatug.ProjectObjectRef{Kind: "board", ID: "dependency"}
	f.inventory.objects[0].References = []datatug.ProjectObjectRef{dependency}
	f.inventory.objects = append(f.inventory.objects, datatug.ProjectObjectUsage{Ref: dependency, ContentRevision: "dependency"})
	f.inventory.access[dependency] = ProjectLifecyclePermissions{CanRead: true, CanManage: true}
	f.change(f.query, "archive", "archive-query")
	f.change(dependency, "archive", "archive-dependency")
	r := f.review(f.query)
	if r.CanRestore {
		t.Fatal("restore offered with archived dependency")
	}
	request := datatug.ProjectLifecycleWrite{OperationID: "restore-blocked", ExpectedRevision: r.Revision, Change: datatug.ProjectLifecycleChange{Object: f.query, Action: "restore"}}
	if _, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request); !errors.Is(err, datatug.ErrProjectObjectReferenced) {
		t.Fatal(err)
	}
	f.change(dependency, "restore", "restore-dependency")
	f.change(f.query, "restore", "restore-query")
	f.inventory.objects[0].Archived = true // legacy source-owned lifecycle requires its typed restore adapter
	r = f.review(f.query)
	if r.CanRestore {
		t.Fatal("metadata restore advertised for legacy archived definition")
	}
}

func TestProjectLifecycleAtomicRollbackAndReadBeforeWrite(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	request := f.request(f.query, "archive", "atomic-archive")
	f.project.db = assetOrderDB{DB: sharedQueryWriteFaultDB{DB: f.db, insertErrCollection: projectLifecycleReceipts}}
	if _, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request); err == nil {
		t.Fatal("receipt failure acknowledged")
	}
	f.project.db = assetOrderDB{DB: f.db}
	r := f.review(f.query)
	if r.Target.Archived || r.Revision != request.ExpectedRevision || len(r.Incoming) != 0 {
		t.Fatalf("partial archive survived rollback: %+v", r)
	}
	if _, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request); err != nil {
		t.Fatal(err)
	}
}

func TestProjectLifecycleReferenceAdmissionSharesGenerationAndRejectsArchivedTargets(t *testing.T) {
	// This tests the admission primitive only; real reference writers must also
	// persist their source in this transaction before coverage can be complete.
	f := newLifecyclePersistenceFixture(t)
	request := f.request(f.query, "archive", "stale-review")
	source := datatug.ProjectObjectRef{Kind: "run", ID: "accepted-execution"}
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		persist, err := PrepareProjectReferenceWrite(ctx, tx, f.scope, source, []datatug.ProjectObjectRef{f.query}, sharedTestTime)
		if err != nil {
			return err
		}
		return persist()
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request); !errors.Is(err, datatug.ErrProjectLifecycleConflict) {
		t.Fatalf("reference-generation change missed: %v", err)
	}
	f.change(f.query, "archive", "archive-after-generation-check")
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := PrepareProjectReferenceWrite(ctx, tx, f.scope, source, []datatug.ProjectObjectRef{f.query}, sharedTestTime)
		return err
	})
	if !errors.Is(err, datatug.ErrProjectObjectReferenced) {
		t.Fatalf("new reference to archived target admitted: %v", err)
	}
}

func TestProjectLifecycleReplayBindsContextAndDoesNotAuthorizeDeletion(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	request := f.request(f.query, "archive", "scope-bound-receipt")
	f.change(f.query, "archive", request.OperationID)
	changed := f.scope
	changed.Environment = "prod"
	if _, err := f.store.ChangeProjectLifecycle(f.ctx, changed, request); !errors.Is(err, datatug.ErrProjectLifecycleConflict) {
		t.Fatalf("replay changed permission context: %v", err)
	}
	request.Change.Action = "delete"
	if _, err := f.store.ChangeProjectLifecycle(f.ctx, f.scope, request); !errors.Is(err, datatug.ErrProjectLifecycleInvalid) {
		t.Fatalf("unsupported delete admitted: %v", err)
	}
	f.inventory.access[f.query] = ProjectLifecyclePermissions{}
	if catalog, err := f.store.ListProjectLifecycle(f.ctx, f.scope, true); err != nil || len(catalog.Items) != 0 {
		t.Fatalf("hidden target leaked in catalog: %+v %v", catalog, err)
	}
	var absent *lifecycleInventoryFixture
	if _, err := NewSharedProjectLifecycleStore(f.project, absent); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal("typed-nil inventory admitted")
	}
}
