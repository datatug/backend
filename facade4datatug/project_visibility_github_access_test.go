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
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

func githubVisibilityAccessFixture(t *testing.T) (dal.DB, *SharedProjectService, GitHubProjectAccess) {
	t.Helper()
	db, service := sharedProjectQueryServiceFixture(t)
	command := githubCommand()
	created, err := service.CreateGitHubProject(context.Background(), command, githubRepo())
	if err != nil {
		t.Fatal(err)
	}
	access, err := service.ResolveGitHubProject(context.Background(), "actor", command.Source.Binding.RepositoryID, command.Source.Binding.Owner, command.Source.Binding.Name, command.Source.Binding.Folder)
	if err != nil || access.SpaceID != created.SpaceID || access.SharedProjectID != created.SharedProjectID {
		t.Fatalf("real registered fixture: %+v %v", access, err)
	}
	return db, service, access
}
func readVisibilityGitHubAccess(ctx context.Context, db dal.DB, service *SharedProjectService, actor string, access GitHubProjectAccess) (manage bool, err error) {
	err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		manage, err = service.ReadGitHubVisibilityAccess(ctx, tx, actor, access.SpaceID, access.SharedProjectID, access.Binding)
		return err
	})
	return manage, err
}
func TestGitHubVisibilityUsesActualRegisteredProjectAndCurrentRole(t *testing.T) {
	db, service, access := githubVisibilityAccessFixture(t)
	ctx := context.Background()
	if manage, err := readVisibilityGitHubAccess(ctx, db, service, "actor", access); err != nil || !manage {
		t.Fatalf("real GitHub owner rejected: %v %v", manage, err)
	}
	addProjectMember(t, db, CloudProjectRef{SpaceID: access.SpaceID, ProjectID: access.SharedProjectID}, "viewer-contact", "viewer", "viewer")
	if manage, err := readVisibilityGitHubAccess(ctx, db, service, "viewer", access); err != nil || manage {
		t.Fatalf("viewer metadata authority: %v %v", manage, err)
	}
	if _, err := readVisibilityGitHubAccess(ctx, db, service, "stranger", access); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("unlinked actor read metadata: %v", err)
	}
	// Visibility is source metadata, not a new paid definition/execution grant.
	service.now = func() time.Time { return sharedTestTime.AddDate(20, 0, 0) }
	if manage, err := readVisibilityGitHubAccess(ctx, db, service, "actor", access); err != nil || !manage {
		t.Fatalf("expired paid term revoked visibility metadata: %v %v", manage, err)
	}
	if _, err := service.AuthorizeGitHubProjectWrite(ctx, "actor", access.Binding.RepositoryID, access.Binding.Owner, access.Binding.Name, access.Binding.Folder); err == nil {
		t.Fatal("metadata read elevated expired definition-write service")
	}
	contact, _ := m.NewProjectContactLinkageRecord(contactFixtureRef(access.SpaceID, "owner-contact"))
	paidUpdate(t, db, contact.Key(), "active", false)
	if _, err := readVisibilityGitHubAccess(ctx, db, service, "actor", access); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("revoked contact retained metadata authority", err)
	}
}

func TestGitHubVisibilityRejectsForeignOrCorruptLocatorAndBinding(t *testing.T) {
	for _, mode := range []string{"missing service", "actor", "foreign space", "invalid binding", "missing locator", "locator scope", "locator pending", "missing project", "binding mismatch", "personal project", "source receipt"} {
		t.Run(mode, func(t *testing.T) {
			db, service, access := githubVisibilityAccessFixture(t)
			ctx := context.Background()
			actor := "actor"
			locator, _ := m.NewGitHubProjectLocatorRecord(access.Binding.RepositoryID, access.Binding.Folder)
			project, _ := m.NewSharedProjectRecord(access.SpaceID, access.SharedProjectID)
			switch mode {
			case "missing service":
				service = nil
			case "actor":
				actor = ""
			case "foreign space":
				access.SpaceID = "foreign"
			case "invalid binding":
				access.Binding.RepositoryID = 0
			case "missing locator":
				if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, locator.Key()) }); err != nil {
					t.Fatal(err)
				}
			case "locator scope":
				paidUpdate(t, db, locator.Key(), "projectID", "different")
			case "locator pending":
				paidUpdate(t, db, locator.Key(), "status", m.GitHubProjectInitializing)
			case "missing project":
				if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, project.Key()) }); err != nil {
					t.Fatal(err)
				}
			case "binding mismatch":
				access.Binding.Branch = "other-initial-branch"
			case "personal project":
				paidUpdate(t, db, project.Key(), "userIDs", []string{"actor"})
			case "source receipt":
				receipt, _ := m.NewSharedProjectCreateReceiptRecord(access.SpaceID, githubCommand().OperationID)
				paidUpdate(t, db, receipt.Key(), "github", nil)
			}
			if _, err := readVisibilityGitHubAccess(ctx, db, service, actor, access); err == nil {
				t.Fatal("unproved GitHub scope accepted")
			}
		})
	}
}

