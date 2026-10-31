package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type visibilityGuardFixture struct {
	db        dal.DB
	project   *SharedProjectService
	store     *ProjectVisibilityStore
	scope     datatug.ProjectLifecycleScope
	target    datatug.ProjectObjectRef
	view      ProjectVisibilityTargets
	sourceErr error
}

func newVisibilityGuardFixture(t *testing.T) *visibilityGuardFixture {
	t.Helper()
	db, project, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, project)
	f := &visibilityGuardFixture{db: db, project: project, scope: datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.GithubStoreID, Project: "repo@owner@folder", Branch: "main"}, target: datatug.ProjectObjectRef{Kind: "query", ID: "query"}}
	f.view = ProjectVisibilityTargets{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceRevision: "pinned-head", Objects: []datatug.ProjectObjectUsage{{Ref: f.target, Title: "Query", ContentRevision: "source-revision"}}, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{f.target: {CanRead: true, CanManage: true}}}
	provider := ProjectVisibilityInventoryFunc(func(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
		return f.view, f.sourceErr
	})
	var err error
	f.store, err = NewProjectVisibilityStore(ProjectVisibilityOptions{Project: project, GitHub: provider})
	if err != nil {
		t.Fatal(err)
	}
	return f
}
func (f *visibilityGuardFixture) request(t *testing.T, action, operation string) datatug.ProjectLifecycleWrite {
	t.Helper()
	catalog, err := f.store.ListProjectLifecycle(context.Background(), f.scope, false)
	if err != nil {
		t.Fatal(err)
	}
	return datatug.ProjectLifecycleWrite{OperationID: operation, ExpectedRevision: catalog.Revision, Change: datatug.ProjectLifecycleChange{Object: f.target, Action: action}}
}

func TestVisibilityUnavailableScopeAndCurrentReadPermissions(t *testing.T) {
	if _, err := NewProjectVisibilityStore(ProjectVisibilityOptions{}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal(err)
	}
	var absent *ProjectVisibilityStore
	if _, err := absent.ListProjectLifecycle(context.Background(), datatug.ProjectLifecycleScope{}, false); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal(err)
	}
	if _, err := absent.ReviewProjectLifecycle(context.Background(), datatug.ProjectLifecycleScope{}, datatug.ProjectObjectRef{}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal(err)
	}
	if _, err := absent.ChangeProjectLifecycle(context.Background(), datatug.ProjectLifecycleScope{}, datatug.ProjectLifecycleWrite{}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal(err)
	}
	f := newVisibilityGuardFixture(t)
	for _, change := range []func(*datatug.ProjectLifecycleScope){func(s *datatug.ProjectLifecycleScope) { s.Storage = "local" }, func(s *datatug.ProjectLifecycleScope) { s.Branch = "" }, func(s *datatug.ProjectLifecycleScope) { s.SpaceID = "forged" }, func(s *datatug.ProjectLifecycleScope) { s.ActorID = "" }, func(s *datatug.ProjectLifecycleScope) {
		s.Storage = m.FirestoreStoreID
		s.Branch = ""
		s.Project = "../invalid"
	}} {
		scope := f.scope
		change(&scope)
		if _, err := f.store.ListProjectLifecycle(context.Background(), scope, false); !errors.Is(err, datatug.ErrProjectLifecycleInvalid) {
			t.Fatalf("invalid scope reached provider: %+v %v", scope, err)
		}
	}
	f.view.Access[f.target] = ProjectLifecyclePermissions{CanRead: true}
	review, err := f.store.ReviewProjectLifecycle(context.Background(), f.scope, f.target)
	if err != nil || review.CanArchive || review.CanRestore || review.CanDelete {
		t.Fatalf("read-only actor acquired mutation: %+v %v", review, err)
	}
	if _, err = f.store.ChangeProjectLifecycle(context.Background(), f.scope, f.request(t, "archive", "readonly")); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("read-only mutation admitted", err)
	}
	f.view.Access[f.target] = ProjectLifecyclePermissions{}
	if _, err = f.store.ReviewProjectLifecycle(context.Background(), f.scope, f.target); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("unreadable object disclosed", err)
	}
	catalog, err := f.store.ListProjectLifecycle(context.Background(), f.scope, false)
	if err != nil || len(catalog.Items) != 0 {
		t.Fatalf("unreadable target leaked: %+v %v", catalog, err)
	}
}

