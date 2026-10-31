package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func readOperationalContract(ctx context.Context, db dal.DB, inventory ProjectVisibilityInventory, scope datatug.ProjectLifecycleScope, fault *watchAuthorityFault) (out ProjectVisibilityTargets, err error) {
	err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if fault != nil {
			tx = watchAuthorityFaultRead{tx, fault}
		}
		out, err = inventory.ReadProjectVisibility(ctx, tx, scope)
		return err
	})
	return
}

type operationalSessionsFunc func(context.Context, sessioncontext.Principal, string, int) (sessioncontext.Page[sessioncontext.Session], error)

func (f operationalSessionsFunc) ListSessions(ctx context.Context, principal sessioncontext.Principal, cursor string, limit int) (sessioncontext.Page[sessioncontext.Session], error) {
	return f(ctx, principal, cursor, limit)
}

func TestOperationalVisibilityNativeMountFailureAndPaginationAreFailClosed(t *testing.T) {
	f := newWorkTestFixture(t)
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}
	options := OperationalProjectVisibilityOptions{Project: f.s.project, Mounted: migrationTestMount{f.db}}
	sentinel := errors.New("native session unavailable")
	for _, mode := range []string{"repository", "reader", "service", "list", "missing-cursor", "repeated-cursor", "duplicate-id", "invalid-title", "invalid-id", "pages"} {
		t.Run(mode, func(t *testing.T) {
			repository, reader, service := operationalSessionRepository, operationalSessionReader, operationalSessionService
			t.Cleanup(func() {
				operationalSessionRepository, operationalSessionReader, operationalSessionService = repository, reader, service
			})
			switch mode {
			case "repository":
				operationalSessionRepository = func(sessioncontext.MountedDatabase, SessionOperationScope) (*sessioncontext.DALRepository, error) {
					return nil, sentinel
				}
			case "reader":
				operationalSessionReader = func(*sessioncontext.DALRepository, dal.ReadTransaction) (sessioncontext.Reader, error) {
					return nil, sentinel
				}
			case "service":
				operationalSessionService = func(sessioncontext.Repository, sessioncontext.Authorizer) (operationalSessionLister, error) {
					return nil, sentinel
				}
			default:
				operationalSessionService = func(_ sessioncontext.Repository, authorize sessioncontext.Authorizer) (operationalSessionLister, error) {
					return operationalSessionsFunc(func(ctx context.Context, principal sessioncontext.Principal, cursor string, _ int) (sessioncontext.Page[sessioncontext.Session], error) {
						if err := authorize(ctx, sessioncontext.Access{Principal: principal, Action: "list"}); err != nil {
							t.Fatal(err)
						}
						foreign := principal
						foreign.Actor = "other"
						if !errors.Is(authorize(ctx, sessioncontext.Access{Principal: foreign, Action: "list"}), sessioncontext.ErrForbidden) || !errors.Is(authorize(ctx, sessioncontext.Access{Principal: principal, Action: "execute"}), sessioncontext.ErrForbidden) {
							t.Fatal("native inventory authorizer elevated access")
						}
						if mode == "list" {
							return sessioncontext.Page[sessioncontext.Session]{}, sentinel
						}
						page := sessioncontext.Page[sessioncontext.Session]{Items: []sessioncontext.Session{{ID: "first", Title: "Retained"}}, HasMore: true, NextCursor: "next"}
						switch mode {
						case "missing-cursor":
							page.NextCursor = ""
						case "invalid-id":
							page.Items[0].ID = "bad/id"
						case "invalid-title":
							page.Items[0].Title = strings.Repeat("x", 1025)
						case "duplicate-id":
							page.Items = append(page.Items, page.Items[0])
						case "pages":
							if cursor != "" {
								page.Items[0].ID = "second"
								page.HasMore = false
							}
						}
						return page, nil
					}), nil
				}
			}
			out, err := readOperationalContract(f.ctx, f.db, NewOperationalProjectVisibilityInventory(options), scope, nil)
			if mode == "pages" {
				if err != nil || len(out.Objects) != 2 {
					t.Fatalf("valid continuation %+v %v", out, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("%s accepted partial native inventory: %+v", mode, out)
			}
			if (mode == "repository" || mode == "reader" || mode == "service" || mode == "list") && !errors.Is(err, sentinel) {
				t.Fatal("owning native error lost", err)
			}
		})
	}
}

func TestOperationalVisibilityNativeProvidersRecheckCurrentAuthority(t *testing.T) {
	f := newWorkTestFixture(t)
	scope := datatug.ProjectLifecycleScope{ActorID: "stranger", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}
	out, err := readOperationalContract(f.ctx, f.db, NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project, Work: f.s}), scope, nil)
	if err != nil || len(out.Objects) != 0 || out.SourceRevision == "" {
		t.Fatalf("unadmitted runtime actor disclosed objects %+v %v", out, err)
	}
	scope.ActorID = "actor"
	brokenWork := *f.s
	brokenWork.project = &SharedProjectService{}
	if _, err = readOperationalContract(f.ctx, f.db, NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project, Work: &brokenWork}), scope, nil); err == nil {
		t.Fatal("failed Work authority ignored")
	}
	github := scope
	github.Storage = m.GithubStoreID
	github.SpaceID = ""
	github.Project = "repo@owner@demo"
	github.Branch = "main"
	provider := ProjectVisibilityInventoryFunc(func(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
		return ProjectVisibilityTargets{SpaceID: f.space, ProjectID: f.project}, nil
	})
	if _, err = readOperationalContract(f.ctx, f.db, NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project, GitHub: provider}), github, nil); err != nil {
		t.Fatal(err)
	}
	resolved := context.WithValue(f.ctx, projectVisibilityOwnerContextKey{}, datatug.ProjectLifecycleScope{SpaceID: f.space, Project: f.project})
	if out, err = readOperationalContract(resolved, f.db, NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project}), github, nil); err != nil || out.SpaceID != f.space || out.ProjectID != f.project {
		t.Fatalf("resolved owner lost %+v %v", out, err)
	}
}

