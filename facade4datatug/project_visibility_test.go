package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestCloudVisibilityArchivesKnownTargetsWithoutReferenceCompleteness(t *testing.T) {
	db, project, _ := cloudProjectServiceFixture(t)
	command := cloudCommand()
	files := demoCloneFilesFixture(t)
	command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
	ref, err := project.CreateCloudProject(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: project})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}
	active, err := store.ListProjectLifecycle(ctx, scope, false)
	if err != nil {
		t.Fatal(err)
	}
	if active.Complete || !active.ArchiveSupported || len(active.Items) < 70 {
		t.Fatalf("catalog=%+v", active)
	}
	var query datatug.ProjectObjectRef
	for _, item := range active.Items {
		if item.Ref.Kind == "query" {
			query = item.Ref
			break
		}
	}
	if query.ID == "" {
		t.Fatal("no imported query")
	}
	review, err := store.ReviewProjectLifecycle(ctx, scope, query)
	if err != nil || !review.CanArchive || review.CanDelete {
		t.Fatalf("review=%+v err=%v", review, err)
	}
	request := datatug.ProjectLifecycleWrite{OperationID: "archive-demo-query", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: query, Action: "archive"}}
	ack, err := store.ChangeProjectLifecycle(ctx, scope, request)
	if err != nil {
		t.Fatal(err)
	}
	// A fresh facade reconstructs the metadata overlay and persisted receipt.
	reloaded, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: project})
	replay, err := reloaded.ChangeProjectLifecycle(ctx, scope, request)
	if err != nil || replay != ack {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	archived, err := reloaded.ListProjectLifecycle(ctx, scope, true)
	if err != nil || len(archived.Items) != 1 || archived.Items[0].Ref != query {
		t.Fatalf("archived=%+v err=%v", archived, err)
	}
	folder, id := "~", query.ID
	for i := len(query.ID) - 1; i >= 0; i-- {
		if query.ID[i] == '/' {
			folder, id = query.ID[:i], query.ID[i+1:]
			break
		}
	}
	if _, err = project.ReadSharedProjectQuery(ctx, "actor", ref.SpaceID, ref.ProjectID, folder, id); err != nil {
		t.Fatalf("archive revoked direct query read: %v", err)
	}
	queries, err := project.ListSharedProjectQueries(ctx, "actor", ref.SpaceID, ref.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range queries {
		if hostedQueryObject(q.FolderPath, q.ID) == query {
			t.Fatal("archive remained in active query list")
		}
	}
	// Archived definitions may still be used by reference-bearing execution writes.
	err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		persist, err := PrepareProjectReferenceWrite(ctx, tx, scope, datatug.ProjectObjectRef{Kind: "run", ID: "retained-execution"}, []datatug.ProjectObjectRef{query}, project.now().UTC())
		if err != nil {
			return err
		}
		return persist()
	})
	if err != nil {
		t.Fatalf("archive revoked reference execution: %v", err)
	}
	review, err = reloaded.ReviewProjectLifecycle(ctx, scope, query)
	if err != nil || !review.CanRestore || review.CanDelete {
		t.Fatalf("restore review=%+v err=%v", review, err)
	}
	if _, err = reloaded.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "restore-demo-query", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: query, Action: "restore"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = reloaded.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "delete-unproved", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: query, Action: "delete"}}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatalf("delete admitted without graph: %v", err)
	}
}

