package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/datatug/datatug-core/pkg/detective"
)

func TestHostedCatalogPromotesValidatorAndRejectsUnresolvedReferences(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, &detectiveFixtureExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "catalog-demo"})
	if err != nil {
		t.Fatal(err)
	}
	action := func(operation, kind string, revision int64, check *detective.Check, validator *detective.PublishedValidator, local *detective.QueryValidators, scenario *detective.Scenario) (HostedDetectiveResponse, error) {
		return service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: operation, IfMatch: revision, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: kind, Check: check, Validator: validator, QueryValidators: local, Scenario: scenario}})
	}
	promoted := detective.PublishedValidator{ID: "present-customer-id", Title: "Customer ID is present", Validator: detective.Validator{ID: "customer-present", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}
	first, err := action("promote-present", "save-validator", 0, nil, &promoted, nil, nil)
	if err != nil || first.Validator == nil || first.Validator.Version != 1 {
		t.Fatalf("promote Validator: %+v %v", first, err)
	}
	check := detective.Check{ID: "customer-promoted-check", Title: "Customer with promoted Validator", Steps: []detective.Step{{ID: "query", Kind: "query", QueryID: "hosted/chinook-customer-preview", Validators: []detective.Validator{{ID: "present-ref", ValidatorID: promoted.ID, Scope: "row", Severity: "error"}}}}}
	saved, err := action("save-promoted-check", "save-check", 0, &check, nil, nil, nil)
	if err != nil || saved.Check == nil || saved.Check.Version != 1 {
		t.Fatalf("save referenced Check: %+v %v", saved, err)
	}
	run, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "run-promoted-check", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: check.ID, Environment: "demo"}})
	if err != nil || run.Run == nil || run.Run.Outcome != "pass" || len(run.Run.Steps) != 1 || len(run.Run.Steps[0].Validators) == 0 {
		t.Fatalf("promoted Validator execution: %+v %v", run.Run, err)
	}
	promoted.Title = "Verified Customer ID"
	second, err := action("revise-promoted", "save-validator", first.Validator.Version, nil, &promoted, nil, nil)
	if err != nil || second.Validator == nil || second.Validator.Version != 2 {
		t.Fatalf("promoted revision: %+v %v", second, err)
	}
	if _, err := action("stale-promoted", "save-validator", first.Validator.Version, nil, &promoted, nil, nil); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("stale promoted revision: %v", err)
	}
	cyclic := detective.PublishedValidator{
		ID: promoted.ID, Title: "Customer Check", Version: second.Validator.Version,
		Validator: detective.Validator{ID: "customer-cycle", Scope: "row", Kind: "check", Severity: "error", CheckID: check.ID},
	}
	if _, err := action("introduce-validator-cycle", "save-validator", second.Validator.Version, nil, &cyclic, nil, nil); err == nil {
		t.Fatal("Validator update introduced a dependency cycle")
	}
	missing := check
	missing.ID = "customer-missing-validator"
	missing.Steps[0].Validators = []detective.Validator{{ID: "missing", ValidatorID: "absent-validator", Scope: "row", Severity: "error"}}
	if _, err := action("save-missing-validator", "save-check", 0, &missing, nil, nil, nil); err == nil {
		t.Fatal("unresolved promoted Validator became runnable")
	}
	local := detective.QueryValidators{QueryID: "hosted/chinook-customer-preview", Validators: []detective.Validator{{ID: "local-presence", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}
	linked, err := action("save-local-validator", "save-query-validators", 0, nil, nil, &local, nil)
	if err != nil || linked.QueryValidators == nil || linked.QueryValidators.Version != 1 {
		t.Fatalf("query-local Validator: %+v %v", linked, err)
	}
	scenario := detective.Scenario{ID: "customer-manual-review", Title: "Review customer evidence", Steps: []detective.ScenarioStep{{ID: "inspect", Kind: "check", Ref: check.ID}}}
	created, err := action("save-manual-scenario", "save-scenario", 0, nil, nil, nil, &scenario)
	if err != nil || created.Scenario == nil || created.Scenario.Version != 1 {
		t.Fatalf("manual Scenario: %+v %v", created, err)
	}
	scenario.ID = "missing-manual-review"
	scenario.Steps[0].Ref = "absent-check"
	if _, err := action("save-missing-scenario", "save-scenario", 0, nil, nil, nil, &scenario); err == nil {
		t.Fatal("Scenario with unresolved Check was saved")
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"checks", "validators", "queryValidators", "cases", "runs", "scenarios"} {
		got := string(wire[key])
		if len(got) == 0 || got[0] != '[' {
			t.Errorf("State.%s encoded as %s, want a JSON array", key, got)
		}
	}
	if got := string(wire["cases"]); got != "[]" {
		t.Errorf("empty State.cases encoded as %s, want []", got)
	}
	var checks []map[string]json.RawMessage
	if err := json.Unmarshal(wire["checks"], &checks); err != nil {
		t.Fatal(err)
	}
	for _, item := range checks {
		if got := string(item["inputs"]); got == "null" || got == "" {
			t.Errorf("Check inputs encoded as %s, want a JSON array", got)
		}
	}
	var scenarios []map[string]json.RawMessage
	if err := json.Unmarshal(wire["scenarios"], &scenarios); err != nil {
		t.Fatal(err)
	}
	for _, item := range scenarios {
		if got := string(item["inputs"]); got == "null" || got == "" {
			t.Errorf("Scenario inputs encoded as %s, want a JSON array", got)
		}
	}
	for _, item := range state.Checks {
		if item.ID == missing.ID {
			t.Fatal("rejected Check was persisted")
		}
	}
	for _, item := range state.Validators {
		if item.ID == promoted.ID && (item.Version != second.Validator.Version || item.Validator.Kind != "non-null") {
			t.Fatalf("rejected cyclic update changed the stored Validator: %+v", item)
		}
	}
}
