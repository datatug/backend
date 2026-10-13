package facade4datatug

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-core/pkg/detective"
)

func TestHostedCatalogRejectsInvalidMutationsWithoutWritingDefinitions(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "invalid-catalog-demo"})
	if err != nil {
		t.Fatal(err)
	}
	check := detective.Check{ID: "invalid-catalog-check", Title: "Review source", Steps: []detective.Step{{ID: "source", Kind: "query", QueryID: "detective/invoice-list"}}}
	validator := detective.PublishedValidator{ID: "invalid-catalog-validator", Title: "Review invoice", Validator: detective.Validator{ID: "row", Scope: "row", Kind: "non-null", Severity: "error", Field: "invoice_id"}}
	local := detective.QueryValidators{QueryID: "detective/invoice-list", Validators: []detective.Validator{{ID: "row", Scope: "row", Kind: "non-null", Severity: "error", Field: "invoice_id"}}}
	scenario := detective.Scenario{ID: "invalid-catalog-scenario", Title: "Review invoice", Steps: []detective.ScenarioStep{{ID: "open", Kind: "query", Ref: "detective/invoice-list"}}}
	for i, item := range []struct {
		name string
		kind string
		body detective.ActionRequest
	}{
		{"missing check", "save-check", detective.ActionRequest{}},
		{"bad check ID", "save-check", detective.ActionRequest{Check: &detective.Check{ID: "-bad", Title: "Bad"}}},
		{"missing validator", "save-validator", detective.ActionRequest{}},
		{"invalid validator", "save-validator", detective.ActionRequest{Validator: &detective.PublishedValidator{ID: "invalid-catalog-validator", Title: "Invalid", Validator: detective.Validator{ID: "v", Scope: "row", Kind: "unsupported", Severity: "error"}}}},
		{"missing query validators", "save-query-validators", detective.ActionRequest{}},
		{"bad query ref", "save-query-validators", detective.ActionRequest{QueryValidators: &detective.QueryValidators{QueryID: "/bad"}}},
		{"invalid local validator", "save-query-validators", detective.ActionRequest{QueryValidators: &detective.QueryValidators{QueryID: "detective/invoice-list", Validators: []detective.Validator{{ID: "bad", Scope: "set", Kind: "non-null", Severity: "error", Field: "invoice_id"}}}}},
		{"missing scenario", "save-scenario", detective.ActionRequest{}},
		{"invalid scenario", "save-scenario", detective.ActionRequest{Scenario: &detective.Scenario{ID: "invalid-catalog-scenario", Title: "Empty"}}},
		{"unknown query in scenario", "save-scenario", detective.ActionRequest{Scenario: &detective.Scenario{ID: "invalid-catalog-scenario", Title: "Unresolved query", Steps: []detective.ScenarioStep{{ID: "open", Kind: "query", Ref: "detective/absent-query"}}}}},
		{"unknown action", "not-a-mutation", detective.ActionRequest{}},
	} {
		t.Run(item.name, func(t *testing.T) {
			request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "reject-" + strconv.Itoa(i), ActionRequest: item.body}
			request.Project, request.Type = ref.ProjectID, item.kind
			if _, err := service.Action(ctx, "actor", request); err == nil {
				t.Fatal("invalid definition or action was saved")
			}
		})
	}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "bad-new-check-version", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &detective.Check{ID: check.ID, Title: check.Title, Version: 2, Steps: check.Steps}}}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("new definition with fabricated version: %v", err)
	}
	for i, body := range []detective.ActionRequest{{Type: "save-check", Check: &check}, {Type: "save-validator", Validator: &validator}, {Type: "save-query-validators", QueryValidators: &local}, {Type: "save-scenario", Scenario: &scenario}} {
		body.Project = ref.ProjectID
		result, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "valid-after-reject-" + strconv.Itoa(i), ActionRequest: body})
		if err != nil || result.Revision != 1 {
			t.Fatalf("valid mutation after rejection %s: %+v %v", body.Type, result, err)
		}
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range state.Checks {
		if item.ID == check.ID && item.Title != check.Title {
			t.Fatalf("rejected Check polluted catalog: %+v", item)
		}
	}
	for _, item := range state.Scenarios {
		if item.ID == scenario.ID && item.Title != scenario.Title {
			t.Fatalf("rejected Scenario polluted catalog: %+v", item)
		}
	}
}

