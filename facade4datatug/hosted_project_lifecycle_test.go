package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

type hostedLifecycleFixture struct {
	services HostedProjectLifecycleServices
	scope    datatug.ProjectLifecycleScope
	db       dal.DB
}

type hostedLifecycleTestDB struct{ dal.DB }

func (hostedLifecycleTestDB) Adapter() dal.Adapter {
	return dal.NewAdapter("firestore", "hosted-lifecycle-contract")
}
func newHostedLifecycleProject(t *testing.T) (dal.DB, *SharedProjectService) {
	db, project := sharedProjectQueryServiceFixture(t)
	wrapped := hostedLifecycleTestDB{db}
	project.db = wrapped
	return wrapped, project
}
func newHostedLifecycleFixture(t *testing.T) hostedLifecycleFixture {
	t.Helper()
	db, project := newHostedLifecycleProject(t)
	services, err := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}})
	if err != nil {
		t.Fatal(err)
	}
	if project.hostedLifecycle != nil || project == services.Project {
		t.Fatal("startup constructor mutated existing service")
	}
	created, err := services.Project.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	request := sharedQuerySaveRequest(created.ProjectID, "hosted-query")
	request.Query.ConnectionID = ""
	if _, err = services.Project.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil {
		t.Fatal(err)
	}
	return hostedLifecycleFixture{services: services, scope: datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID, Environment: "demo"}, db: db}
}
func (f hostedLifecycleFixture) review(t *testing.T, ref datatug.ProjectObjectRef) datatug.ProjectLifecycleReview {
	t.Helper()
	out, err := f.services.Lifecycle.ReviewProjectLifecycle(context.Background(), f.scope, ref)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func (f hostedLifecycleFixture) change(t *testing.T, ref datatug.ProjectObjectRef, action, operation string) {
	t.Helper()
	review := f.review(t, ref)
	_, err := f.services.Lifecycle.ChangeProjectLifecycle(context.Background(), f.scope, datatug.ProjectLifecycleWrite{OperationID: operation, ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: action}})
	if err != nil {
		t.Fatal(err)
	}
}
func TestHostedLifecycleRealProviderBirthArchiveRestoreAndRetainedSave(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	query := datatug.ProjectObjectRef{Kind: "query", ID: "customers"}
	catalog, err := f.services.Lifecycle.ListProjectLifecycle(ctx, f.scope, false)
	if err != nil || !catalog.Complete || len(catalog.Items) != 1 {
		t.Fatalf("real composed provider: %+v %v", catalog, err)
	}
	review := f.review(t, query)
	if !review.CanArchive || review.CanDelete || len(review.Incoming) != 2 || !review.Incoming[0].Historical || !review.Incoming[1].Historical {
		t.Fatalf("retained save projection: %+v", review)
	}
	f.change(t, query, "archive", "archive")
	if _, err = f.services.Project.ReadSharedProjectQuery(ctx, "actor", f.scope.SpaceID, f.scope.Project, "~", "customers"); err != nil {
		t.Fatal("direct read lost archived definition", err)
	}
	listed, err := f.services.Project.ListSharedProjectQueries(ctx, "actor", f.scope.SpaceID, f.scope.Project)
	if err != nil || len(listed) != 0 {
		t.Fatal("ordinary list retained archived query", err)
	}
	r, stored := m.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.Project, "~", "customers")
	if err = f.db.Get(ctx, r); err != nil || stored.Validate() != nil {
		t.Fatal("archive lost definition", err)
	}
	f.change(t, query, "restore", "restore")
	if _, err = f.services.Project.ReadSharedProjectQuery(ctx, "actor", f.scope.SpaceID, f.scope.Project, "~", "customers"); err != nil {
		t.Fatal("restore did not restore ordinary read", err)
	}
	if f.review(t, query).CanDelete {
		t.Fatal("retained content/audit became deletable")
	}
}
func TestHostedLifecycleActualAssetStorageActiveAndArchivedEdges(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	query := datatug.ProjectObjectRef{Kind: "query", ID: "customers"}
	card := datatug.Card{ID: "card", Title: "Card", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "customers"}}}}
	board := datatug.Board{ProjItemBrief: datatug.ProjItemBrief{ID: "board", Title: "Board"}, Rows: datatug.BoardRows{{Cards: datatug.BoardCards{{ID: "card-ref", Ref: &datatug.BoardCardRef{CardID: "card"}}}}}}
	// These are the owning DAL asset store and definition-admission boundary,
	// not an inventory double or synthetic ProjectUsageSnapshot. API source
	// authority is independently covered by the existing shared asset tests.
	for _, entry := range []struct {
		ref   datatug.ProjectObjectRef
		value any
		save  func(*dalgostore.ProjectStore) error
	}{
		{datatug.ProjectObjectRef{Kind: "card", ID: "card"}, &card, func(s *dalgostore.ProjectStore) error { return s.SaveCard(ctx, &card) }},
		{datatug.ProjectObjectRef{Kind: "board", ID: "board"}, &board, func(s *dalgostore.ProjectStore) error { return s.SaveBoard(ctx, &board) }},
	} {
		err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			store, err := assetItemsStore(tx, f.scope.SpaceID, f.scope.Project)
			if err != nil {
				return err
			}
			persist, err := prepareProjectDefinitionWrite(ctx, tx, f.scope, entry.ref, entry.value, sharedTestTime)
			if err != nil {
				return err
			}
			if err = entry.save(store); err != nil {
				return err
			}
			return persist()
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := f.services.Lifecycle.ListProjectLifecycle(ctx, f.scope, false)
	if err != nil || !catalog.Complete || len(catalog.Items) != 3 {
		t.Fatalf("asset graph: %+v %v", catalog, err)
	}
	if !f.review(t, query).CanArchive || !f.review(t, datatug.ProjectObjectRef{Kind: "card", ID: "card"}).CanArchive || f.review(t, query).CanDelete {
		t.Fatal("visibility archive or Delete reference protection lost")
	}
	f.change(t, datatug.ProjectObjectRef{Kind: "board", ID: "board"}, "archive", "archive-board")
	f.change(t, datatug.ProjectObjectRef{Kind: "card", ID: "card"}, "archive", "archive-card")
	if !f.review(t, query).CanArchive || f.review(t, query).CanDelete {
		t.Fatal("archived reference activity or retention was lost")
	}
	f.change(t, query, "archive", "archive-query")
	if !f.review(t, datatug.ProjectObjectRef{Kind: "card", ID: "card"}).CanRestore {
		t.Fatal("visibility restore blocked by archived dependency")
	}
}
func TestHostedLifecycleLegacyUnknownFamiliesAndUnprojectedDowngrade(t *testing.T) {
	t.Run("legacy cannot be activated", func(t *testing.T) {
		db, project := newHostedLifecycleProject(t)
		ctx := context.Background()
		created, err := project.Create(ctx, sharedCommand())
		if err != nil {
			t.Fatal(err)
		}
		services, err := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}})
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := services.Lifecycle.ListProjectLifecycle(ctx, datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}, false)
		if err != nil || catalog.Complete {
			t.Fatal("legacy project gained certificate", err)
		}
	})
	t.Run("unknown mutation permanently downgrades", func(t *testing.T) {
		f := newHostedLifecycleFixture(t)
		ctx := context.Background()
		err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			persist, err := prepareUnprojectedProjectWrite(ctx, tx, f.scope, sharedTestTime)
			if err != nil {
				return err
			}
			return persist()
		})
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := f.services.Lifecycle.ListProjectLifecycle(ctx, f.scope, false)
		if err != nil || catalog.Complete {
			t.Fatal("unknown writer left certificate", err)
		}
	})
	t.Run("orphan unsupported leaf disables", func(t *testing.T) {
		f := newHostedLifecycleFixture(t)
		ctx := context.Background()
		parent, _ := m.NewSharedProjectRecord(f.scope.SpaceID, f.scope.Project)
		orphan := record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(parent.Key(), "shippingSources", "absent"), "shippingRevisions", "1")
		raw := map[string]any{"future": "retained dependency"}
		if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, record.NewRecordWithData(orphan, &raw))
		}); err != nil {
			t.Fatal(err)
		}
		catalog, err := f.services.Lifecycle.ListProjectLifecycle(ctx, f.scope, false)
		if err != nil || catalog.Complete {
			t.Fatal("orphan leaf was invisible", err)
		}
	})
	t.Run("archive preserves unknown writer and downgrades Delete proof", func(t *testing.T) {
		f := newHostedLifecycleFixture(t)
		ctx := context.Background()
		f.change(t, datatug.ProjectObjectRef{Kind: "query", ID: "customers"}, "archive", "archive")
		err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			persist, err := prepareUnprojectedProjectWrite(ctx, tx, f.scope, sharedTestTime)
			if err != nil {
				return err
			}
			return persist()
		})
		if err != nil {
			t.Fatal("archive revoked unknown writer", err)
		}
		if review := f.review(t, datatug.ProjectObjectRef{Kind: "query", ID: "customers"}); review.Complete || review.CanDelete || !review.Target.Archived {
			t.Fatal("unknown writer retained Delete proof or lost archive", review)
		}
	})
}