type operationalWatchesFunc func(context.Context, dal.ReadTransaction, watch.Actor) ([]watch.Definition, error)

func (f operationalWatchesFunc) ListDefinitionsInTransaction(ctx context.Context, tx dal.ReadTransaction, actor watch.Actor) ([]watch.Definition, error) {
	return f(ctx, tx, actor)
}

func TestOperationalVisibilityWatchAndIncidentProviderFailures(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	project := f.s.detective.project
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, Project: f.scope.ProjectID}
	for _, mode := range []string{"environment", "forbidden", "identity-error", "store-error", "watch-title", "incident-title"} {
		t.Run(mode, func(t *testing.T) {
			watchStore, incidentItems := operationalWatchStore, operationalIncidentItems
			t.Cleanup(func() { operationalWatchStore, operationalIncidentItems = watchStore, incidentItems })
			service := *f.s
			selected := scope
			options := OperationalProjectVisibilityOptions{Project: project, Watch: &service, Detective: f.s.detective}
			switch mode {
			case "environment":
				selected.Environment = "other"
			case "forbidden":
				service.identity = func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error) {
					return watch.RecipientAuthority{}, watch.ErrForbidden
				}
			case "identity-error":
				service.identity = func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error) {
					return watch.RecipientAuthority{}, errors.New("identity unavailable")
				}
			case "store-error":
				operationalWatchStore = func(*CloudWatchService, WatchCloudScope, func(context.Context, dal.ReadTransaction) error) (operationalWatchLister, error) {
					return nil, errors.New("owning Watch unavailable")
				}
			case "watch-title":
				operationalWatchStore = func(_ *CloudWatchService, _ WatchCloudScope, authorize func(context.Context, dal.ReadTransaction) error) (operationalWatchLister, error) {
					return operationalWatchesFunc(func(ctx context.Context, tx dal.ReadTransaction, actor watch.Actor) ([]watch.Definition, error) {
						if err := authorize(ctx, tx); err != nil {
							return nil, err
						}
						return []watch.Definition{{ID: "oversized", Title: strings.Repeat("x", 1025), Scope: actor.Scope}}, nil
					}), nil
				}
			case "incident-title":
				operationalIncidentItems = func(*HostedIncidentStore, context.Context, dal.ReadTransaction, string, string, string, string) ([]incidents.Incident, error) {
					return []incidents.Incident{{Ref: incidents.IncidentRef{StoreID: "owned", IncidentID: "oversized"}, Title: strings.Repeat("x", 1025)}}, nil
				}
			}
			_, err := readOperationalContract(ctx, watchAuthorityDB{project.db}, NewOperationalProjectVisibilityInventory(options), selected, nil)
			if mode == "environment" || mode == "forbidden" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("partial operational inventory accepted")
			}
		})
	}
}