func TestVisibilityRejectsUnknownProviderTargetsAndIncompleteBindings(t *testing.T) {
	for _, mode := range []string{"provider error", "invalid owner", "invalid ref", "history", "duplicate", "too many", "oversized", "additional error", "additional owner", "duplicate capabilities"} {
		t.Run(mode, func(t *testing.T) {
			f := newVisibilityGuardFixture(t)
			sentinel := errors.New("source unavailable")
			switch mode {
			case "provider error":
				f.sourceErr = sentinel
			case "invalid owner":
				f.view.SpaceID = "../foreign"
			case "invalid ref":
				f.view.Objects[0].Ref.ID = "../unsafe"
			case "history":
				f.view.Objects[0].Historical = true
			case "duplicate":
				f.view.Objects = append(f.view.Objects, f.view.Objects[0])
			case "too many":
				f.view.Objects = make([]datatug.ProjectObjectUsage, 10001)
			case "oversized":
				f.view.Objects[0].Title = strings.Repeat("x", 4<<20)
			default:
				f.store.options.Additional = ProjectVisibilityInventoryFunc(func(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
					if mode == "additional error" {
						return ProjectVisibilityTargets{}, sentinel
					}
					out := ProjectVisibilityTargets{SpaceID: f.view.SpaceID, ProjectID: f.view.ProjectID, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{}}
					if mode == "additional owner" {
						out.ProjectID = "foreign"
					}
					if mode == "duplicate capabilities" {
						out.Access[f.target] = ProjectLifecyclePermissions{CanRead: true}
					}
					return out, nil
				})
			}
			if _, err := f.store.ListProjectLifecycle(context.Background(), f.scope, false); err == nil {
				t.Fatal("unsafe provider catalog accepted")
			}
		})
	}
	// A nil primary capability map is not authority. An additional owning source
	// may still expose its own authorized target without mutating a cached map.
	f := newVisibilityGuardFixture(t)
	f.view.Access = nil
	work := datatug.ProjectObjectRef{Kind: "work", ID: "work"}
	f.store.options.Additional = ProjectVisibilityInventoryFunc(func(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
		return ProjectVisibilityTargets{SpaceID: f.view.SpaceID, ProjectID: f.view.ProjectID, Objects: []datatug.ProjectObjectUsage{{Ref: work, Title: "Work"}}, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{work: {CanRead: true}}}, nil
	})
	catalog, err := f.store.ListProjectLifecycle(context.Background(), f.scope, false)
	if err != nil || len(catalog.Items) != 1 || catalog.Items[0].Ref != work || f.view.Access != nil || len(f.view.Objects) != 1 {
		t.Fatalf("source capability isolation lost: %+v %v", catalog, err)
	}
}

type visibilityGuardReadDB struct {
	dal.DB
	wrap func(dal.ReadTransaction) dal.ReadTransaction
}

func (db visibilityGuardReadDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error { return worker(ctx, db.wrap(tx)) }, options...)
}
func TestVisibilityReadFailuresCoverBothMetadataPartitions(t *testing.T) {
	f := newVisibilityGuardFixture(t)
	sentinel := errors.New("metadata reader failed")
	for _, allow := range []int{0, 17} {
		err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := readProjectVisibilityMetadata(ctx, &cloudFailAfterTx{ReadTransaction: tx, allow: allow, err: sentinel}, f.scope, f.view)
			return err
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("partition read %d ignored failure: %v", allow, err)
		}
	}
	f.project.db = visibilityGuardReadDB{DB: f.db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return &cloudFailAfterTx{ReadTransaction: tx, err: sentinel}
	}}
	if _, err := f.store.ReviewProjectLifecycle(context.Background(), f.scope, f.target); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
}

