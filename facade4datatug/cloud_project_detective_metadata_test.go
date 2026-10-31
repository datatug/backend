package facade4datatug

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func metadataValidatorAction(space, project, operation string) HostedDetectiveAction {
	return HostedDetectiveAction{Storage: m.FirestoreStoreID, SpaceID: space, OperationID: operation, ActionRequest: detective.ActionRequest{Project: project, Type: "save-validator", Validator: &detective.PublishedValidator{ID: "expected-count", Title: "Expected count", Version: 1, Validator: detective.Validator{ID: "one-row", Scope: "set", Kind: "row-count", Severity: "error", Expected: &detective.Value{Type: "integer", Str: "1"}}}}}
}
func TestCloudDefinitionMetadataUsesCurrentOwnerProofAndPreservesExecutionGate(t *testing.T) {
	db, project, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, project)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	catalog, err := project.ReadProjectMeanings(ctx, "actor", ref.SpaceID, ref.ProjectID)
	if err != nil || !catalog.Writable {
		t.Fatalf("private owner meanings: %+v %v", catalog, err)
	}
	meaning := meaningWrite("private-owner-meaning", catalog.Revision, "customer", "Customer")
	if _, err = project.ChangeProjectMeanings(ctx, "actor", ref.SpaceID, ref.ProjectID, meaning); err != nil {
		t.Fatal(err)
	}
	action := metadataValidatorAction(ref.SpaceID, ref.ProjectID, "private-owner-validator")
	if _, err = service.Action(ctx, "actor", action); err != nil {
		t.Fatal(err)
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || !state.Capabilities.CanWrite || state.Capabilities.CanRun || len(state.Validators) != 1 {
		t.Fatalf("private definitions: %+v %v", state, err)
	}
	visibility, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: project})
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}
	target := datatug.ProjectObjectRef{Kind: "validator", ID: "expected-count"}
	review, err := visibility.ReviewProjectLifecycle(ctx, scope, target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = visibility.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "archive-validator", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: target, Action: "archive"}}); err != nil {
		t.Fatal(err)
	}
	complete, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(complete.Validators) != 1 {
		t.Fatal("archive removed reference/detail definition", err)
	}
	body, err := service.DetectiveStateVisibilityJSON(ctx, "actor", ref.SpaceID, ref.ProjectID, complete)
	if err != nil || !bytes.Contains(body, []byte(`"archived":true`)) {
		t.Fatalf("visibility annotation=%s err=%v", body, err)
	}
	edit := action
	edit.OperationID = "edit-archived-validator"
	edit.IfMatch = 1
	if _, err = service.Action(ctx, "actor", edit); err != nil {
		t.Fatalf("visibility archive revoked metadata edit: %v", err)
	}
	addProjectMember(t, db, ref, "viewer-contact", "viewer", "viewer")
	for _, actor := range []string{"stranger", "viewer"} {
		if _, err = project.ReadProjectMeanings(ctx, actor, ref.SpaceID, ref.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("%s read private meanings", actor)
		}
		if _, err = project.ChangeProjectMeanings(ctx, actor, ref.SpaceID, ref.ProjectID, meaning); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("%s changed private meanings", actor)
		}
		if _, err = service.State(ctx, actor, ref.SpaceID, ref.ProjectID, ""); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("%s read private definitions", actor)
		}
		if _, err = service.Action(ctx, actor, action); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("%s wrote private definitions", actor)
		}
	}
	// Removing the reciprocal current contact's active state invalidates both
	// fresh writes and receipt retries; cached source ownership is insufficient.
	contact, _ := m.NewProjectContactLinkageRecord(contactFixtureRef(ref.SpaceID, "owner-contact"))
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, contact.Key(), []update.Update{update.ByFieldName("active", false)})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Action(ctx, "actor", action); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("revoked owner replayed definition mutation")
	}
	if _, err = service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, ""); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("revoked owner read definitions")
	}
	if _, err = project.ChangeProjectMeanings(ctx, "actor", ref.SpaceID, ref.ProjectID, meaning); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("revoked owner replayed meanings mutation")
	}
}

func TestCloudProtectedViewerReadsMetadataWithoutMutationOrExecutionGrant(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), nil)
	if _, err := f.join(cloudFriend, f.invite(cloudOwner, "viewer")); err != nil {
		t.Fatal(err)
	}
	service, err := NewDetectiveService(f.service, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	catalog, err := f.service.ReadProjectMeanings(ctx, cloudFriend, cloudSpace, cloudProject)
	if err != nil || catalog.Writable {
		t.Fatalf("viewer meanings: %+v %v", catalog, err)
	}
	if _, err = f.service.ChangeProjectMeanings(ctx, cloudFriend, cloudSpace, cloudProject, meaningWrite("viewer-meaning-write", catalog.Revision, "bad", "Bad")); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("viewer wrote meanings")
	}
	state, err := service.State(ctx, cloudFriend, cloudSpace, cloudProject, "")
	if err != nil || state.Capabilities.CanWrite || state.Capabilities.CanRun {
		t.Fatalf("viewer definitions: %+v %v", state.Capabilities, err)
	}
	if _, err = service.Action(ctx, cloudFriend, metadataValidatorAction(cloudSpace, cloudProject, "viewer-definition-write")); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("viewer wrote definitions")
	}
}