func TestOperationalVisibilityFiltersFailClosedOnMetadataReadFailure(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	sentinel := errors.New("visibility metadata unavailable")
	base := f.s.detective.project
	project := *base
	faultDB := visibilityGuardReadDB{DB: base.db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool { return key.Collection() == projectLifecycleCollection }, err: sentinel}
	}}
	project.db = faultDB
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, Project: f.scope.ProjectID}
	selected := visibilityAttestedSessionScope(t, migrationTestMount{base.db}, SessionOperationScope{Storage: scope.Storage, Project: scope.Project, SpaceID: scope.SpaceID, ProjectID: scope.Project})
	if _, err := project.ActiveProjectSessions(ctx, scope, selected, []sessioncontext.Session{visibilityListedSession(selected, "actor", "kept")}); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if _, err := project.activeProjectIncidentViews(ctx, "actor", scope.SpaceID, scope.Project, nil); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	service := *f.s
	service.db = faultDB
	actor := watch.Actor{ID: "actor", Scope: f.scope.Scope()}
	if _, err := service.activeProjectWatchDefinitions(ctx, actor, nil); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	service.identity = func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error) {
		return watch.RecipientAuthority{}, sentinel
	}
	if _, err := service.activeProjectWatchDefinitions(ctx, actor, nil); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	project.db = base.db
	visible, err := project.ActiveProjectSessions(ctx, scope, selected, []sessioncontext.Session{visibilityListedSession(selected, "actor", "kept"), func() sessioncontext.Session {
		old := visibilityListedSession(selected, "actor", "old")
		old.State = "archived"
		return old
	}()})
	if err != nil || len(visible) != 1 || visible[0].ID != "kept" {
		t.Fatalf("session discovery %+v %v", visible, err)
	}
}

func TestOperationalVisibilityRejectsForeignCaseIdentityAndKeepsCanonicalWorkTarget(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	service := f.s.detective
	ctx := context.Background()
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, Project: f.scope.ProjectID}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: m.FirestoreStoreID, SpaceID: scope.SpaceID, OperationID: "identity-case", ActionRequest: detective.ActionRequest{Project: scope.Project, Type: "create-case", Case: &detective.Case{ID: "identity-case", Title: "Canonical case"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, linked := range []bool{false, true} {
		item := *created.Case
		if linked {
			item.WorkItemID = "canonical-work"
		} else {
			item.ID = "foreign-case"
		}
		payload, _ := json.Marshal(item)
		err = service.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, doc := m.NewDetectiveDocumentRecord(scope.SpaceID, scope.Project, m.DetectiveCasesCollection, created.Case.ID)
			if e := tx.Get(ctx, r); e != nil {
				return e
			}
			doc.Payload = payload
			return tx.Set(ctx, r)
		})
		if err != nil {
			t.Fatal(err)
		}
		out, e := readOperationalContract(ctx, service.project.db, NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: service.project, Detective: service}), scope, nil)
		if linked {
			if e != nil {
				t.Fatal(e)
			}
			for _, object := range out.Objects {
				if object.Ref.Kind == "case" {
					t.Fatalf("linked case exposed a second archive identity %+v", object)
				}
			}
		} else if e == nil {
			t.Fatal("foreign Case payload identity accepted")
		}
	}
}

