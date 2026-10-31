package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"strings"
	"testing"
)

func visibilityAttestedSessionScope(t *testing.T, mounted sessioncontext.MountedDatabase, selected SessionOperationScope) SessionOperationScope {
	t.Helper()
	scope, err := SessionOperationScopeFor(mounted, selected.Storage, selected.Project, selected.SpaceID, selected.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	return scope
}
func visibilitySessionID(t *testing.T, mounted sessioncontext.MountedDatabase, selected SessionOperationScope, id string) string {
	t.Helper()
	repo, err := SessionNativeRepository(mounted, selected)
	if err != nil {
		t.Fatal(err)
	}
	qualified, err := sessioncontext.SessionLifecycleID(repo.NativeNamespace(), id)
	if err != nil {
		t.Fatal(err)
	}
	return qualified
}
func visibilityListedSession(selected SessionOperationScope, actor, id string) sessioncontext.Session {
	return sessioncontext.Session{ID: id, Owner: actor, DatabaseID: selected.DatabaseID, ProjectID: selected.ProjectID, State: "active"}
}

func TestSessionVisibilitySeparatesMountAndSourceNamespace(t *testing.T) {
	f := newWorkTestFixture(t)
	ctx := f.ctx
	scope := legacyRestoreScope(f)
	mountA := visibilitySessionMount{database: "mount-a", db: f.db}
	mountB := visibilitySessionMount{database: "mount-b", db: f.db}
	selected := SessionOperationScope{Storage: scope.Storage, Project: scope.Project, SpaceID: f.space, ProjectID: f.project}
	a := visibilityAttestedSessionScope(t, mountA, selected)
	b := visibilityAttestedSessionScope(t, mountB, selected)
	githubScope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.GithubStoreID, Project: "repo@owner@demo", Branch: "work"}
	g := visibilityAttestedSessionScope(t, mountA, SessionOperationScope{Storage: githubScope.Storage, Project: githubScope.Project, SpaceID: f.space, ProjectID: f.project})
	idA := visibilitySessionID(t, mountA, a, "same-session")
	idB := visibilitySessionID(t, mountB, b, "same-session")
	idG := visibilitySessionID(t, mountA, g, "same-session")
	if idA == idB || idA == idG || idB == idG {
		t.Fatal("native session identities collided")
	}
	err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		state, err := readProjectLifecycleState(ctx, tx, scope, nil)
		if err != nil {
			return err
		}
		persist, err := state.prepareArchive(ctx, tx, scope, datatug.ProjectObjectRef{Kind: "session", ID: idA}, true, projectLifecycleHash("session-visibility"), sharedTestTime)
		if err != nil {
			return err
		}
		return persist()
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		source   datatug.ProjectLifecycleScope
		selected SessionOperationScope
		want     int
	}{{scope, a, 0}, {scope, b, 1}, {githubScope, g, 1}} {
		visible, err := f.s.project.ActiveProjectSessions(ctx, tc.source, tc.selected, []sessioncontext.Session{visibilityListedSession(tc.selected, "actor", "same-session")})
		if err != nil || len(visible) != tc.want {
			t.Fatal("archive crossed native namespace", tc, visible, err)
		}
	}
}
func TestSessionVisibilityRejectsUnattestedOrForeignNamespace(t *testing.T) {
	f := newWorkTestFixture(t)
	scope := legacyRestoreScope(f)
	selected := visibilityAttestedSessionScope(t, migrationTestMount{f.db}, SessionOperationScope{Storage: scope.Storage, Project: scope.Project, SpaceID: f.space, ProjectID: f.project})
	for _, mode := range []string{"missing namespace", "missing database", "foreign namespace", "foreign space", "foreign project", "foreign storage", "foreign owner", "foreign session database", "foreign session project", "unsafe record"} {
		t.Run(mode, func(t *testing.T) {
			chosen := selected
			item := visibilityListedSession(chosen, "actor", "session")
			switch mode {
			case "missing namespace":
				chosen.NamespaceID = ""
			case "missing database":
				chosen.DatabaseID = ""
			case "foreign namespace":
				chosen.NamespaceID = strings.Repeat("a", 64)
			case "foreign space":
				chosen.SpaceID = "foreign"
			case "foreign project":
				chosen.Project = "foreign"
			case "foreign storage":
				chosen.Storage = m.GithubStoreID
			case "foreign owner":
				item.Owner = "foreign"
			case "foreign session database":
				item.DatabaseID = "foreign"
			case "foreign session project":
				item.ProjectID = "foreign"
			case "unsafe record":
				item.ID = "bad/id"
			}
			if result, err := f.s.project.ActiveProjectSessions(f.ctx, scope, chosen, []sessioncontext.Session{item}); err == nil || len(result) != 0 {
				t.Fatal("unattested namespace projected", result, err)
			}
		})
	}
}
func TestLegacySessionRestoreRejectsUnqualifiedAndForeignLifecycleIDs(t *testing.T) {
	f := newWorkTestFixture(t)
	repo, session := legacyArchivedSession(t, f)
	scope := legacyRestoreScope(f)
	proper, err := sessioncontext.SessionLifecycleID(repo.NativeNamespace(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	inventory := &operationalProjectVisibilityInventory{options: OperationalProjectVisibilityOptions{Project: f.s.project, Mounted: migrationTestMount{f.db}}}
	for _, id := range []string{session.ID, strings.Repeat("a", 64) + "/" + session.ID, proper + "/extra", repo.NativeNamespace().NamespaceID + "/../escape"} {
		targets := legacyRestoreTargets(f.space, f.project, "session", id)
		err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			_, err := inventory.prepareProjectVisibilityRestore(ctx, tx, scope, targets, targets.Objects[0].Ref)
			return err
		})
		if !errors.Is(err, sessioncontext.ErrForbidden) {
			t.Fatal("foreign lifecycle ID accepted", id, err)
		}
	}
}

func TestGitHubSessionInventoryRequiresCurrentSourceProofWithoutRuntimeElevation(t *testing.T) {
	db, service, access := githubVisibilityAccessFixture(t)
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.GithubStoreID, Project: "repo@owner@datatug", Branch: "work"}
	targets := ProjectVisibilityTargets{SpaceID: access.SpaceID, ProjectID: access.SharedProjectID}
	owned := visibilityScope(scope, targets)
	for _, mode := range []string{"missing source", "source failure", "foreign binding"} {
		t.Run(mode, func(t *testing.T) {
			options := OperationalProjectVisibilityOptions{Project: service, Mounted: migrationTestMount{db}}
			if mode != "missing source" {
				options.GitHub = ProjectVisibilityInventoryFunc(func(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
					if mode == "source failure" {
						return ProjectVisibilityTargets{}, errors.New("source grant revoked")
					}
					return ProjectVisibilityTargets{SpaceID: "foreign", ProjectID: access.SharedProjectID}, nil
				})
			}
			inventory := NewOperationalProjectVisibilityInventory(options)
			err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				ctx = context.WithValue(ctx, projectVisibilityOwnerContextKey{}, owned)
				out, err := inventory.ReadProjectVisibility(ctx, tx, scope)
				if err == nil || len(out.Objects) != 0 {
					t.Fatal("source hint granted private inventory", out, err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
