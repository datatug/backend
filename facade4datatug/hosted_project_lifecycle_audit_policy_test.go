package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func hostedLifecycleBootstrap(t *testing.T, f hostedLifecycleFixture, kind string) datatug.ProjectObjectRef {
	t.Helper()
	ctx := context.Background()
	ref := datatug.ProjectObjectRef{Kind: kind, ID: "bootstrap"}
	value := bootstrapLifecycleDefinition(kind)
	if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		persist, err := f.services.Project.prepareDefinitionWrite(ctx, tx, f.scope, ref, value, sharedTestTime)
		if err != nil {
			return err
		}
		if kind == "query" {
			q := value.(*datatug.QueryDefWithFolderPath)
			r, stored := m.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.Project, q.FolderPath, q.ID)
			*stored = m.SharedProjectQuery{Version: 1, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, FolderPath: q.FolderPath, QueryID: q.ID, Query: *q, Revision: m.SharedProjectQueryRevision(*q), UpdatedAt: sharedTestTime}
			err = tx.Set(ctx, r)
		} else {
			store, e := assetItemsStore(tx, f.scope.SpaceID, f.scope.Project)
			if e != nil {
				return e
			}
			if kind == "board" {
				err = store.SaveBoard(ctx, value.(*datatug.Board))
			} else {
				err = store.SaveCard(ctx, value.(*datatug.Card))
			}
		}
		if err != nil {
			return err
		}
		return persist()
	}); err != nil {
		t.Fatal(err)
	}
	return ref
}
func hostedLifecycleControlAndHistory(t *testing.T, f hostedLifecycleFixture) (projectLifecycleState, []byte) {
	t.Helper()
	ctx := context.Background()
	var state projectLifecycleState
	if err := f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		state, e = readProjectLifecycleState(ctx, tx, f.scope, nil)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	return state, append([]byte(nil), state.control.stored.Payload...)
}
func hostedLifecycleWrite(t *testing.T, f hostedLifecycleFixture, ref datatug.ProjectObjectRef, action, op string) (datatug.ProjectLifecycleWrite, datatug.ProjectLifecycleAck) {
	t.Helper()
	review := f.review(t, ref)
	request := datatug.ProjectLifecycleWrite{OperationID: op, ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: action}}
	ack, err := f.services.Lifecycle.ChangeProjectLifecycle(context.Background(), f.scope, request)
	if err != nil {
		t.Fatal(err)
	}
	return request, ack
}