func TestVisibilityReceiptIntegrityAndTransactionRollback(t *testing.T) {
	for _, failure := range []string{"stale", "invalid action", "receipt write", "control write", "clock", "corrupt receipt", "receipt read"} {
		t.Run(failure, func(t *testing.T) {
			f := newVisibilityGuardFixture(t)
			request := f.request(t, "archive", "guarded-archive")
			switch failure {
			case "stale":
				request.ExpectedRevision = "stale"
			case "invalid action":
				request.Change.Action = "purge"
			case "receipt read":
				f.project.db = sharedQueryWriteFaultDB{DB: f.db, collection: projectVisibilityReceipts, err: errors.New("receipt storage failed")}
			case "receipt write":
				f.project.db = sharedQueryWriteFaultDB{DB: f.db, insertErrCollection: projectVisibilityReceipts}
			case "control write":
				f.project.db = sharedQueryWriteFaultDB{DB: f.db, setErrCollection: projectLifecycleCollection}
			case "clock":
				f.project.now = func() time.Time { return time.Time{} }
			case "corrupt receipt":
				if _, err := f.store.ChangeProjectLifecycle(context.Background(), f.scope, request); err != nil {
					t.Fatal(err)
				}
				r, doc := m.NewDetectiveDocumentRecord(f.view.SpaceID, f.view.ProjectID, projectVisibilityReceipts, lifecycleReceiptID("actor", request.OperationID))
				if err := f.db.Get(context.Background(), r); err != nil {
					t.Fatal(err)
				}
				var receipt projectVisibilityReceipt
				if json.Unmarshal(doc.Payload, &receipt) != nil {
					t.Fatal("bad fixture")
				}
				receipt.Result.Revision = "v1-x"
				doc.Payload, _ = json.Marshal(receipt)
				if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.store.ChangeProjectLifecycle(context.Background(), f.scope, request); err == nil {
				t.Fatal("unsafe or uncommitted transition acknowledged")
			}
			if failure == "receipt write" || failure == "control write" {
				f.project.db = f.db
				catalog, err := f.store.ListProjectLifecycle(context.Background(), f.scope, true)
				if err != nil || len(catalog.Items) != 0 {
					t.Fatalf("transaction failure leaked visibility: %+v %v", catalog, err)
				}
			}
		})
	}
}

type visibilityDeleteStub struct{ called bool }

func (s *visibilityDeleteStub) ListProjectLifecycle(context.Context, datatug.ProjectLifecycleScope, bool) (datatug.ProjectLifecycleCatalog, error) {
	return datatug.ProjectLifecycleCatalog{}, nil
}
func (s *visibilityDeleteStub) ReviewProjectLifecycle(context.Context, datatug.ProjectLifecycleScope, datatug.ProjectObjectRef) (datatug.ProjectLifecycleReview, error) {
	return datatug.ProjectLifecycleReview{}, nil
}
func (s *visibilityDeleteStub) ChangeProjectLifecycle(_ context.Context, _ datatug.ProjectLifecycleScope, write datatug.ProjectLifecycleWrite) (datatug.ProjectLifecycleAck, error) {
	s.called = true
	return datatug.ProjectLifecycleAck{OperationID: write.OperationID, Change: write.Change, Revision: "delete-owner-proof"}, nil
}
func TestVisibilityDeleteDelegatesOnlyToExplicitOwningPort(t *testing.T) {
	f := newVisibilityGuardFixture(t)
	request := f.request(t, "delete", "strict-delete")
	if _, err := f.store.ChangeProjectLifecycle(context.Background(), f.scope, request); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal(err)
	}
	port := &visibilityDeleteStub{}
	f.store.options.Delete = port
	if _, err := f.store.ChangeProjectLifecycle(context.Background(), f.scope, request); err != nil || !port.called {
		t.Fatal("explicit owning delete port not used", err)
	}
}

type visibilityLegacyGuard struct {
	view    ProjectVisibilityTargets
	prepare func() (PreparedProjectVisibilityRestore, error)
}

func (g *visibilityLegacyGuard) ReadProjectVisibility(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
	return g.view, nil
}
func (g *visibilityLegacyGuard) PrepareProjectVisibilityRestore(context.Context, dal.ReadwriteTransaction, datatug.ProjectLifecycleScope, datatug.ProjectObjectRef) (PreparedProjectVisibilityRestore, error) {
	return g.prepare()
}