func TestHostedCaseCreationRollsBackAllRecordsWhenAnyInsertFails(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "case-rollback-demo"})
	if err != nil {
		t.Fatal(err)
	}
	base := project.db
	for failingInsert := 1; failingInsert <= 3; failingInsert++ {
		t.Run(strconv.Itoa(failingInsert), func(t *testing.T) {
			defer func() { project.db = base }()
			project.db = sharedFaultDB{DB: base, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
				return &sharedFaultTx{ReadwriteTransaction: tx, failInsert: failingInsert}
			}}
			operation := "case-rollback-" + strconv.Itoa(failingInsert)
			candidate := detective.Case{ID: operation, Title: "Invoice evidence"}
			request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: operation, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &candidate}}
			if _, err := service.Action(ctx, "actor", request); err == nil {
				t.Fatal("partial Case write succeeded after injected store failure")
			}
			project.db = base
			state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
			if err != nil {
				t.Fatal(err)
			}
			for _, existing := range state.Cases {
				if existing.ID == candidate.ID {
					t.Fatal("failed Case mutation left a visible partial record")
				}
			}
			if _, err := service.Action(ctx, "actor", request); err != nil {
				t.Fatalf("retry after rolled-back transaction: %v", err)
			}
		})
	}
}

func TestHostedCaseScenarioRequiresLinkedMatchingCheckProof(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	executor, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = executor.Close() })
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: executor})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "scenario-proof-demo"})
	if err != nil {
		t.Fatal(err)
	}
	create := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "scenario-proof-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "scenario-proof-case", Title: "Review invoice"}}}
	created, err := service.Action(ctx, "actor", create)
	if err != nil || created.Case == nil {
		t.Fatalf("Case: %+v %v", created, err)
	}
	scenario := detective.Scenario{ID: "scenario-check-proof", Title: "Review check evidence", Steps: []detective.ScenarioStep{{ID: "first", Kind: "check", Ref: "validate-invoice-list"}, {ID: "second", Kind: "check", Ref: "validate-invoice-list"}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "scenario-proof-save", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-scenario", Scenario: &scenario}}); err != nil {
		t.Fatal(err)
	}
	current := *created.Case
	apply := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "scenario-proof-apply", IfMatch: current.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "apply-scenario", CaseID: current.ID, ScenarioID: scenario.ID, ApplicationID: "manual-proof"}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "missing-scenario", IfMatch: current.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "apply-scenario", CaseID: current.ID, ScenarioID: "absent", ApplicationID: "missing"}}); err == nil {
		t.Fatal("missing Scenario applied")
	}
	applied, err := service.Action(ctx, "actor", apply)
	if err != nil || applied.Case == nil {
		t.Fatalf("apply: %+v %v", applied, err)
	}
	current = *applied.Case
	first := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "scenario-proof-first", IfMatch: current.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "record-scenario-step", CaseID: current.ID, ApplicationID: "manual-proof", StepID: "first", StepStatus: "completed", RunID: "absent-run"}}
	if _, err := service.Action(ctx, "actor", first); err == nil {
		t.Fatal("missing run completed Scenario step")
	}
	linked, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "scenario-proof-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", CaseID: current.ID, Environment: "demo"}})
	if err != nil || linked.Run == nil {
		t.Fatalf("linked Check: %+v %v", linked, err)
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range state.Cases {
		if item.ID == current.ID {
			current = item
		}
	}
	first.IfMatch, first.RunID = current.Version, linked.Run.ID
	completed, err := service.Action(ctx, "actor", first)
	if err != nil || completed.Case == nil || completed.Case.ScenarioApplications[0].Steps[0].Status != "completed" {
		t.Fatalf("linked Check proof: %+v %v", completed.Case, err)
	}
	current = *completed.Case
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "scenario-proof-duplicate", IfMatch: current.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "record-scenario-step", CaseID: current.ID, ApplicationID: "manual-proof", StepID: "first", StepStatus: "completed", RunID: linked.Run.ID}}); err == nil {
		t.Fatal("completed Scenario step repeated")
	}
	skipped, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "scenario-proof-skip", IfMatch: current.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "record-scenario-step", CaseID: current.ID, ApplicationID: "manual-proof", StepID: "second", StepStatus: "skipped"}})
	if err != nil || skipped.Case == nil || skipped.Case.ScenarioApplications[0].Steps[1].Status != "skipped" {
		t.Fatalf("manual skip: %+v %v", skipped.Case, err)
	}
}