func TestHostedLifecycleRawRecreatedTombstoneFailsClosed(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ref := hostedLifecycleBootstrap(t, f, "query")
	ctx := context.Background()
	r, _ := m.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.Project, "~", ref.ID)
	if err := f.db.Get(ctx, r); err != nil {
		t.Fatal(err)
	}
	hostedLifecycleWrite(t, f, ref, "delete", "delete-before-raw-recreate")
	// Simulate legacy restore/storage corruption bypassing the owning admission.
	// The permanent identity reservation must detect this even after restart.
	if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	if out, err := f.services.Lifecycle.ReviewProjectLifecycle(ctx, f.scope, ref); !errors.Is(err, datatug.ErrProjectUsageIncomplete) || !reflect.DeepEqual(out, datatug.ProjectLifecycleReview{}) {
		t.Fatal("raw recreation acquired authority", out, err)
	}
}
func TestHostedLifecycleIdentityOnlyAuditPermitsArchiveDeleteAndReceiptReplay(t *testing.T) {
	for _, kind := range []string{"query", "board", "card"} {
		t.Run(kind, func(t *testing.T) {
			f := newHostedLifecycleFixture(t)
			ctx := context.Background()
			ref := hostedLifecycleBootstrap(t, f, kind)
			archive, archived := hostedLifecycleWrite(t, f, ref, "archive", "audit-only-archive")
			review := f.review(t, ref)
			if !review.Target.Archived || !review.CanDelete || !review.CanRestore || len(review.Incoming) != 0 {
				t.Fatal("identity-only audit became a use reference", review)
			}
			prior, _ := hostedLifecycleControlAndHistory(t, f)
			historyDigest := prior.history[ref]
			archiveRecord, archiveDoc := m.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, projectLifecycleReceipts, lifecycleReceiptID(f.scope.ActorID, archive.OperationID))
			if err := f.db.Get(ctx, archiveRecord); err != nil {
				t.Fatal(err)
			}
			archivePayload := append([]byte(nil), archiveDoc.Payload...)
			deletion, deleted := hostedLifecycleWrite(t, f, ref, "delete", "audit-only-delete")
			state, control := hostedLifecycleControlAndHistory(t, f)
			if !state.deleted[ref] || state.archived[ref] || state.history[ref] != historyDigest || historyDigest == "" {
				t.Fatal("deletion lost audit or identity reservation", state)
			}
			if err := f.db.Get(ctx, archiveRecord); err != nil || !reflect.DeepEqual(archiveDoc.Payload, archivePayload) {
				t.Fatal("deletion rewrote immutable archive receipt", err)
			}
			// Restart the public store over the same provider. The retained audit vertex
			// has no outgoing edge to the removed definition, so the graph remains valid.
			reopened, err := NewSharedProjectLifecycleStore(f.services.Project, f.services.Project.hostedLifecycle)
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := reopened.ListProjectLifecycle(ctx, f.scope, true)
			if err != nil || !catalog.Complete || catalog.Revision != deleted.Revision {
				t.Fatal("deleted audit damaged restarted inventory", catalog, err)
			}
			for _, entry := range []struct {
				request datatug.ProjectLifecycleWrite
				ack     datatug.ProjectLifecycleAck
			}{{archive, archived}, {deletion, deleted}} {
				ack, err := reopened.ChangeProjectLifecycle(ctx, f.scope, entry.request)
				if err != nil || ack != entry.ack {
					t.Fatal("immutable receipt replay failed after delete", ack, err)
				}
			}
			after, afterControl := hostedLifecycleControlAndHistory(t, f)
			if after.generation != state.generation || !reflect.DeepEqual(control, afterControl) {
				t.Fatal("audit replay changed generation or control")
			}
			if _, err = reopened.ReviewProjectLifecycle(ctx, f.scope, ref); !errors.Is(err, ErrSharedProjectUnauthorized) {
				t.Fatal("deleted target remained readable", err)
			}
			if err = f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				_, e := f.services.Project.prepareDefinitionWrite(ctx, tx, f.scope, ref, bootstrapLifecycleDefinition(kind), sharedTestTime)
				return e
			}); !errors.Is(err, datatug.ErrProjectObjectReferenced) {
				t.Fatal("deleted identity was reusable", err)
			}
		})
	}
}
func TestHostedLifecycleIdentityOnlyAuditPermitsRestoreAndAllReceiptReplays(t *testing.T) {
	for _, kind := range []string{"query", "board", "card"} {
		t.Run(kind, func(t *testing.T) {
			f := newHostedLifecycleFixture(t)
			ref := hostedLifecycleBootstrap(t, f, kind)
			archive, archived := hostedLifecycleWrite(t, f, ref, "archive", "restore-archive")
			restore, restored := hostedLifecycleWrite(t, f, ref, "restore", "restore-live")
			before := f.review(t, ref)
			if before.Target.Archived || !before.CanDelete || len(before.Incoming) != 0 {
				t.Fatal("restored audit became content/use", before)
			}
			for _, entry := range []struct {
				request datatug.ProjectLifecycleWrite
				ack     datatug.ProjectLifecycleAck
			}{{archive, archived}, {restore, restored}} {
				ack, err := f.services.Lifecycle.ChangeProjectLifecycle(context.Background(), f.scope, entry.request)
				if err != nil || ack != entry.ack {
					t.Fatal("archive/restore replay changed acknowledgement", ack, err)
				}
			}
			after := f.review(t, ref)
			if after.Revision != before.Revision || after.Target.Archived {
				t.Fatal("receipt replay re-applied a transition", after)
			}
		})
	}
}
func TestHostedLifecycleAuditArchiveDeleteAndRestoreRollbackEveryPhysicalWrite(t *testing.T) {
	for _, action := range []string{"delete", "restore"} {
		failures := []string{"fence", "tombstone", "receipt"}
		if action == "delete" {
			failures = append(failures, "delete")
		}
		for _, failure := range failures {
			t.Run(action+"/"+failure, func(t *testing.T) {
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
				f := hostedLifecycleFixture{services: services, db: db, scope: datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}}
				ref := hostedLifecycleBootstrap(t, f, "query")
				hostedLifecycleWrite(t, f, ref, "archive", "rollback-archive")
				before := f.review(t, ref)
				state, control := hostedLifecycleControlAndHistory(t, f)
				request := datatug.ProjectLifecycleWrite{OperationID: "rollback-next", ExpectedRevision: before.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: action}}
				db.fail = failure
				ack, err := services.Lifecycle.ChangeProjectLifecycle(ctx, f.scope, request)
				db.fail = ""
				if err == nil || ack.OperationID != "" {
					t.Fatal("fault acknowledged transition", ack, err)
				}
				after := f.review(t, ref)
				actual, actualControl := hostedLifecycleControlAndHistory(t, f)
				if after.Revision != before.Revision || !after.Target.Archived || !after.CanDelete || actual.deleted[ref] || actual.generation != state.generation || !reflect.DeepEqual(control, actualControl) {
					t.Fatal("fault leaked partial lifecycle state", after)
				}
				r, _ := m.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, projectLifecycleReceipts, lifecycleReceiptID(f.scope.ActorID, request.OperationID))
				if err = db.Get(ctx, r); !record.IsNotFound(err) {
					t.Fatal("fault retained success receipt", err)
				}
				if _, err = services.Lifecycle.ChangeProjectLifecycle(ctx, f.scope, request); err != nil {
					t.Fatal("same operation could not retry after rollback", err)
				}
			})
		}
	}
}
func TestHostedLifecycleFavoriteUseStillBlocksDeleteAfterIdentityAudit(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	ref := hostedLifecycleBootstrap(t, f, "query")
	favorite := m.Favorite{Type: ref.Kind, ID: ref.ID}
	project := m.FavoriteProject{StoreID: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project}
	writer := NewFacade(f.db, nil).WithFavoriteTargetAdmission(f.services.Project.PrepareFavoriteTarget)
	if _, err := writer.SetFavorite(ctx, "actor", project, favorite, true); err != nil {
		t.Fatal(err)
	}
	before := f.review(t, ref)
	if !before.CanArchive || before.CanDelete || len(before.Incoming) != 1 || !before.Incoming[0].Restricted {
		t.Fatal("private navigation use lost protection", before)
	}
	hostedLifecycleWrite(t, f, ref, "archive", "favorite-audit-archive")
	after := f.review(t, ref)
	if after.CanDelete || len(after.Incoming) != 1 {
		t.Fatal("audit exception suppressed actual favorite use", after)
	}
	request := datatug.ProjectLifecycleWrite{OperationID: "favorite-deny-delete", ExpectedRevision: after.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "delete"}}
	if _, err := f.services.Lifecycle.ChangeProjectLifecycle(ctx, f.scope, request); !errors.Is(err, datatug.ErrProjectObjectReferenced) {
		t.Fatal("favorite target deletion admitted", err)
	}
	if _, err := writer.SetFavorite(ctx, "actor", project, favorite, false); err != nil {
		t.Fatal(err)
	}
	if !f.review(t, ref).CanDelete {
		t.Fatal("removed favorite left a false audit blocker")
	}
	hostedLifecycleWrite(t, f, ref, "delete", "favorite-removed-delete")
}