func TestVisibilityLegacyRestoreRequiresExactOwningTransition(t *testing.T) {
	for _, mode := range []string{"missing adapter", "owner failure", "wrong identity", "still archived", "history", "missing revision", "title changed", "missing apply", "apply failure", "success"} {
		t.Run(mode, func(t *testing.T) {
			f := newVisibilityGuardFixture(t)
			work := datatug.ProjectObjectRef{Kind: "work", ID: "legacy-work"}
			sentinel := errors.New("owning transition failed")
			source := datatug.ProjectObjectUsage{Ref: work, Title: "Legacy", Archived: true, ContentRevision: "1"}
			adapter := &visibilityLegacyGuard{view: ProjectVisibilityTargets{SpaceID: f.view.SpaceID, ProjectID: f.view.ProjectID, Objects: []datatug.ProjectObjectUsage{source}, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{work: {CanRead: true, CanManage: true}}}}
			adapter.prepare = func() (PreparedProjectVisibilityRestore, error) {
				if mode == "owner failure" {
					return PreparedProjectVisibilityRestore{}, sentinel
				}
				next := source
				next.Archived = false
				next.ContentRevision = "2"
				prepared := PreparedProjectVisibilityRestore{Target: next, Apply: func() error {
					if mode == "apply failure" {
						return sentinel
					}
					adapter.view.Objects[0] = next
					return nil
				}}
				switch mode {
				case "wrong identity":
					prepared.Target.Ref.ID = "another"
				case "still archived":
					prepared.Target.Archived = true
				case "history":
					prepared.Target.Historical = true
				case "missing revision":
					prepared.Target.ContentRevision = ""
				case "title changed":
					prepared.Target.Title = "Other"
				case "missing apply":
					prepared.Apply = nil
				}
				return prepared, nil
			}
			f.store.options.Additional = adapter
			if mode == "missing adapter" {
				f.store.options.Additional = ProjectVisibilityInventoryFunc(adapter.ReadProjectVisibility)
			}
			review, err := f.store.ReviewProjectLifecycle(context.Background(), f.scope, work)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "missing adapter" && review.CanRestore {
				t.Fatal("source-owned archive advertised unsupported restore")
			}
			write := datatug.ProjectLifecycleWrite{OperationID: "restore-legacy", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: work, Action: "restore"}}
			ack, err := f.store.ChangeProjectLifecycle(context.Background(), f.scope, write)
			if mode != "success" {
				if err == nil {
					t.Fatal("invalid owning restore acknowledged")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			current, err := f.store.ReviewProjectLifecycle(context.Background(), f.scope, work)
			if err != nil || current.Target.Archived || current.Revision != ack.Revision {
				t.Fatalf("owning restore and metadata diverged: %+v %+v %v", ack, current, err)
			}
			if _, err = f.store.ChangeProjectLifecycle(context.Background(), f.scope, datatug.ProjectLifecycleWrite{OperationID: "already-restored", ExpectedRevision: current.Revision, Change: write.Change}); !errors.Is(err, datatug.ErrProjectLifecycleConflict) {
				t.Fatal("restored target repeated transition", err)
			}
		})
	}
}

func TestVisibilityCatalogRejectsDeletedSourceIdentityAndOversizedInternalSessionKey(t *testing.T) {
	f := newVisibilityGuardFixture(t)
	for _, mode := range []string{"deleted", "session key"} {
		view := f.view
		state := projectVisibilityMetadata{}
		if mode == "deleted" {
			state.source.deleted = map[datatug.ProjectObjectRef]bool{f.target: true}
		} else {
			ref := datatug.ProjectObjectRef{Kind: "session", ID: strings.Repeat("x", 513)}
			view.Objects = []datatug.ProjectObjectUsage{{Ref: ref}}
			view.Access = map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{ref: {CanRead: true}}
		}
		if _, err := visibilityCatalog(f.scope, view, state); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
			t.Fatalf("unsafe %s catalog admitted: %v", mode, err)
		}
	}
}