func TestVisibilityBindsActorBranchAndOperationPayload(t *testing.T) {
	_, project, _ := cloudProjectServiceFixture(t)
	ctx := context.Background()
	ref, err := project.CreateCloudProject(ctx, cloudCommand())
	if err != nil {
		t.Fatal(err)
	}
	object := datatug.ProjectObjectRef{Kind: "query", ID: "nested/query"}
	provider := ProjectVisibilityInventoryFunc(func(_ context.Context, _ dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
		if scope.ActorID != "actor" {
			return ProjectVisibilityTargets{}, ErrSharedProjectUnauthorized
		}
		return ProjectVisibilityTargets{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceRevision: "pinned-commit", Objects: []datatug.ProjectObjectUsage{{Ref: object, Title: "Query"}}, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{object: {CanRead: true, CanManage: true}}}, nil
	})
	store, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: project, GitHub: provider})
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.GithubStoreID, Project: "repo@owner@folder", Branch: "main"}
	review, err := store.ReviewProjectLifecycle(ctx, scope, object)
	if err != nil {
		t.Fatal(err)
	}
	request := datatug.ProjectLifecycleWrite{OperationID: "branch-bound", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: object, Action: "archive"}}
	if _, err = store.ChangeProjectLifecycle(ctx, scope, request); err != nil {
		t.Fatal(err)
	}
	other := scope
	other.Branch = "work"
	catalog, err := store.ListProjectLifecycle(ctx, other, true)
	if err != nil || len(catalog.Items) != 0 {
		t.Fatalf("archive crossed branch: %+v %v", catalog, err)
	}
	request.Change.Action = "restore"
	if _, err = store.ChangeProjectLifecycle(ctx, scope, request); !errors.Is(err, datatug.ErrProjectLifecycleConflict) {
		t.Fatalf("operation rebound: %v", err)
	}
	other = scope
	other.ActorID = "stranger"
	if _, err = store.ListProjectLifecycle(ctx, other, true); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("foreign actor accessed state: %v", err)
	}
}

func TestVisibilityLegacyRestoreAndReceiptCommitAtomically(t *testing.T) {
	f := newWorkTestFixture(t)
	work := f.create("case").Item
	work = f.seedArchivedFixture(work.ID).Item
	mounted := migrationTestMount{f.db}
	selected := SessionOperationScope{Storage: models4datatug.FirestoreStoreID, Project: f.project, SpaceID: f.space, ProjectID: f.project}
	repo, err := SessionNativeRepository(mounted, selected)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := sessioncontext.NewService(repo, func(context.Context, sessioncontext.Access) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	principal := sessioncontext.Principal{Actor: "actor", DatabaseID: mounted.ID(), ProjectID: f.project}
	created, err := sessions.Execute(f.ctx, principal, sessioncontext.Command{OpID: "create-atomic", Action: "createSession", SessionID: "legacy-session", BagID: "legacy-bag", DatabaseID: principal.DatabaseID, ProjectID: f.project, Title: "Legacy", Scope: &sessioncontext.Scope{EnvironmentID: "demo", IdentityDomain: "source-demo"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = sessions.Execute(f.ctx, principal, sessioncontext.Command{OpID: "archive-atomic", Action: "transitionSession", SessionID: "legacy-session", DatabaseID: principal.DatabaseID, ProjectID: f.project, ExpectedVersion: created.Receipt.SessionVersion, Transition: "archive"}); err != nil {
		t.Fatal(err)
	}
	inventory := NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project, Work: f.s, Mounted: mounted})
	store, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: f.s.project, Additional: inventory})
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: f.space, Project: f.project}
	for _, target := range []datatug.ProjectObjectRef{{Kind: "work", ID: work.ID}, {Kind: "session", ID: visibilitySessionID(t, mounted, selected, "legacy-session")}} {
		review, err := store.ReviewProjectLifecycle(f.ctx, scope, target)
		if err != nil || !review.CanRestore {
			t.Fatalf("legacy review=%+v %v", review, err)
		}
		write := datatug.ProjectLifecycleWrite{OperationID: "restore-atomic-" + target.Kind, ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: target, Action: "restore"}}
		base := f.s.project.db
		f.s.project.db = sharedQueryWriteFaultDB{DB: base, insertErrCollection: projectVisibilityReceipts}
		if _, err = store.ChangeProjectLifecycle(f.ctx, scope, write); err == nil {
			t.Fatal("failed receipt acknowledged native restore")
		}
		f.s.project.db = base
		unchanged, err := store.ReviewProjectLifecycle(f.ctx, scope, target)
		if err != nil || unchanged.Revision != review.Revision || !unchanged.Target.Archived {
			t.Fatalf("failed receipt leaked native restore: %+v %v", unchanged, err)
		}
		ack, err := store.ChangeProjectLifecycle(f.ctx, scope, write)
		if err != nil {
			t.Fatal(err)
		}
		current, err := store.ReviewProjectLifecycle(f.ctx, scope, target)
		if err != nil || current.Target.Archived || current.Revision != ack.Revision {
			t.Fatalf("restore acknowledgement drifted: %+v %+v %v", ack, current, err)
		}
		replay, err := store.ChangeProjectLifecycle(f.ctx, scope, write)
		if err != nil || replay != ack {
			t.Fatalf("legacy restore repeated instead of receipt recovery: %+v %v", replay, err)
		}
	}
	if item := f.get(work.ID).Item; item.Version != work.Version+1 || item.Lifecycle != "active" {
		t.Fatalf("Work restore repeated or lost: %+v", item)
	}
	snapshot, err := sessions.GetSnapshot(f.ctx, principal, "legacy-session")
	if err != nil || snapshot.Session.State != "stopped" || snapshot.Session.Version != created.Receipt.SessionVersion+2 {
		t.Fatalf("session restore repeated: %+v %v", snapshot.Session, err)
	}
}