func hostedAuditPaidDetective(t *testing.T, f hostedLifecycleFixture, executor HostedDetectiveQueryExecutor) hostedLifecycleFixture {
	t.Helper()
	service, err := NewDetectiveService(f.services.Project, executor)
	if err != nil {
		t.Fatal(err)
	}
	provider := mockHostedProjectEnvironmentProvider{fn: func(_ context.Context, _ dal.ReadTransaction, space, project string) ([]HostedProjectEnvironmentBinding, error) {
		return []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "https://source.example/ovdb", Database: "external", Collection: "Customer"}}}}, nil
	}}
	if err = service.ConfigurePaidEnvironments(provider); err != nil {
		t.Fatal(err)
	}
	f.services, err = NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: f.services.Project, Sessions: f.services.Project.hostedLifecycle.mounted, Detective: service})
	if err != nil {
		t.Fatal(err)
	}
	return f
}
func TestHostedLifecycleImmutableSavedContentRemainsDeleteBlocker(t *testing.T) {
	for _, kind := range []string{"query", "board", "card"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedAuditPaidDetective(t, newHostedLifecycleFixture(t), nil)
			ctx := context.Background()
			ref := datatug.ProjectObjectRef{Kind: kind, ID: "customers"}
			condition := dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: m.FirestoreStoreID, ProjectID: f.scope.Project}, Environment: "demo", OperationID: "saved-content", IfNoneMatch: true}
			switch kind {
			case "board":
				board := bootstrapLifecycleDefinition(kind).(*datatug.Board)
				ref.ID = board.ID
				if _, err := f.services.Detective.SaveProjectBoard(ctx, f.scope.ActorID, f.scope.SpaceID, dto.SaveBoardRequest{AssetWriteCondition: condition, Board: *board}); err != nil {
					t.Fatal(err)
				}
			case "card":
				card := bootstrapLifecycleDefinition(kind).(*datatug.Card)
				ref.ID = card.ID
				if _, err := f.services.Detective.SaveProjectCard(ctx, f.scope.ActorID, f.scope.SpaceID, dto.SaveCardRequest{AssetWriteCondition: condition, Card: *card}); err != nil {
					t.Fatal(err)
				}
			}
			initial := f.review(t, ref)
			if !initial.Complete || !initial.CanArchive || initial.CanDelete || len(initial.Incoming) == 0 {
				t.Fatal("saved content was not protected before audit", initial)
			}
			hostedLifecycleWrite(t, f, ref, "archive", "saved-content-archive")
			review := f.review(t, ref)
			if !review.Complete || review.CanDelete || len(review.Incoming) != len(initial.Incoming) {
				t.Fatal("identity audit exception dropped full saved content", review)
			}
			request := datatug.ProjectLifecycleWrite{OperationID: "saved-content-delete", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "delete"}}
			if _, err := f.services.Lifecycle.ChangeProjectLifecycle(ctx, f.scope, request); !errors.Is(err, datatug.ErrProjectObjectReferenced) {
				t.Fatal("immutable saved content did not block deletion", err)
			}
		})
	}
}
func TestHostedLifecycleRealRetainedExecutionRemainsUnknownAndCannotDelete(t *testing.T) {
	executor := &detectiveFixtureExecutor{}
	f := hostedAuditPaidDetective(t, newHostedLifecycleFixture(t), executor)
	ctx := context.Background()
	query := bootstrapLifecycleDefinition("query").(*datatug.QueryDefWithFolderPath)
	query.Type = datatug.QueryTypeTugQL
	query.StructuredBody = true
	query.Text = "from: {database: external, name: Customer}\ncolumns: [{field: customer_id}]\nlimit: 20\n"
	query.Federation = &datatug.QueryFederation{OVDBBaseURL: "https://source.example/ovdb", Tables: []datatug.QueryFederationTable{{Database: "external", Name: "Customer", Fields: []string{"customer_id"}}}}
	ref := datatug.ProjectObjectRef{Kind: "query", ID: query.ID}
	if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		persist, e := f.services.Project.prepareDefinitionWrite(ctx, tx, f.scope, ref, query, sharedTestTime)
		if e != nil {
			return e
		}
		r, value := m.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.Project, query.FolderPath, query.ID)
		*value = m.SharedProjectQuery{Version: 1, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, FolderPath: query.FolderPath, QueryID: query.ID, Query: *query, Revision: m.SharedProjectQueryRevision(*query), UpdatedAt: sharedTestTime}
		if e = tx.Set(ctx, r); e != nil {
			return e
		}
		return persist()
	}); err != nil {
		t.Fatal(err)
	}
	if before := f.review(t, ref); !before.Complete || !before.CanDelete {
		t.Fatal("reference-free execution fixture was not initially verified", before)
	}
	operation := "retained-use"
	executed, err := f.services.Detective.RunSavedQuery(ctx, f.scope.ActorID, HostedQueryRunRequest{Storage: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, Project: f.scope.Project, Environment: "demo", QueryID: query.ID, OperationID: operation})
	if err != nil || executor.calls != 1 {
		t.Fatal("owning execution writer did not complete", executor.calls, err)
	}
	r, acceptance := m.NewDetectiveQueryAcceptanceRecord(f.scope.SpaceID, f.scope.Project, f.scope.ActorID, operation)
	if err = f.db.Get(ctx, r); err != nil || len(acceptance.SavedQuery) == 0 || acceptance.Revision != executed.QueryRevision {
		t.Fatal("execution lost immutable accepted query", err)
	}
	review := f.review(t, ref)
	if review.Complete || review.CanDelete {
		t.Fatal("unsupported retained execution was certified or deletable", review)
	}
	request := datatug.ProjectLifecycleWrite{OperationID: "retained-execution-delete", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "delete"}}
	if _, err = f.services.Lifecycle.ChangeProjectLifecycle(ctx, f.scope, request); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal("retained execution unknown protection was bypassed", err)
	}
}
