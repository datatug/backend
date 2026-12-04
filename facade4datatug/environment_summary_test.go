package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

// storedEnvironmentsSummaryJSON returns the project record's "environments"
// member as JSON, or "" when the record has no such member. It reads the raw
// record, so it checks what is stored, not what a model type decodes.
func storedEnvironmentsSummaryJSON(t *testing.T, db dal.DB, space, project string) string {
	t.Helper()
	root, _ := models4datatug.NewSharedProjectRecord(space, project)
	var fields map[string]any
	if err := db.Get(context.Background(), record.NewRecordWithData(root.Key(), &fields)); err != nil {
		t.Fatal(err)
	}
	value, ok := fields["environments"]
	if !ok {
		return ""
	}
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func assertHostedEnvironmentsSummary(t *testing.T, db dal.DB, scope dto.EnvironmentScope, want string) {
	t.Helper()
	if got := storedEnvironmentsSummaryJSON(t, db, *scope.SpaceID, scope.ProjectID); got != want {
		t.Fatalf("project record environments summary\n got: %s\nwant: %s", got, want)
	}
}

func createHostedEnvironment(t *testing.T, s *SharedProjectService, scope dto.EnvironmentScope, operation, name string) {
	t.Helper()
	state, err := s.ReadEnvironmentState(context.Background(), "actor", scope)
	if err != nil {
		t.Fatal(err)
	}
	request := dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + "." + operation}, Name: name}
	if _, err = s.CreateEnvironment(context.Background(), "actor", request); err != nil {
		t.Fatal(err)
	}
}

func saveHostedEnvironmentOrder(t *testing.T, s *SharedProjectService, scope dto.EnvironmentScope, operation string, order []string) {
	t.Helper()
	state, err := s.ReadEnvironmentState(context.Background(), "actor", scope)
	if err != nil {
		t.Fatal(err)
	}
	request := dto.SaveEnvironmentOrderRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + "." + operation}, EnvironmentOrder: order}
	if _, err = s.SaveEnvironmentOrder(context.Background(), "actor", request); err != nil {
		t.Fatal(err)
	}
}

// datatug/datatug-cli#659: every hosted environment write rebuilds the project
// record's environments summary in the same transaction.
func TestEnvironmentHostedWritesKeepProjectEnvironmentsSummary(t *testing.T) {
	db, s, state := hostedEnvironmentFixture(t)
	scope := state.Scope
	assertHostedEnvironmentsSummary(t, db, scope, "")

	createHostedEnvironment(t, s, scope, "11111111-1111-4111-8111-111111111111", "PROD")
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"prod","title":"PROD"}]`)

	// Without a saved order, the summary follows the stage order.
	createHostedEnvironment(t, s, scope, "22222222-2222-4222-8222-222222222222", "DEV")
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"dev","title":"DEV"},{"id":"prod","title":"PROD"}]`)

	saveHostedEnvironmentOrder(t, s, scope, "33333333-3333-4333-8333-333333333333", []string{"prod", "dev"})
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"prod","title":"PROD"},{"id":"dev","title":"DEV"}]`)

	// The saved order comes first; an environment it does not name follows by stage.
	createHostedEnvironment(t, s, scope, "44444444-4444-4444-8444-444444444444", "QA")
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"prod","title":"PROD"},{"id":"dev","title":"DEV"},{"id":"qa","title":"QA"}]`)
}