func TestGitHubOperationalVisibilityMatchesNativeViewsAcrossBranches(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task").Item
	query := datatug.ProjectObjectRef{Kind: "query", ID: "source-query"}
	github := ProjectVisibilityInventoryFunc(func(_ context.Context, _ dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
		if scope.ActorID != "actor" {
			return ProjectVisibilityTargets{}, ErrSharedProjectUnauthorized
		}
		return ProjectVisibilityTargets{SpaceID: f.space, ProjectID: f.project, SourceRevision: "head-" + scope.Branch, Objects: []datatug.ProjectObjectUsage{{Ref: query, Title: "Source query", ContentRevision: "q1"}}, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{query: {CanRead: true, CanManage: true}}}, nil
	})
	extra := NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project, Work: f.s, GitHub: github})
	store, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: f.s.project, GitHub: github, Additional: extra})
	main := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.GithubStoreID, Project: "repo@owner@folder", Branch: "main"}
	other := main
	other.Branch = "other"
	change := func(scope datatug.ProjectLifecycleScope, target datatug.ProjectObjectRef, action, operation string) {
		t.Helper()
		review, err := store.ReviewProjectLifecycle(f.ctx, scope, target)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.ChangeProjectLifecycle(f.ctx, scope, datatug.ProjectLifecycleWrite{OperationID: operation, ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: target, Action: action}}); err != nil {
			t.Fatal(err)
		}
	}
	work := datatug.ProjectObjectRef{Kind: "work", ID: item.ID}
	change(main, work, "archive", "github-hide-native-work")
	visible, err := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
	if err != nil || len(visible.Items) != 0 {
		t.Fatalf("native list ignored GitHub archive: %+v %v", visible, err)
	}
	if current := f.get(item.ID).Item; current.Version != item.Version || current.Lifecycle != item.Lifecycle || current.Status != item.Status {
		t.Fatal("archive changed operational access/execution state")
	}
	review, err := store.ReviewProjectLifecycle(f.ctx, other, work)
	if err != nil || !review.Target.Archived || !review.CanRestore {
		t.Fatalf("native visibility diverged by source branch: %+v %v", review, err)
	}
	change(main, query, "archive", "hide-main-source-query")
	review, err = store.ReviewProjectLifecycle(f.ctx, other, query)
	if err != nil || review.Target.Archived {
		t.Fatalf("source visibility crossed branches: %+v %v", review, err)
	}
	change(other, work, "restore", "other-branch-restores-native-work")
	visible, err = f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
	if err != nil || len(visible.Items) != 1 {
		t.Fatalf("native restore not reflected: %+v %v", visible, err)
	}
	review, err = store.ReviewProjectLifecycle(f.ctx, main, work)
	if err != nil || review.Target.Archived {
		t.Fatalf("restored native object remained hidden on main: %+v %v", review, err)
	}
}