func TestVisibilityWriteRejectsSaturatedMetadataAndOversizedReceipt(t *testing.T) {
	for _, mode := range []string{"saturated bucket", "receipt bounds"} {
		t.Run(mode, func(t *testing.T) {
			f := newVisibilityGuardFixture(t)
			if mode == "receipt bounds" {
				f.scope.ActorID = strings.Repeat("a", 300000)
			} else {
				if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					state, err := readVisibilityLifecycleState(ctx, tx, f.scope, f.view)
					if err != nil {
						return err
					}
					control := state.control
					if err := prepareDetectiveDocument(control.stored, f.view.SpaceID, f.view.ProjectID, projectLifecycleCollection, control.record.Key().ID.(string), 1, projectLifecycleControl{Version: 1, Generation: 1}, sharedTestTime, time.Time{}); err != nil {
						return err
					}
					bucket := state.buckets[projectLifecycleShard(f.target)]
					if err := prepareDetectiveDocument(bucket.stored, f.view.SpaceID, f.view.ProjectID, projectLifecycleCollection, bucket.record.Key().ID.(string), 1, projectLifecycleBucket{Version: 1, History: []projectLifecycleHistoryIndex{}}, sharedTestTime, time.Time{}); err != nil {
						return err
					}
					if err := tx.Set(ctx, control.record); err != nil {
						return err
					}
					return tx.Set(ctx, bucket.record)
				}); err != nil {
					t.Fatal(err)
				}
				f.project.db = visibilitySaturatedDB{DB: f.db, object: f.target}
			}
			write := f.request(t, "archive", "metadata-bound")
			if _, err := f.store.ChangeProjectLifecycle(context.Background(), f.scope, write); err == nil {
				t.Fatal("unpersistable transition acknowledged")

			}
			archived, err := f.store.ListProjectLifecycle(context.Background(), f.scope, true)
			if err != nil || len(archived.Items) != 0 {
				t.Fatal("failed preparation changed visibility", archived, err)
			}
		})
	}
}

func TestVisibilityRestoreCannotOverflowCatalogAfterTransition(t *testing.T) {
	f := newVisibilityGuardFixture(t)
	f.view.Objects[0].Archived = true
	f.view.Objects[0].Title = ""
	baseline, err := visibilityCatalog(f.scope, f.view, projectVisibilityMetadata{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(baseline)
	f.view.Objects[0].Title = strings.Repeat("x", (4<<20)-len(raw)-len(`,"title":""`))
	target := f.view.Objects[0]
	applied := false
	f.store.options.Additional = &visibilityLegacyGuard{view: ProjectVisibilityTargets{SpaceID: f.view.SpaceID, ProjectID: f.view.ProjectID}, prepare: func() (PreparedProjectVisibilityRestore, error) {
		next := target
		next.Archived = false
		next.ContentRevision = "2"
		return PreparedProjectVisibilityRestore{Target: next, Apply: func() error { applied = true; return nil }}, nil
	}}
	review, err := f.store.ReviewProjectLifecycle(context.Background(), f.scope, f.target)
	if err != nil {
		t.Fatal(err)
	}
	write := datatug.ProjectLifecycleWrite{OperationID: "catalog-bound", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: f.target, Action: "restore"}}
	if _, err = f.store.ChangeProjectLifecycle(context.Background(), f.scope, write); !errors.Is(err, datatug.ErrProjectUsageIncomplete) || applied {
		t.Fatal("oversized acknowledgement applied source transition", err, applied)
	}
}

// The memory adapter coerces persisted int64 maxima through float64. Simulate
// Firestore's exact integer read to exercise the owning revision saturation guard.
type visibilitySaturatedDB struct {
	dal.DB
	object datatug.ProjectObjectRef
}

func (db visibilitySaturatedDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, visibilitySaturatedTx{ReadwriteTransaction: tx, shard: projectLifecycleShard(db.object)})
	}, options...)
}

type visibilitySaturatedTx struct {
	dal.ReadwriteTransaction
	shard byte
}

func (tx visibilitySaturatedTx) Get(ctx context.Context, r record.Record) error {
	err := tx.ReadwriteTransaction.Get(ctx, r)
	if err == nil && r.Key().Collection() == projectLifecycleCollection && strings.HasSuffix(r.Key().ID.(string), "archive-"+string(tx.shard)) {
		r.Data().(*m.DetectiveDocument).Revision = int64(^uint64(0) >> 1)
	}
	return err
}