func TestHostedLifecyclePaidQueryBoardCardRealServiceComposition(t *testing.T) {
	ctx := context.Background()
	db, project := newHostedLifecycleProject(t)
	detective, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	sources := []HostedProjectSourceBinding{{Origin: "https://source.example/ovdb", Database: "external", Collection: "Customer"}}
	provider := mockHostedProjectEnvironmentProvider{fn: func(_ context.Context, _ dal.ReadTransaction, space, project string) ([]HostedProjectEnvironmentBinding, error) {
		return []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "training", Sources: append([]HostedProjectSourceBinding(nil), sources...)}}, nil
	}}
	if err = detective.ConfigurePaidEnvironments(provider); err != nil {
		t.Fatal(err)
	}
	services, err := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}, Detective: detective})
	if err != nil {
		t.Fatal(err)
	}
	if services.Detective == detective || detective.project != project || services.Detective.project != services.Project {
		t.Fatal("owning service copy was not composed immutably")
	}
	created, err := services.Project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID, Environment: "training"}
	f := hostedLifecycleFixture{services: services, scope: scope, db: db}
	q := sharedQuerySaveRequest(created.ProjectID, "paid-query")
	q.Query.ConnectionID = ""
	q.Query.Type = datatug.QueryTypeTugQL
	q.Query.StructuredBody = true
	q.Query.Text = "from: {database: external, name: Customer}\ncolumns: [{field: CustomerId}]\nlimit: 20\n"
	q.Query.Federation = &datatug.QueryFederation{OVDBBaseURL: sources[0].Origin, Tables: []datatug.QueryFederationTable{{Name: "Customer", Database: "external", Fields: []string{"CustomerId"}}}}
	saved, err := services.Project.SaveSharedProjectQuery(ctx, "actor", created.SpaceID, q)
	if err != nil {
		t.Fatal(err)
	}
	condition := dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: m.FirestoreStoreID, ProjectID: created.ProjectID}, Environment: "training", IfNoneMatch: true}
	board := datatug.Board{ProjItemBrief: datatug.ProjItemBrief{ID: "dashboard", Title: "Dashboard"}, Rows: datatug.BoardRows{{Cards: datatug.BoardCards{{ID: "customer-widget", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "customers"}}}}}}}}
	condition.OperationID = "save-dashboard"
	if _, err = services.Detective.SaveProjectBoard(ctx, "actor", created.SpaceID, dto.SaveBoardRequest{AssetWriteCondition: condition, Board: board}); err != nil {
		t.Fatal(err)
	}
	condition.OperationID = "save-card"
	card := datatug.Card{ID: "card", Title: "Card", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "customers"}}}}
	if _, err = services.Detective.SaveProjectCard(ctx, "actor", created.SpaceID, dto.SaveCardRequest{AssetWriteCondition: condition, Card: card}); err != nil {
		t.Fatal(err)
	}
	catalog, err := services.Lifecycle.ListProjectLifecycle(ctx, scope, false)
	if err != nil || !catalog.Complete || len(catalog.Items) != 3 {
		t.Fatalf("real paid source composition: %+v %v", catalog, err)
	}
	query := datatug.ProjectObjectRef{Kind: "query", ID: "customers"}
	review := f.review(t, query)
	if !review.CanArchive || review.CanDelete {
		t.Fatal("dashboard/card reference visibility or Delete protection lost")
	}
	_, err = services.Lifecycle.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "referenced-query-archive", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: query, Action: "archive"}})
	if err != nil {
		t.Fatal("reference blocked non-destructive archive", err)
	}
	f.change(t, datatug.ProjectObjectRef{Kind: "board", ID: "dashboard"}, "archive", "archive-dashboard")
	f.change(t, datatug.ProjectObjectRef{Kind: "card", ID: "card"}, "archive", "archive-card")
	if _, err = services.Detective.ReadProjectBoard(ctx, "actor", created.SpaceID, created.ProjectID, "training", "dashboard"); err != nil {
		t.Fatal("board direct read lost archived definition", err)
	}
	if _, err = services.Detective.ReadProjectCard(ctx, "actor", created.SpaceID, created.ProjectID, "training", "card"); err != nil {
		t.Fatal("card direct read lost archived definition", err)
	}
	boards, err := services.Detective.ListProjectBoards(ctx, "actor", created.SpaceID, created.ProjectID, "training")
	if err != nil || len(boards) != 0 {
		t.Fatal("board list ignored archive", err)
	}
	cards, err := services.Detective.ListProjectCards(ctx, "actor", created.SpaceID, created.ProjectID, "training")
	if err != nil || len(cards) != 0 {
		t.Fatal("card list ignored archive", err)
	}
	// A supported edit preserves coverage even with unrelated archives. Both old
	// and new immutable query-save bodies must resolve their own source contracts.
	sources = append(sources, HostedProjectSourceBinding{Origin: sources[0].Origin, Database: "replacement", Collection: "Customer"})
	q.IfNoneMatch, q.IfMatch = false, saved.Revision
	q.OperationID = "replace-query-source"
	q.Query.Federation.Tables[0].Database = "replacement"
	q.Query.Text = "from: {database: replacement, name: Customer}\ncolumns: [{field: CustomerId}]\nlimit: 20\n"
	if _, err = services.Project.SaveSharedProjectQuery(ctx, "actor", created.SpaceID, q); err != nil {
		t.Fatal(err)
	}
	if !f.review(t, query).CanRestore {
		t.Fatal("archived assets should preserve query restore")
	}
	sources = sources[1:]
	catalog, err = services.Lifecycle.ListProjectLifecycle(ctx, scope, false)
	if err != nil || catalog.Complete {
		t.Fatal("current replacement hid unmatched retained federation", err)
	}
}

