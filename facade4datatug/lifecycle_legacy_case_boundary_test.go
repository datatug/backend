package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	models4datatug "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"testing"
)

func TestHostedCompletedRunRetainsLegacyArchivedCaseEvidence(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	executor := &caseMutationDuringQueryExecutor{delegate: &detectiveFixtureExecutor{}}
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "archive-during-run-demo"})
	if err != nil {
		t.Fatal(err)
	}
	check := detective.Check{ID: "archive-during-run-check", Title: "Verify customer ID", Steps: []detective.Step{{ID: "customer", Kind: "query", QueryID: "hosted/chinook-customer-preview", Validators: []detective.Validator{{ID: "present", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "archive-run-check-save", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &check}}); err != nil {
		t.Fatal(err)
	}
	caseValue := detective.Case{ID: "archive-during-run-case", Title: "Customer review"}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "archive-run-case-create", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &caseValue}})
	if err != nil || created.Case == nil {
		t.Fatalf("create Case: %+v %v", created, err)
	}
	executor.onFirst = func() {
		err := service.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, doc, e := readDetectiveDocument(ctx, tx, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, caseValue.ID)
			if e != nil {
				return e
			}
			var archived detective.Case
			if e = json.Unmarshal(doc.Payload, &archived); e != nil {
				return e
			}
			archived.Status = "archived"
			archived.Version++
			doc.Revision = archived.Version
			doc.Payload, e = json.Marshal(archived)
			if e != nil {
				return e
			}
			return tx.Set(ctx, r)
		})
		if err != nil {
			t.Fatal("restore legacy archived case", err)
		}
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "legacy-case-archived-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: check.ID, CaseID: caseValue.ID, Environment: "demo"}}
	completed, e := service.Action(ctx, "actor", request)
	if e != nil || completed.Run == nil || completed.CaseLinkStatus != "case-archived" || executor.calls != 1 {
		t.Fatal("legacy archived Case lost completed evidence", completed.CaseLinkStatus, executor.calls, e)
	}
	replay, e := service.Action(ctx, "actor", request)
	if e != nil || replay.Run == nil || replay.Run.ID != completed.Run.ID || replay.CaseLinkStatus != "case-archived" || executor.calls != 1 {
		t.Fatal("legacy archived receipt recovery reexecuted source", executor.calls, e)
	}
}