type visibilityGetFaultTx struct {
	dal.ReadTransaction
	match func(*record.Key) bool
	err   error
}

func (tx visibilityGetFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.match(r.Key()) {
		return tx.err
	}
	return tx.ReadTransaction.Get(ctx, r)
}
func TestGitHubVisibilityReadFailuresAndPersistedBranchFlags(t *testing.T) {
	db, service, access := githubVisibilityAccessFixture(t)
	ctx := context.Background()
	sentinel := errors.New("source records failed")
	if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := service.ReadGitHubVisibilityAccess(ctx, visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool { return key.Collection() == "githubProjectLocators" }, err: sentinel}, "actor", access.SpaceID, access.SharedProjectID, access.Binding)
		return err
	}); !errors.Is(err, sentinel) {
		t.Fatal("locator read error lost", err)
	}
	contact, _ := m.NewProjectContactLinkageRecord(contactFixtureRef(access.SpaceID, "owner-contact"))
	reads := 0
	if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := service.ReadGitHubVisibilityAccess(ctx, visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool {
			if key.String() != contact.Key().String() {
				return false
			}
			reads++
			return reads == 3
		}, err: sentinel}, "actor", access.SpaceID, access.SharedProjectID, access.Binding)
		return err
	}); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("role resolver read failure lost: %v (contact reads %d)", err, reads)
	}
	target := datatug.ProjectObjectRef{Kind: "query", ID: "q"}
	provider := ProjectVisibilityInventoryFunc(func(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
		manage, err := service.ReadGitHubVisibilityAccess(ctx, tx, scope.ActorID, access.SpaceID, access.SharedProjectID, access.Binding)
		return ProjectVisibilityTargets{SpaceID: access.SpaceID, ProjectID: access.SharedProjectID, SourceRevision: "pinned-head", Objects: []datatug.ProjectObjectUsage{{Ref: target, Title: "Query"}}, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{target: {CanRead: true, CanManage: manage}}}, err
	})
	store, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: service, GitHub: provider})
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.GithubStoreID, Project: "repo@owner@datatug", Branch: "feature/work"}
	review, err := store.ReviewProjectLifecycle(ctx, scope, target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "real-github-archive", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: target, Action: "archive"}}); err != nil {
		t.Fatal(err)
	}
	flags, err := service.ReadGitHubArchivedItems(ctx, "actor", access, scope.Project, scope.Branch)
	if err != nil || !flags[target] {
		t.Fatalf("real GitHub persisted metadata unavailable: %+v %v", flags, err)
	}
	flags, err = service.ReadGitHubArchivedItems(ctx, "actor", access, scope.Project, "other")
	if err != nil || len(flags) != 0 {
		t.Fatalf("source branch flags crossed: %+v %v", flags, err)
	}
	if _, err = service.ReadGitHubArchivedItems(ctx, "stranger", access, scope.Project, scope.Branch); err == nil {
		t.Fatal("metadata bypassed current source membership")
	}
	service.db = visibilityGuardReadDB{DB: db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool { return key.Collection() == projectLifecycleCollection }, err: sentinel}
	}}
	if _, err = service.ReadGitHubArchivedItems(ctx, "actor", access, scope.Project, scope.Branch); !errors.Is(err, sentinel) {
		t.Fatal("branch metadata read failure ignored", err)
	}
	// Restore original port without changing any source/provider grants.
	service.db = db
}

type visibilityRevokingContactReader struct{ reads int }

func (r *visibilityRevokingContactReader) ReadCurrentProjectContact(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
	r.reads++
	state, err := (projectContactFixturePort{}).ReadCurrentProjectContact(ctx, tx, ref)
	if r.reads > 1 {
		state.Active = false
	}
	return state, err
}
func TestGitHubVisibilityRechecksSourceReceiptAndRoleAuthority(t *testing.T) {
	db, service, access := githubVisibilityAccessFixture(t)
	ctx := context.Background()
	receipt, _ := m.NewSharedProjectCreateReceiptRecord(access.SpaceID, githubCommand().OperationID)
	reads := 0
	if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := service.ReadGitHubVisibilityAccess(ctx, visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool {
			if key.String() == receipt.Key().String() {
				reads++
				return reads == 2
			}
			return false
		}, err: errors.New("source receipt changed")}, "actor", access.SpaceID, access.SharedProjectID, access.Binding)
		return err
	}); !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatal("source proof recheck ignored failure", err)
	}
	service.ownerLinks.contacts = &visibilityRevokingContactReader{}
	if _, err := readVisibilityGitHubAccess(ctx, db, service, "actor", access); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("revoked current role reused earlier membership", err)
	}
}