func TestHostedLifecycleTypedDeleteTombstoneReplayAndRecreationFence(t *testing.T) {
	for _, kind := range []string{"query", "board", "card"} {
		t.Run(kind, func(t *testing.T) {
			f := newHostedLifecycleFixture(t)
			ctx := context.Background()
			ref := datatug.ProjectObjectRef{Kind: kind, ID: "bootstrap"}
			// Initial owning bootstrap content carries no saved response/history. Ordinary
			// Save APIs retain immutable content and consequently are not deletion-eligible.
			err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				persist, err := f.services.Project.prepareDefinitionWrite(ctx, tx, f.scope, ref, bootstrapLifecycleDefinition(kind), sharedTestTime)
				if err != nil {
					return err
				}
				switch kind {
				case "query":
					q := bootstrapLifecycleDefinition(kind).(*datatug.QueryDefWithFolderPath)
					r, value := m.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.Project, q.FolderPath, q.ID)
					*value = m.SharedProjectQuery{Version: 1, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, FolderPath: q.FolderPath, QueryID: q.ID, Query: *q, Revision: m.SharedProjectQueryRevision(*q), UpdatedAt: sharedTestTime}
					if err = tx.Set(ctx, r); err != nil {
						return err
					}
				case "board", "card":
					store, err := assetItemsStore(tx, f.scope.SpaceID, f.scope.Project)
					if err != nil {
						return err
					}
					if kind == "board" {
						err = store.SaveBoard(ctx, bootstrapLifecycleDefinition(kind).(*datatug.Board))
					} else {
						err = store.SaveCard(ctx, bootstrapLifecycleDefinition(kind).(*datatug.Card))
					}
					if err != nil {
						return err
					}
				}
				return persist()
			})
			if err != nil {
				t.Fatal(err)
			}
			review := f.review(t, ref)
			if !review.Complete || !review.CanDelete {
				t.Fatalf("unreferenced typed target not deletable: %+v", review)
			}
			request := datatug.ProjectLifecycleWrite{OperationID: "delete-bootstrap", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "delete"}}
			ack, err := f.services.Lifecycle.ChangeProjectLifecycle(ctx, f.scope, request)
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := f.services.Lifecycle.ListProjectLifecycle(ctx, f.scope, false)
			if err != nil || !catalog.Complete || len(catalog.Items) != 1 {
				t.Fatalf("delete damaged other content or certificate: %+v %v", catalog, err)
			}
			replay, err := f.services.Lifecycle.ChangeProjectLifecycle(ctx, f.scope, request)
			if err != nil || replay != ack {
				t.Fatalf("delete response loss recovery: %+v %v", replay, err)
			}
			err = f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				_, err := f.services.Project.prepareDefinitionWrite(ctx, tx, f.scope, ref, bootstrapLifecycleDefinition(kind), sharedTestTime)
				return err
			})
			if !errors.Is(err, datatug.ErrProjectObjectReferenced) {
				t.Fatal("tombstoned ID could be recreated", err)
			}
			err = f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				_, err := prepareUnprojectedProjectWrite(ctx, tx, f.scope, sharedTestTime)
				return err
			})
			if !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
				t.Fatal("unknown reference writer ignored deleted identity", err)
			}
			// A stale typed incoming writer may not reserve the deleted identity.
			err = f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				_, err := PrepareProjectReferenceWrite(ctx, tx, f.scope, datatug.ProjectObjectRef{Kind: "board", ID: "future"}, []datatug.ProjectObjectRef{ref}, sharedTestTime)
				return err
			})
			if !errors.Is(err, datatug.ErrProjectObjectReferenced) {
				t.Fatal("deleted target admitted a new reference", err)
			}
		})
	}
}
func bootstrapLifecycleDefinition(kind string) any {
	switch kind {
	case "query":
		return &datatug.QueryDefWithFolderPath{FolderPath: "~", QueryDef: datatug.QueryDef{CreatedAt: sharedTestTime.Format(time.RFC3339Nano), ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "bootstrap", Title: "Bootstrap"}}, Type: datatug.QueryTypeSQL, Text: "SELECT 1"}}
	case "board":
		return &datatug.Board{ProjItemBrief: datatug.ProjItemBrief{ID: "bootstrap", Title: "Bootstrap"}, Rows: datatug.BoardRows{}}
	case "card":
		return &datatug.Card{ID: "bootstrap", Title: "Bootstrap", Widget: &datatug.BoardWidget{Name: "text", Data: &datatug.TextWidgetDef{Markdown: "Text"}}}
	}
	return nil
}

