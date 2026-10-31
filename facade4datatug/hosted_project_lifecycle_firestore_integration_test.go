//go:build integration

package facade4datatug

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2firestore"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"google.golang.org/api/option"
)

// This test uses the real DAL Firestore adapter, native timestamp/byte codecs,
// transaction retries and collection-group queries. The owned emulator runner
// isolates its project and tears down both Firestore/Auth after the command.
func TestHostedProjectLifecycleFirestoreRoundtrip(t *testing.T) {
	raw, _, ctx, projectID := paidFirestore(t)
	_, _, options := paidCreateFixtureWithDB(t, raw)
	options.ContactLinks = sharedProjectQueryOwnerLinks()
	db := &hostedLifecycleFaultDB{DB: raw}
	at := sharedTestTime.Add(777 * time.Nanosecond)
	project, err := NewPaidSharedProjectService(db, &sharedCounterIDs{}, &sharedAuthority{}, func() time.Time { return at }, options)
	if err != nil {
		t.Fatal(err)
	}
	detective, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	provider := mockHostedProjectEnvironmentProvider{fn: func(_ context.Context, _ dal.ReadTransaction, space, project string) ([]HostedProjectEnvironmentBinding, error) {
		return []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: "https://source.example/ovdb", Database: "external", Collection: "Customer"}}}}, nil
	}}
	if err = detective.ConfigurePaidEnvironments(provider); err != nil {
		t.Fatal(err)
	}
	services, err := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}, Detective: detective})
	if err != nil {
		t.Fatal(err)
	}
	created, err := services.Project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID, Environment: "prod"}
	query := sharedQuerySaveRequest(created.ProjectID, "firestore-lifecycle-query")
	query.Query.ConnectionID = ""
	query.Query.Type = datatug.QueryTypeTugQL
	query.Query.StructuredBody = true
	query.Query.Text = "from: {database: external, name: Customer}\ncolumns: [{field: customer_id}]\nlimit: 20\n"
	query.Query.Federation = &datatug.QueryFederation{OVDBBaseURL: "https://source.example/ovdb", Tables: []datatug.QueryFederationTable{{Database: "external", Name: "Customer", Fields: []string{"customer_id"}}}}
	if _, err = services.Project.SaveSharedProjectQuery(ctx, "actor", created.SpaceID, query); err != nil {
		t.Fatal(err)
	}
	condition := dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: m.FirestoreStoreID, ProjectID: created.ProjectID}, Environment: "prod", OperationID: "firestore-save-board", IfNoneMatch: true}
	board := datatug.Board{ProjItemBrief: datatug.ProjItemBrief{ID: "dashboard", Title: "Dashboard"}, Rows: datatug.BoardRows{{Cards: datatug.BoardCards{{ID: "customers", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "customers"}}}}}}}}
	if _, err = services.Detective.SaveProjectBoard(ctx, "actor", created.SpaceID, dto.SaveBoardRequest{AssetWriteCondition: condition, Board: board}); err != nil {
		t.Fatal(err)
	}
	review := func(ref datatug.ProjectObjectRef) datatug.ProjectLifecycleReview {
		t.Helper()
		out, e := services.Lifecycle.ReviewProjectLifecycle(ctx, scope, ref)
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	change := func(ref datatug.ProjectObjectRef, action, op string) datatug.ProjectLifecycleAck {
		t.Helper()
		before := review(ref)
		out, e := services.Lifecycle.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: op, ExpectedRevision: before.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: action}})
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	qref, bref := datatug.ProjectObjectRef{Kind: "query", ID: "customers"}, datatug.ProjectObjectRef{Kind: "board", ID: "dashboard"}
	// Retained unrelated Demo sessions use the real native payload codec and
	// all-owner collection groups; their presence must not disable this project.
	hostedLifecycleForeignContext(t, ctx, hostedLifecycleFixture{services: services, scope: scope, db: db})
	if r := review(qref); !r.Complete || !r.CanArchive || r.CanDelete {
		t.Fatalf("native group/byte/queue join lost incoming sources: %+v", r)
	}
	change(bref, "archive", "archive-dashboard")
	if _, err = services.Detective.ReadProjectBoard(ctx, "actor", created.SpaceID, created.ProjectID, "prod", "dashboard"); err != nil {
		t.Fatal("native direct board reader lost archived definition", err)
	}
	boards, err := services.Detective.ListProjectBoards(ctx, "actor", created.SpaceID, created.ProjectID, "prod")
	if err != nil || len(boards) != 0 {
		t.Fatal("native board list ignored archive", err)
	}
	before := review(qref)
	db.fail = "receipt"
	_, err = services.Lifecycle.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "failed-query-archive", ExpectedRevision: before.Revision, Change: datatug.ProjectLifecycleChange{Object: qref, Action: "archive"}})
	if err == nil {
		t.Fatal("native receipt failure did not abort archive")
	}
	db.fail = ""
	if after := review(qref); after.Revision != before.Revision || after.Target.Archived {
		t.Fatal("native transaction leaked metadata after failed receipt", after)
	}
	ack := change(qref, "archive", "archive-query")
	if _, err = services.Project.ReadSharedProjectQuery(ctx, "actor", created.SpaceID, created.ProjectID, "~", "customers"); err != nil {
		t.Fatal("native direct query reader lost archived definition", err)
	}
	queries, err := services.Project.ListSharedProjectQueries(ctx, "actor", created.SpaceID, created.ProjectID)
	if err != nil || len(queries) != 0 {
		t.Fatal("native query list ignored archive", err)
	}
	// Reopen the real persisted database through a second independent client.
	client, err := firestore.NewClient(ctx, projectID, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	reopened := dalgo2firestore.NewDatabase("(default)", client)
	restartedProject, err := NewPaidSharedProjectService(reopened, &sharedCounterIDs{}, &sharedAuthority{}, func() time.Time { return at }, options)
	if err != nil {
		t.Fatal(err)
	}
	restartedDetective, err := NewDetectiveService(restartedProject, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = restartedDetective.ConfigurePaidEnvironments(provider); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: restartedProject, Sessions: hostedSessionTestMount{reopened}, Detective: restartedDetective})
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := restarted.Lifecycle.ReviewProjectLifecycle(ctx, scope, qref)
	if err != nil || !recovered.Complete || !recovered.Target.Archived || recovered.Revision != ack.Revision {
		t.Fatalf("native restart failed to recover exact epoch/graph: %+v %v", recovered, err)
	}
	change(qref, "restore", "restore-query")
	// Visibility archive preserves incoming-card acceptance. A stale archive
	// review may conflict, while a writer must retain the definition reference.
	before = review(qref)
	raceRequest := datatug.ProjectLifecycleWrite{OperationID: "race-archive", ExpectedRevision: before.Revision, Change: datatug.ProjectLifecycleChange{Object: qref, Action: "archive"}}
	card := datatug.Card{ID: "race-card", Title: "Race card", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "customers"}}}}
	condition.OperationID = "race-card"
	start := make(chan struct{})
	var group sync.WaitGroup
	group.Add(2)
	var archiveErr, writerErr error
	go func() {
		defer group.Done()
		<-start
		_, archiveErr = services.Lifecycle.ChangeProjectLifecycle(ctx, scope, raceRequest)
	}()
	go func() {
		defer group.Done()
		<-start
		_, writerErr = services.Detective.SaveProjectCard(ctx, "actor", created.SpaceID, dto.SaveCardRequest{AssetWriteCondition: condition, Card: card})
	}()
	close(start)
	group.Wait()
	if writerErr != nil {
		t.Fatal("visibility archive revoked native writer", writerErr)
	}
	if archiveErr != nil && !errors.Is(archiveErr, datatug.ErrProjectLifecycleConflict) {
		t.Fatal("unexpected native archive result", archiveErr)
	}
	if review(qref).CanDelete {
		t.Fatal("incoming native reference lost Delete protection")
	}
	// Identity-only lifecycle audit must survive an archived definition's Delete
	// without becoming a content-use edge or losing immutable replay receipts.
	fixture := hostedLifecycleFixture{services: services, scope: scope, db: db}
	bootstrap := hostedLifecycleBootstrap(t, fixture, "query")
	archiveBootstrap, archiveAck := hostedLifecycleWrite(t, fixture, bootstrap, "archive", "native-audit-archive")
	archivedBootstrap := review(bootstrap)
	if !archivedBootstrap.CanDelete || len(archivedBootstrap.Incoming) != 0 {
		t.Fatal("native identity audit incorrectly protected Delete", archivedBootstrap)
	}
	deleteBootstrap := datatug.ProjectLifecycleWrite{OperationID: "native-audit-delete", ExpectedRevision: archivedBootstrap.Revision, Change: datatug.ProjectLifecycleChange{Object: bootstrap, Action: "delete"}}
	db.fail = "receipt"
	if _, err = services.Lifecycle.ChangeProjectLifecycle(ctx, scope, deleteBootstrap); err == nil {
		t.Fatal("native archived Delete receipt failure did not roll back")
	}
	db.fail = ""
	if after := review(bootstrap); after.Revision != archivedBootstrap.Revision || !after.Target.Archived || !after.CanDelete {
		t.Fatal("native archived Delete leaked a tombstone or definition removal", after)
	}
	deleteAck, err := services.Lifecycle.ChangeProjectLifecycle(ctx, scope, deleteBootstrap)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := hostedLifecycleControlAndHistory(t, fixture)
	if !state.deleted[bootstrap] || state.archived[bootstrap] || state.history[bootstrap] == "" {
		t.Fatal("native Delete lost immutable audit or identity reservation")
	}
	for _, entry := range []struct {
		request datatug.ProjectLifecycleWrite
		ack     datatug.ProjectLifecycleAck
	}{{archiveBootstrap, archiveAck}, {deleteBootstrap, deleteAck}} {
		replay, replayErr := restarted.Lifecycle.ChangeProjectLifecycle(ctx, scope, entry.request)
		if replayErr != nil || replay != entry.ack {
			t.Fatal("native audit replay failed after deletion/restart", replay, replayErr)
		}
	}
	if live, readErr := restarted.Lifecycle.ListProjectLifecycle(ctx, scope, false); readErr != nil || !live.Complete || live.Revision != deleteAck.Revision {
		t.Fatal("native audit index introduced a dangling graph target", live, readErr)
	}
	// Every newly registered retained leaf must be discovered without requiring
	// an extant parent Work/Postmortem record or a visibility index.
	key := m.NewDetectiveDocumentKey(created.SpaceID, created.ProjectID, "postmortemPromotionRequests", "orphan")
	if _, err = client.Doc(key.String()).Set(ctx, map[string]any{"futureReference": "unresolved"}); err != nil {
		t.Fatal(err)
	}
	catalog, err := restarted.Lifecycle.ListProjectLifecycle(ctx, scope, false)
	if err != nil || catalog.Complete {
		t.Fatal("native orphan source did not disable lifecycle actions", err)
	}
}