func TestOperationalIncidentInventoryBoundsAndCurrentProjectionGuards(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	service := f.s.detective
	store := service.incidentStore.(*HostedIncidentStore)
	ctx := context.Background()
	var id string
	var original []byte
	err := service.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return listDetectiveDocumentsWithID(ctx, tx, f.scope.SpaceID, f.scope.ProjectID, m.DetectiveIncidentRecordsCollection, "", 10, func(key string, body []byte) error { id = key; original = append([]byte(nil), body...); return nil })
	})
	if err != nil || id == "" {
		t.Fatalf("missing owning incident %v", err)
	}
	for _, mode := range []string{"capacity", "identity", "linked", "environment"} {
		t.Run(mode, func(t *testing.T) {
			limit := hostedIncidentListMaxIncidents
			t.Cleanup(func() { hostedIncidentListMaxIncidents = limit })
			var item incidents.Incident
			if e := json.Unmarshal(original, &item); e != nil {
				t.Fatal(e)
			}
			switch mode {
			case "capacity":
				hostedIncidentListMaxIncidents = 0
			case "identity":
				item.Ref.IncidentID = "foreign"
			case "linked":
				item.WorkItemID = "canonical-work"
			case "environment":
				item.Projects[0].Environment = "other"
			}
			payload, _ := json.Marshal(item)
			if e := service.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, doc := m.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, m.DetectiveIncidentRecordsCollection, id)
				if e := tx.Get(ctx, r); e != nil {
					return e
				}
				doc.Payload = payload
				return tx.Set(ctx, r)
			}); e != nil {
				t.Fatal(e)
			}
			err := service.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				items, e := store.projectVisibilityItems(ctx, tx, "actor", f.scope.SpaceID, f.scope.ProjectID, "demo")
				if mode == "linked" || mode == "environment" {
					if e != nil || len(items) != 0 {
						t.Fatalf("foreign or canonical Work projection exposed %+v %v", items, e)
					}
					return nil
				}
				if e == nil {
					t.Fatal("invalid incident inventory accepted")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOperationalVisibilityPreservesCaseIncidentAndWatchDefinitions(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	service := f.s.detective
	project := service.project
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, Project: f.scope.ProjectID}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: m.FirestoreStoreID, SpaceID: scope.SpaceID, OperationID: "visibility-case", ActionRequest: detective.ActionRequest{Project: scope.Project, Type: "create-case", Case: &detective.Case{ID: "visibility-case", Title: "Retained case"}}})
	if err != nil || created.Case == nil {
		t.Fatalf("create case: %+v %v", created, err)
	}
	closed := *created.Case
	closed.Status, closed.ClosureReason = "closed", "Retained legacy archive"
	updated, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: m.FirestoreStoreID, SpaceID: scope.SpaceID, OperationID: "visibility-close-case", IfMatch: closed.Version, ActionRequest: detective.ActionRequest{Project: scope.Project, Type: "update-case", Case: &closed}})
	if err != nil {
		t.Fatal(err)
	}
	archived := seedLegacyArchivedCase(t, service, scope.SpaceID, scope.Project, *updated.Case)
	store := service.incidentStore.(*HostedIncidentStore)
	incidentScope := hostedIncidentScope{actor: "actor", space: scope.SpaceID, project: scope.Project, environment: "demo"}
	incident, err := store.Create(withHostedIncidentScope(ctx, "actor", scope.SpaceID, scope.Project, "demo"), incidents.CreateMutation{MutationID: "visibility-incident", StoreID: store.scopedStoreID(incidentScope), UID: "visibility-incident", Title: "Retained incident", At: service.now(), Reporter: incidents.Actor{Kind: incidents.ActorHuman, ID: "actor", Via: incidents.ActorViaWeb}, PrimaryProject: hostedIncidentProject(scope.SpaceID, scope.Project, "demo")})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := f.s.ForUser(ctx, "actor", f.scope)
	if err != nil {
		t.Fatal(err)
	}
	watchStore := handler.(*watchdaemon.Server).Store.(*watch.Store)
	actor := watch.Actor{ID: "actor", Scope: f.scope.Scope(), AccountID: "personal-1", Email: "actor@example.test", SharedEditor: true}
	definition, err := watchStore.PutDefinition(ctx, actor, f.definition, "visibility-watch", 0)
	if err != nil {
		t.Fatal(err)
	}
	inventory := NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: project, Detective: service, Watch: f.s})
	targets, err := readOperationalContract(ctx, watchAuthorityDB{project.db}, inventory, scope, nil)
	if err != nil {

		t.Fatal(err)
	}
	want := map[datatug.ProjectObjectRef]bool{{Kind: "case", ID: archived.ID}: true, {Kind: "incident", ID: store.scopedStoreID(incidentScope) + "/" + incident.Projection.Ref.IncidentID}: false, {Kind: "watch", ID: "demo/" + definition.ID}: false}
	for _, item := range targets.Objects {
		if expectedArchive, exists := want[item.Ref]; (!exists && item.Ref.Kind != "incident") || exists && expectedArchive != item.Archived || !targets.Access[item.Ref].CanManage {
			t.Fatalf("unexpected or unauthorized operational target: %+v", item)
		}
		delete(want, item.Ref)
	}
	if len(want) != 0 {
		t.Fatalf("missing operational definitions: %+v", want)
	}
	// Discovery overlays must leave the owning Watch definition available to the
	// scheduler and preserve the Case and incident records for existing links.
	watchRef := datatug.ProjectObjectRef{Kind: "watch", ID: "demo/" + definition.ID}
	incidentRef := datatug.ProjectObjectRef{Kind: "incident", ID: store.scopedStoreID(incidentScope) + "/" + incident.Projection.Ref.IncidentID}
	err = project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		state, e := readProjectLifecycleState(ctx, tx, scope, nil)
		if e != nil {
			return e
		}
		persist, e := state.prepareArchive(ctx, tx, scope, watchRef, true, projectLifecycleHash("watch"), service.now())
		if e != nil {
			return e
		}
		return persist()
	})
	if err != nil {
		t.Fatal(err)
	}
	visible, err := f.s.activeProjectWatchDefinitions(ctx, actor, []watch.Definition{definition, {ID: "kept"}})
	if err != nil || len(visible) != 1 || visible[0].ID != "kept" {
		t.Fatalf("watch discovery %+v %v", visible, err)
	}
	if _, err = watchStore.GetDefinition(ctx, actor, definition.ID); err != nil {
		t.Fatal("archive revoked owning Watch access", err)
	}
	err = project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		state, e := readProjectLifecycleState(ctx, tx, scope, nil)
		if e != nil {
			return e
		}
		persist, e := state.prepareArchive(ctx, tx, scope, incidentRef, true, projectLifecycleHash("incident"), service.now())
		if e != nil {
			return e
		}
		return persist()
	})
	if err != nil {
		t.Fatal(err)
	}
	views, err := project.activeProjectIncidentViews(ctx, "actor", scope.SpaceID, scope.Project, []incidents.IncidentView{{Ref: incidents.IncidentRef{StoreID: store.scopedStoreID(incidentScope), IncidentID: incident.Projection.Ref.IncidentID}}, {Ref: incidents.IncidentRef{StoreID: "external", IncidentID: "kept"}}, {WorkItemID: "linked-work"}})
	if err != nil || len(views) != 2 {
		t.Fatalf("incident discovery %+v %v", views, err)
	}
	// A definition read failure may never be converted to a successful partial
	// inventory. Exercise actual DAL boundaries rather than replacing inventory.
	for _, kind := range []string{"get", "query", "next"} {
		for at := 1; at <= 18; at++ {
			fault := &watchAuthorityFault{kind: kind, at: at}
			_, e := readOperationalContract(ctx, watchAuthorityDB{project.db}, inventory, scope, fault)
			if fault.triggered && e == nil {
				t.Fatalf("%s read %d published a partial inventory", kind, at)
			}
		}
	}
}