func TestHostedLifecycleBirthPrecisionAndUnknownReverseNamespace(t *testing.T) {
	t.Run("native Firestore creation precision", func(t *testing.T) {
		db, project := newHostedLifecycleProject(t)
		project.now = func() time.Time { return sharedTestTime.Add(777 * time.Nanosecond) }
		services, err := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}})
		if err != nil {
			t.Fatal(err)
		}
		created, err := services.Project.Create(context.Background(), sharedCommand())
		if err != nil {
			t.Fatal(err)
		}
		scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}
		catalog, err := services.Lifecycle.ListProjectLifecycle(context.Background(), scope, false)
		if err != nil || !catalog.Complete {
			t.Fatal("birth timestamp precision invalidated atomic epoch", err)
		}
	})
	t.Run("unregistered reverse target namespace", func(t *testing.T) {
		f := newHostedLifecycleFixture(t)
		ctx := context.Background()
		// The native dispatch target cannot be inferred from this operational parent.
		// It can target this project; even an orphan leaf must prevent certification.
		parent := record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "another-space"), "ext", "datatug"), "sessionProjects", "unregistered-namespace")
		raw := map[string]any{"future": "unknown reverse target"}
		if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, record.NewRecordWithData(record.NewKeyWithParentAndID(parent, sessioncontext.Sessions, "orphan"), &raw))
		}); err != nil {
			t.Fatal(err)
		}
		catalog, err := f.services.Lifecycle.ListProjectLifecycle(ctx, f.scope, false)
		if !errors.Is(err, datatug.ErrProjectUsageIncomplete) || catalog.Complete {
			t.Fatal("operational namespace guessed from reviewed project", err)
		}
	})
	t.Run("local adapter cannot certify hosted coverage", func(t *testing.T) {
		db, project := sharedProjectQueryServiceFixture(t)
		if _, err := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
			t.Fatal("non-Firestore adapter acquired hosted coverage", err)
		}
	})
}

