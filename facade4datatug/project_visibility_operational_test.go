package facade4datatug

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestOperationalVisibilityInventoriesCurrentWorkAndOnlyActorsPrivateSessions(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task").Item
	mounted := migrationTestMount{f.db}
	selected := SessionOperationScope{Storage: m.FirestoreStoreID, Project: f.project, SpaceID: f.space, ProjectID: f.project}
	for _, actor := range []string{"actor", "another-owner"} {
		repo, err := f.s.project.GuardedSessionRepository(mounted, selected, actor)
		if err != nil {
			t.Fatal(err)
		}
		service, err := sessioncontext.NewService(repo, func(context.Context, sessioncontext.Access) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		principal := sessioncontext.Principal{Actor: actor, DatabaseID: mounted.ID(), ProjectID: f.project}
		_, err = service.Execute(f.ctx, principal, sessioncontext.Command{OpID: "create-" + actor, Action: "createSession", SessionID: "session-" + actor, BagID: "bag-" + actor, DatabaseID: principal.DatabaseID, ProjectID: f.project, Title: actor + " private title", Scope: &sessioncontext.Scope{EnvironmentID: "demo", IdentityDomain: "source-demo"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	inventory := NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project, Work: f.s, Mounted: mounted})
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}
	var targets ProjectVisibilityTargets
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		targets, err = inventory.ReadProjectVisibility(ctx, tx, scope)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	foundWork, foundSession := false, false
	for _, object := range targets.Objects {
		switch object.Ref {
		case datatug.ProjectObjectRef{Kind: "work", ID: item.ID}:
			foundWork = true
		case datatug.ProjectObjectRef{Kind: "session", ID: visibilitySessionID(t, mounted, selected, "session-actor")}:
			foundSession = true
		default:
			t.Fatalf("membership disclosed private or projected target: %+v", object)
		}
		if !targets.Access[object.Ref].CanRead || !targets.Access[object.Ref].CanManage {
			t.Fatalf("owning capabilities lost: %+v", object)
		}
	}
	if !foundWork || !foundSession {
		t.Fatalf("missing runtime targets: %+v", targets)
	}
	// Persist only the visibility overlay. Work detail/context and native session
	// contents retain their versions and execution state.
	workRef := datatug.ProjectObjectRef{Kind: "work", ID: item.ID}
	sessionRef := datatug.ProjectObjectRef{Kind: "session", ID: visibilitySessionID(t, mounted, selected, "session-actor")}
	err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		state, err := readProjectLifecycleState(ctx, tx, scope, nil)
		if err != nil {
			return err
		}
		persist, err := state.prepareArchive(ctx, tx, scope, workRef, true, projectLifecycleHash("visibility-work"), f.s.project.now().UTC())
		if err != nil {
			return err
		}
		return persist()
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("archived work still discoverable: %+v %v", page, err)
	}
	after := f.get(item.ID).Item
	if after.Version != item.Version || after.Status != item.Status || after.Lifecycle != item.Lifecycle {
		t.Fatal("visibility changed Work lifecycle")
	}
	err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		state, err := readProjectLifecycleState(ctx, tx, scope, nil)
		if err != nil {
			return err
		}
		persist, err := state.prepareArchive(ctx, tx, scope, sessionRef, true, projectLifecycleHash("visibility-session"), f.s.project.now().UTC())
		if err != nil {
			return err
		}
		return persist()
	})
	if err != nil {
		t.Fatal(err)
	}
	selected = visibilityAttestedSessionScope(t, mounted, selected)
	visible, err := f.s.project.ActiveProjectSessions(f.ctx, scope, selected, []sessioncontext.Session{visibilityListedSession(selected, "actor", "session-actor")})
	if err != nil || len(visible) != 0 {
		t.Fatalf("archived session still discoverable: %+v %v", visible, err)
	}
}

func TestOperationalLegacyWorkAndSessionRestoreUsesOwningTransitions(t *testing.T) {
	f := newWorkTestFixture(t)
	work := f.create("case").Item
	f.seedArchivedFixture(work.ID)
	mounted := migrationTestMount{f.db}
	selected := SessionOperationScope{Storage: m.FirestoreStoreID, Project: f.project, SpaceID: f.space, ProjectID: f.project}
	repo, err := SessionNativeRepository(mounted, selected)
	if err != nil {
		t.Fatal(err)
	}
	service, err := sessioncontext.NewService(repo, func(context.Context, sessioncontext.Access) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	principal := sessioncontext.Principal{Actor: "actor", DatabaseID: mounted.ID(), ProjectID: f.project}
	receipt, err := service.Execute(f.ctx, principal, sessioncontext.Command{OpID: "create-legacy", Action: "createSession", SessionID: "legacy-session", BagID: "legacy-bag", DatabaseID: principal.DatabaseID, ProjectID: f.project, Title: "Archived private session", Scope: &sessioncontext.Scope{EnvironmentID: "demo", IdentityDomain: "source-demo"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Execute(f.ctx, principal, sessioncontext.Command{OpID: "old-archive", Action: "transitionSession", SessionID: "legacy-session", DatabaseID: principal.DatabaseID, ProjectID: f.project, ExpectedVersion: receipt.Receipt.SessionVersion, Transition: "archive"}); err != nil {
		t.Fatal(err)
	}
	before, err := service.GetSnapshot(f.ctx, principal, "legacy-session")
	if err != nil {
		t.Fatal(err)
	}
	inventory := NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project, Work: f.s, Mounted: mounted}).(ProjectVisibilityLegacyRestorer)
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}
	for _, ref := range []datatug.ProjectObjectRef{{Kind: "work", ID: work.ID}, {Kind: "session", ID: visibilitySessionID(t, mounted, selected, "legacy-session")}} {
		err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			prepared, err := inventory.PrepareProjectVisibilityRestore(ctx, tx, scope, ref)
			if err != nil {
				return err
			}
			if prepared.Target.Ref != ref || prepared.Target.Archived || prepared.Apply == nil {
				t.Fatal("invalid prepared restore")
			}
			return prepared.Apply()
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	restored := f.get(work.ID).Item
	if restored.Status != "active" || restored.Lifecycle != "active" {
		t.Fatalf("legacy Work not restored: %+v", restored)
	}
	after, err := service.GetSnapshot(f.ctx, principal, "legacy-session")
	if err != nil || after.Session.State != "stopped" || after.Session.Version != before.Session.Version+1 || after.Session.NativeFenceGeneration != before.Session.NativeFenceGeneration {
		t.Fatalf("legacy session restored incorrectly: %+v %v", after.Session, err)
	}
}