// A stale summary (e.g. on a project created before #659) is rebuilt from the
// stored environments by the next environment write, and a project with no
// environments loses the member instead of storing null or [].
func TestEnvironmentHostedOrderWriteRepairsStaleSummary(t *testing.T) {
	ctx := context.Background()
	db, s, state := hostedEnvironmentFixture(t)
	scope := state.Scope
	root, _ := models4datatug.NewSharedProjectRecord(*scope.SpaceID, scope.ProjectID)
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, root.Key(), []update.Update{update.ByFieldName("environments", []map[string]string{{"id": "gone"}})})
	}); err != nil {
		t.Fatal(err)
	}
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"gone"}]`)
	saveHostedEnvironmentOrder(t, s, scope, "11111111-1111-4111-8111-111111111111", []string{})
	assertHostedEnvironmentsSummary(t, db, scope, "")
}

// The pinned demo environment is virtual: it is served alongside the stored
// environments but is not stored, so the summary (built from the stored
// environments, like a project file's from its environments folder) omits it.
func TestEnvironmentHostedSummaryOmitsVirtualDemoEnvironment(t *testing.T) {
	ctx := context.Background()
	db, s, state := hostedEnvironmentFixture(t)
	scope := state.Scope
	projectRecord, linked := models4datatug.NewSharedLinkedProjectRecord(*scope.SpaceID, scope.ProjectID)
	if err := db.Get(ctx, projectRecord); err != nil || linked.Created == nil {
		t.Fatalf("project creation metadata: %v", err)
	}
	demoRecord, demo := models4datatug.NewDetectiveDemoAdmissionRecord(*scope.SpaceID, scope.ProjectID)
	*demo = models4datatug.DetectiveDemoAdmission{Version: 1, SpaceID: *scope.SpaceID, ProjectID: scope.ProjectID, ActorID: "actor", CreatedAt: linked.Created.At, TemplateCommit: template4datatug.DemoProjectCommit, Environments: []string{"training"}}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, demoRecord) }); err != nil {
		t.Fatal(err)
	}
	createHostedEnvironment(t, s, scope, "11111111-1111-4111-8111-111111111111", "QA")
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"qa","title":"QA"}]`)
	saveHostedEnvironmentOrder(t, s, scope, "22222222-2222-4222-8222-222222222222", []string{"training", "qa"})
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"qa","title":"QA"}]`)
}

func TestCreateCloudProjectWritesEnvironmentsSummary(t *testing.T) {
	db, s, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, s)
	scope := dto.EnvironmentScope{StoreID: models4datatug.FirestoreStoreID, ProjectID: ref.ProjectID, SpaceID: &ref.SpaceID}
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"dev","title":"dev"}]`)
	// The summary survives a later environment write and includes the new one.
	createHostedEnvironment(t, s, scope, "11111111-1111-4111-8111-111111111111", "PROD")
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"dev","title":"dev"},{"id":"prod","title":"PROD"}]`)
}

func TestCreateCloudCloneWritesEnvironmentsSummaryOfCopiedEnvironments(t *testing.T) {
	db, s, _ := cloudProjectServiceFixture(t)
	files := demoCloneFilesFixture(t)
	command := cloudCommand()
	command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
	ref, err := s.CreateCloudProject(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	scope := dto.EnvironmentScope{StoreID: models4datatug.FirestoreStoreID, ProjectID: ref.ProjectID, SpaceID: &ref.SpaceID}
	// Every copied environment plus dev, by stage: the same summary core
	// builds from the stored environments.
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"local","title":"local"},{"id":"dev","title":"dev"},{"id":"QA","title":"QA"},{"id":"UAT","title":"UAT"},{"id":"prod","title":"prod"}]`)
	if err = db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, stored, e := readHostedEnvironmentsWithStored(ctx, tx, scope, nil)
		if e != nil {
			return e
		}
		summary, _ := datatug.EnvironmentsSummary(stored, nil)
		want, _ := json.Marshal(summary)
		assertHostedEnvironmentsSummary(t, db, scope, string(want))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A write that reads and replaces the whole project record keeps the summary:
// the project model carries it.
func TestProjectRecordRewriteKeepsEnvironmentsSummary(t *testing.T) {
	ctx := context.Background()
	db, s, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, s)
	scope := dto.EnvironmentScope{StoreID: models4datatug.FirestoreStoreID, ProjectID: ref.ProjectID, SpaceID: &ref.SpaceID}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	assertHostedEnvironmentsSummary(t, db, scope, `[{"id":"dev","title":"dev"}]`)
}