type hostedLifecycleOpaqueIncidentStore struct{ incidents.APIStore }

func TestHostedLifecycleStartupCopiesNestedOwningServices(t *testing.T) {
	db, project := newHostedLifecycleProject(t)
	detective, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	incident, err := NewHostedIncidentStore(project, "owned-incidents")
	if err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigureIncidents(incident, "owned-incidents"); err != nil {
		t.Fatal(err)
	}
	sessions, err := NewHostedSessionDetectiveService(HostedSessionDetectiveOptions{Mounted: hostedSessionTestMount{db}, Detective: detective, Enabled: true, ActiveAccount: func(context.Context, string) error { return nil }, AuthorizeContent: func(context.Context, string, SessionOperationScope, *sessioncontext.Scope) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigureShippingSessionContext(sessions); err != nil {
		t.Fatal(err)
	}
	services, err := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}, Detective: detective})
	if err != nil {
		t.Fatal(err)
	}
	copied := services.Detective.incidentStore.(*HostedIncidentStore)
	if copied == incident || copied.project != services.Project || copied.service != services.Detective || incident.project != project || incident.service != detective {
		t.Fatal("nested Incident writer retained old owner or original was mutated")
	}
	if services.Detective.shippingSessions == sessions || services.Detective.shippingSessions.options.Detective != services.Detective || sessions.options.Detective != detective {
		t.Fatal("nested session bridge retained old owner or original was mutated")
	}
	if !services.Project.hostedLifecycle.sourcesBound() {
		t.Fatal("known exact owning closure was refused")
	}
	unknown := *detective
	unknown.incidentStore = hostedLifecycleOpaqueIncidentStore{}
	if _, err = NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}, Detective: &unknown}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal("opaque incident history provider acquired certificate", err)
	}
	incident.project = new(SharedProjectService)
	if _, err = NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}, Detective: detective}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal("mismatched nested owner acquired certificate", err)
	}
}
func TestHostedLifecycleExistingCoordinatorDescriptorRemainsUnknown(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	r, _ := m.NewSharedProjectRecord(f.scope.SpaceID, f.scope.Project)
	err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		raw := map[string]any{}
		stored := record.NewRecordWithData(r.Key(), &raw)
		if err := tx.Get(ctx, stored); err != nil {
			return err
		}
		raw["coordination"] = map[string]any{"endpoint": "https://independent.example", "namespace": "unknown"}
		return tx.Set(ctx, stored)
	})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := f.services.Lifecycle.ListProjectLifecycle(ctx, f.scope, false)
	if err != nil || catalog.Complete {
		t.Fatal("independent coordinator descriptor was ignored", err)
	}
}
