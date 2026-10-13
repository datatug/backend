package facade4datatug

import (
	"context"
	"testing"

	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
)

func TestHostedAISnapshotTracksCompleteAuthorizedCatalogAndRunHistory(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, &detectiveFixtureExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "ai-snapshot-demo"})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := aiProjectScope("actor", HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	ports := hostedAIPorts{s: service, space: ref.SpaceID, scope: scope}
	initial, err := ports.Current(ctx, scope)
	if err != nil || len(initial.Checks) == 0 || len(initial.Queries) == 0 || len(initial.Scenarios) == 0 || len(initial.Environments) == 0 {
		t.Fatalf("initial assistant catalog: %+v %v", initial, err)
	}
	act := func(operation, kind string, validator *detective.PublishedValidator, queryValidators *detective.QueryValidators, caseValue *detective.Case, checkID string) {
		t.Helper()
		if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: operation, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: kind, Validator: validator, QueryValidators: queryValidators, Case: caseValue, CheckID: checkID, Environment: "demo"}}); err != nil {
			t.Fatal(err)
		}
	}
	promoted := detective.PublishedValidator{ID: "ai-snapshot-validator", Title: "Customer ID presence", Validator: detective.Validator{ID: "customer-present", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}
	act("ai-snapshot-promote", "save-validator", &promoted, nil, nil, "")
	local := detective.QueryValidators{QueryID: "hosted/chinook-customer-preview", Validators: []detective.Validator{{ID: "customer-present-local", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}
	act("ai-snapshot-local", "save-query-validators", nil, &local, nil, "")
	caseValue := detective.Case{ID: "ai-snapshot-case", Title: "Review customer"}
	act("ai-snapshot-case-create", "create-case", nil, nil, &caseValue, "")
	act("ai-snapshot-run", "run-check", nil, nil, nil, "validate-invoice-list")
	current, err := ports.Current(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	if current.CatalogRevision == initial.CatalogRevision || !resourceWithID(current.Validators, promoted.ID) || !resourceWithID(current.Cases, caseValue.ID) || len(current.Runs) != 1 {
		t.Fatalf("assistant missed reviewed resources or completed run: %+v", current)
	}
	if len(current.Checks) != len(initial.Checks) || len(current.Queries) != len(initial.Queries) {
		t.Fatalf("existing source catalog changed unexpectedly: before=%+v after=%+v", initial, current)
	}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "ai-snapshot-local-revise", IfMatch: 1, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-query-validators", QueryValidators: &local}}); err != nil {
		t.Fatal(err)
	}
	revised, err := ports.Current(ctx, scope)
	if err != nil || revised.CatalogRevision == current.CatalogRevision {
		t.Fatalf("query-local Validator revision did not invalidate assistant basis: %v", err)
	}
}

func resourceWithID(resources []detectiveai.Resource, id string) bool {
	for _, resource := range resources {
		if resource.ID == id {
			return true
		}
	}
	return false
}