func TestOperationalVisibilityRejectsForeignSourcesAndMalformedCurrentWork(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task").Item
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}
	for _, tc := range []struct {
		name    string
		options OperationalProjectVisibilityOptions
		scope   datatug.ProjectLifecycleScope
		want    error
	}{
		{"unmounted", OperationalProjectVisibilityOptions{}, scope, datatug.ErrProjectUsageIncomplete},
		{"missing-github", OperationalProjectVisibilityOptions{Project: f.s.project}, datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.GithubStoreID, Project: "repo@owner@demo"}, datatug.ErrProjectUsageIncomplete},
		{"failed-github", OperationalProjectVisibilityOptions{Project: f.s.project, GitHub: ProjectVisibilityInventoryFunc(func(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
			return ProjectVisibilityTargets{}, errors.New("provider unavailable")
		})}, datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.GithubStoreID, Project: "repo@owner@demo"}, nil},
		{"foreign-mounted-db", OperationalProjectVisibilityOptions{Project: f.s.project, Mounted: migrationTestMount{nil}}, scope, datatug.ErrProjectUsageIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readOperationalContract(f.ctx, f.db, NewOperationalProjectVisibilityInventory(tc.options), tc.scope, nil)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
		})
	}
	for _, damage := range []string{"json", "scope", "identity", "title"} {
		t.Run(damage, func(t *testing.T) {
			copy := item
			switch damage {
			case "scope":
				copy.ProjectID = "foreign"
			case "identity":
				copy.ID = "bad/id"
			case "title":
				copy.Title = strings.Repeat("x", 1025)
			}
			payload, _ := json.Marshal(copy)
			if damage == "json" {
				payload = []byte(`{`)
			}
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, doc := m.NewDetectiveDocumentRecord(f.space, f.project, m.WorkItemsCollection, item.ID)
				if e := tx.Get(ctx, r); e != nil {
					return e
				}
				doc.Payload = payload
				return tx.Set(ctx, r)
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = readOperationalContract(f.ctx, f.db, NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project, Work: f.s}), scope, nil)
			if err == nil {
				t.Fatalf("damaged Work trusted: %v", err)
			}
		})
	}
}
