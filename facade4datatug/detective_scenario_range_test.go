package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func TestHostedScenarioQueryRangeUsesAuthorizedRecordedBounds(t *testing.T) {
	for _, name := range []string{
		"matching", "already-completed", "closed-case", "changed-start", "changed-end", "missing-parameter",
		"changed-catalog", "missing-application", "missing-step", "missing-snapshot-step",
		"wrong-snapshot-step", "missing-binding", "foreign-principal", "foreign-snapshot-actor",
		"foreign-project", "wrong-environment", "wrong-query", "expired-proof", "missing-proof", "client-inputs",
	} {
		t.Run(name, func(t *testing.T) {
			db, project := sharedProjectQueryServiceFixture(t)
			executor := new(detectiveFixtureExecutor)
			service, err := NewDetectiveService(project, executor)
			if err != nil {
				t.Fatal(err)
			}
			if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "range-demo"})
			if err != nil {
				t.Fatal(err)
			}
			// Keep the admitted source; add scalar endpoint parameters to its saved definition.
			if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
				r, query := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, "detective", "invoice-list")
				if err := tx.Get(txCtx, r); err != nil {
					return err
				}
				query.Query.Parameters = []datatug.ParameterDef{{ID: "from_date", Type: "date"}, {ID: "through_date", Type: "date"}}
				query.Revision = models4datatug.SharedProjectQueryRevision(query.Query)
				return tx.Set(txCtx, r)
			}); err != nil {
				t.Fatal(err)
			}
			start, end := apicontract.NewDateValue("2026-10-01"), apicontract.NewDateValue("2026-10-07")
			caseValue := detective.Case{ID: "range-case", Title: "Invoice window", Context: map[string]detective.InputValue{
				"window": {Range: &detective.ValueRange{Type: "range", Start: start, End: end}},
			}}
			action := func(operation string, request detective.ActionRequest, version int64) HostedDetectiveResponse {
				t.Helper()
				request.Project = ref.ProjectID
				result, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: operation, IfMatch: version, ActionRequest: request})
				if err != nil {
					t.Fatalf("%s: %v", operation, err)
				}
				return result
			}
			created := action("create-range-case", detective.ActionRequest{Type: "create-case", Case: &caseValue}, 0)
			scenario := detective.Scenario{ID: "range-guide", Title: "Review invoice window", Inputs: []detective.Input{{Name: "window", Type: "date", Cardinality: "range", Required: true}}, Steps: []detective.ScenarioStep{{ID: "review", Kind: "query", Ref: "detective/invoice-list", Bindings: []detective.Binding{
				{Input: "from_date", FromInput: "window", Part: "start"},
				{Input: "through_date", FromInput: "window", Part: "end"},
			}}}}
			saved := action("save-range-guide", detective.ActionRequest{Type: "save-scenario", Scenario: &scenario}, 0)
			applied := action("apply-range-guide", detective.ActionRequest{Type: "apply-scenario", CaseID: caseValue.ID, ScenarioID: scenario.ID, ApplicationID: "range-application"}, created.Case.Version)
			if name == "changed-catalog" {
				changed := *saved.Scenario
				changed.Steps[0].Bindings[0].Input = "new_from_date"
				action("edit-range-guide", detective.ActionRequest{Type: "save-scenario", Scenario: &changed}, saved.Revision)
			}
			params := map[string]apicontract.TypedValueOrSet{"from_date": apicontract.ScalarValue(start), "through_date": apicontract.ScalarValue(end)}
			if name == "changed-start" {
				params["from_date"] = apicontract.ScalarValue(apicontract.NewDateValue("2026-10-02"))
			}
			if name == "changed-end" {
				params["through_date"] = apicontract.ScalarValue(apicontract.NewDateValue("2026-10-08"))
			}
			if name == "missing-parameter" {
				delete(params, "through_date")
			}
			query, err := service.RunSavedQuery(ctx, "actor", HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "range-query", QueryID: "detective/invoice-list", Environment: "demo", Inputs: params})
			if err != nil || query.Result.Execution == nil {
				t.Fatalf("run: %+v %v", query, err)
			}
			request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "complete-range-step", IfMatch: applied.Case.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "record-scenario-step", CaseID: caseValue.ID, ApplicationID: "range-application", StepID: "review", StepStatus: "completed", QueryID: "detective/invoice-list", Environment: "demo", Execution: query.Result.Execution}}
			actor := "actor"
			switch name {
			case "missing-application":
				request.ApplicationID = "absent"
			case "missing-step":
				request.StepID = "absent"
			case "foreign-principal":
				actor = "other"
			case "foreign-project":
				request.Execution.ProjectID = "foreign"
			case "wrong-environment":
				request.Environment = "prod"
			case "wrong-query":
				request.QueryID = "detective/invoice-detail"
			case "expired-proof":
				at := service.now()
				service.now = func() time.Time { return at.Add(hostedSnapshotTTL + time.Second) }
			case "missing-proof":
				request.Execution = nil
			case "client-inputs":
				request.Inputs = map[string]detective.InputValue{"from_date": {Scalar: &start}, "through_date": {Scalar: &end}}
			case "foreign-snapshot-actor", "missing-snapshot-step", "wrong-snapshot-step", "missing-binding":
				if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
					collection, id := models4datatug.DetectiveCasesCollection, caseValue.ID
					if name == "foreign-snapshot-actor" {
						collection, id = models4datatug.DetectiveQuerySnapshotsCollection, request.Execution.ExecutionID
					}
					r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, collection, id)
					if err := tx.Get(txCtx, r); err != nil {
						return err
					}
					if name == "foreign-snapshot-actor" {
						var snapshot models4datatug.DetectiveQuerySnapshot
						if err := json.Unmarshal(doc.Payload, &snapshot); err != nil {
							return err
						}
						snapshot.ActorID = "other"
						doc.Payload, err = json.Marshal(snapshot)
					} else {
						var stored detective.Case
						if err := json.Unmarshal(doc.Payload, &stored); err != nil {
							return err
						}
						steps := &stored.ScenarioApplications[0].Snapshot.Steps
						switch name {
						case "missing-snapshot-step":
							*steps = nil
						case "wrong-snapshot-step":
							(*steps)[0].ID = "other"
						case "missing-binding":
							(*steps)[0].Bindings = (*steps)[0].Bindings[:1]
						}
						doc.Payload, err = json.Marshal(stored)
					}
					if err != nil {
						return err
					}
					return tx.Set(txCtx, r)
				}); err != nil {
					t.Fatal(err)
				}
			}
			if name == "already-completed" {
				applied = action("complete-range-step-once", request.ActionRequest, applied.Case.Version)
				request.IfMatch = applied.Case.Version
			}
			if name == "closed-case" {
				closed := *applied.Case
				closed.Status, closed.ClosureReason = "closed", "investigation complete"
				applied = action("close-range-case", detective.ActionRequest{Type: "update-case", Case: &closed}, applied.Case.Version)
				request.IfMatch = applied.Case.Version
			}
			completed, err := service.Action(ctx, actor, request)
			if name == "matching" || name == "changed-catalog" {
				if err != nil || completed.Case == nil || completed.Case.ScenarioApplications[0].Steps[0].Status != "completed" || completed.Case.ScenarioApplications[0].Steps[0].EvidenceOutcome != "unknown" {
					t.Fatalf("valid recorded range rejected: %+v %v", completed, err)
				}
			} else {
				if err == nil {
					t.Fatal("unproved or unauthorized range completed Scenario step")
				}
				if name == "already-completed" && !errors.Is(err, ErrDetectiveConflict) {
					t.Fatalf("repeated completion must preserve the lifecycle conflict: %v", err)
				}
				if name == "closed-case" && !errors.Is(err, ErrDetectiveInvalid) {
					t.Fatalf("closed Case must preserve the invalid-transition error: %v", err)
				}
				if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
					var stored detective.Case
					if err := readDetectiveTyped(txCtx, tx, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, caseValue.ID, &stored); err != nil {
						return err
					}
					expectedStatus := "pending"
					if name == "already-completed" {
						expectedStatus = "completed"
					}
					if stored.Version != applied.Case.Version || stored.Status != applied.Case.Status || stored.ScenarioApplications[0].Steps[0].Status != expectedStatus {
						t.Fatal("rejected proof changed Case progress")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if executor.calls != 1 {
				t.Fatalf("step completion re-executed query: %d", executor.calls)
			}
		})
	}
}
