package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
)

type adverseQueryExecutor struct {
	calls int
	mode  string
}

func (e *adverseQueryExecutor) ExecuteSavedQuery(_ context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	e.calls++
	switch e.mode {
	case "source-error":
		return HostedSavedQueryResult{}, ErrDetectiveUnavailable
	case "wrong-revision":
		return HostedSavedQueryResult{Revision: "different", ResultJSON: []byte(`{}`)}, nil
	default:
		return HostedSavedQueryResult{Revision: request.Revision, ResultJSON: []byte(`{not-json`)}, nil
	}
}

func TestHostedParameterizedQueryReceiptAndFreshValidatorsKeepBoundInput(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "parameterized-query-demo"})
	if err != nil {
		t.Fatal(err)
	}
	request := HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "parameterized-query-run", QueryID: "detective/invoice-detail", Environment: "demo", Inputs: map[string]apicontract.TypedValueOrSet{"invoice_id": apicontract.ScalarValue(apicontract.NewIntegerValue("7"))}}
	result, err := service.RunSavedQuery(ctx, "actor", request)
	if err != nil || result.Result.Execution == nil || len(result.Result.Recordset.Rows) != 1 {
		t.Fatalf("parameterized saved query: %+v %v", result, err)
	}
	_, _, _, inputs, err := service.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, request.QueryID, request.Environment, *result.Result.Execution)
	if err != nil || inputs["invoice_id"].Scalar == nil || inputs["invoice_id"].Scalar.Str != "7" {
		t.Fatalf("retained server-accepted input: %+v %v", inputs, err)
	}
	badRef := *result.Result.Execution
	badRef.ProjectID = "foreign-project"
	if _, _, _, _, err := service.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, request.QueryID, request.Environment, badRef); !errors.Is(err, ErrDetectiveSnapshot) {
		t.Fatalf("foreign execution ref read: %v", err)
	}
	if _, _, _, _, err := service.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, "detective/absent-query", request.Environment, *result.Result.Execution); !errors.Is(err, ErrDetectiveSnapshot) {
		t.Fatalf("absent source query read: %v", err)
	}
	validators := detective.QueryValidators{QueryID: request.QueryID, Validators: []detective.Validator{{ID: "invoice-total-present", Scope: "row", Kind: "non-null", Severity: "error", Field: "invoice_total"}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "parameterized-query-validators", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-query-validators", QueryValidators: &validators}}); err != nil {
		t.Fatal(err)
	}
	value := apicontract.NewIntegerValue("7")
	input := detective.InputValue{Scalar: &value}
	fresh, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "fresh-parameterized-validators", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-query-validators", QueryID: request.QueryID, Environment: "demo", Inputs: map[string]detective.InputValue{"invoice_id": input}}})
	if err != nil || fresh.Run == nil || fresh.Run.Kind != "query-validators" || len(fresh.Run.InputNames) != 1 || fresh.Run.InputNames[0] != "invoice_id" {
		t.Fatalf("fresh query Validators: %+v %v", fresh.Run, err)
	}
	if fresh.Run.Steps[0].Execution == nil || *fresh.Run.Steps[0].Execution == *result.Result.Execution {
		t.Fatal("fresh validation did not get its own server-issued query receipt")
	}
	caseValue := detective.Case{ID: "invoice-seven-cohort", Title: "Invoice seven", Context: map[string]detective.InputValue{"invoice_id": input}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "invoice-seven-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &caseValue}}); err != nil {
		t.Fatal(err)
	}
	wrong := apicontract.NewIntegerValue("99")
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "wrong-case-scalar", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-query-validators", QueryID: request.QueryID, CaseID: caseValue.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"invoice_id": {Scalar: &wrong}}}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("foreign scalar binding accepted for Case: %v", err)
	}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "right-case-scalar", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-query-validators", QueryID: request.QueryID, CaseID: caseValue.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"invoice_id": input}}}); err != nil {
		t.Fatalf("matching Case scalar rejected: %v", err)
	}
	var original models4datatug.DetectiveQuerySnapshot
	if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveQuerySnapshotsCollection, result.Result.Execution.ExecutionID)
		if err := tx.Get(txCtx, r); err != nil {
			return err
		}
		return json.Unmarshal(doc.Payload, &original)
	}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name         string
		mutate       func(*models4datatug.DetectiveQuerySnapshot)
		corruptInput bool
	}{
		{name: "forged-fingerprint", mutate: func(snapshot *models4datatug.DetectiveQuerySnapshot) { snapshot.Fingerprint = "forged" }},
		{name: "invalid-retained-input", corruptInput: true},
		{name: "foreign-actor", mutate: func(snapshot *models4datatug.DetectiveQuerySnapshot) { snapshot.ActorID = "other" }},
		{name: "expired", mutate: func(snapshot *models4datatug.DetectiveQuerySnapshot) { snapshot.ExpiresAt = snapshot.CreatedAt }},
	} {
		t.Run(test.name, func(t *testing.T) {
			altered := original
			if test.mutate != nil {
				test.mutate(&altered)
			}
			if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
				r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveQuerySnapshotsCollection, result.Result.Execution.ExecutionID)
				if err := tx.Get(txCtx, r); err != nil {
					return err
				}
				encoded, err := json.Marshal(altered)
				if err != nil {
					return err
				}
				if test.corruptInput {
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(encoded, &fields); err != nil {
						return err
					}
					fields["inputs"] = json.RawMessage(`{"invoice_id":{"scalar":{"type":"invalid"}}}`)
					encoded, err = json.Marshal(fields)
					if err != nil {
						return err
					}
				}
				doc.Payload = encoded
				return tx.Set(txCtx, r)
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, _, _, err := service.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, request.QueryID, request.Environment, *result.Result.Execution); !errors.Is(err, ErrDetectiveSnapshot) {
				t.Fatalf("tampered exact receipt accepted: %v", err)
			}
		})
	}
}

func TestHostedCaseInputCohortNeverAcceptsChangedSetsOrRanges(t *testing.T) {
	set, err := apicontract.NewTypedValueSet(apicontract.NewIntegerValue("1"), apicontract.NewIntegerValue("7"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := apicontract.NewTypedValueSet(apicontract.NewIntegerValue("1"), apicontract.NewIntegerValue("8"))
	if err != nil {
		t.Fatal(err)
	}
	contextValues := map[string]detective.InputValue{"invoice_ids": {Set: &set}, "note": {Scalar: func() *apicontract.TypedValue { v := apicontract.NewStringValue("reviewed"); return &v }()}}
	schema := []detective.Input{{Name: "invoice_ids", Type: "integer", Cardinality: "set", Required: true}}
	merged, err := caseBoundCheckInputs(schema, map[string]detective.InputValue{"invoice_ids": {Set: &set}}, contextValues)
	if err != nil || merged["invoice_ids"].Set == nil || len(merged) != 1 {
		t.Fatalf("matching Case cohort: %+v %v", merged, err)
	}
	if err := caseCohortMatchesInputs(contextValues, merged); err != nil {
		t.Fatalf("matching snapshot cohort rejected: %v", err)
	}
	if _, err := caseBoundCheckInputs(schema, map[string]detective.InputValue{"invoice_ids": {Set: &other}}, contextValues); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("changed set accepted: %v", err)
	}
	if _, err := caseBoundCheckInputs(nil, nil, contextValues); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unbound Case set accepted: %v", err)
	}
	if err := caseCohortMatchesInputs(contextValues, map[string]detective.InputValue{"invoice_ids": {Set: &other}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("foreign execution cohort accepted: %v", err)
	}
	dateRange := detective.ValueRange{Type: "range", Start: detective.Value(apicontract.NewDateValue("2026-10-01")), End: detective.Value(apicontract.NewDateValue("2026-10-31"))}
	changedRange := dateRange
	changedRange.End = detective.Value(apicontract.NewDateValue("2026-11-01"))
	rangeContext := map[string]detective.InputValue{"invoice_dates": {Range: &dateRange}}
	rangeSchema := []detective.Input{{Name: "invoice_dates", Type: "date", Cardinality: "range", Required: true}}
	if _, err := caseBoundCheckInputs(rangeSchema, map[string]detective.InputValue{"invoice_dates": {Range: &changedRange}}, rangeContext); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("changed range accepted: %v", err)
	}
	if err := caseCohortMatchesInputs(rangeContext, map[string]detective.InputValue{"invoice_dates": {Range: &changedRange}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("foreign execution range accepted: %v", err)
	}
	scalar := apicontract.NewIntegerValue("7")
	otherScalar := apicontract.NewIntegerValue("99")
	if err := caseCohortMatchesInputs(map[string]detective.InputValue{"invoice_id": {Scalar: &scalar}}, map[string]detective.InputValue{"invoice_id": {Scalar: &otherScalar}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("foreign scalar overlay accepted: %v", err)
	}
	if err := caseCohortMatchesInputs(contextValues, map[string]detective.InputValue{}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("omitted set cohort accepted: %v", err)
	}
	if err := caseCohortMatchesInputs(rangeContext, map[string]detective.InputValue{}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("omitted range cohort accepted: %v", err)
	}
	if err := caseCohortMatchesInputs(map[string]detective.InputValue{"invoice_id": {Scalar: &scalar}}, map[string]detective.InputValue{}); err != nil {
		t.Fatalf("omitted scalar context rejected: %v", err)
	}
}

func TestHostedOrdinaryQueryRejectsInvalidBindingsBeforeExecution(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	executor := &detectiveFixtureExecutor{}
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "query-binding-demo"})
	if err != nil {
		t.Fatal(err)
	}
	base := HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, QueryID: "detective/invoice-detail", Environment: "demo"}
	integer := apicontract.NewIntegerValue("7")
	stringValue := apicontract.NewStringValue("7")
	set, err := apicontract.NewTypedValueSet(integer)
	if err != nil {
		t.Fatal(err)
	}
	requests := []struct {
		name   string
		mutate func(*HostedQueryRunRequest)
	}{
		{"missing-required", func(*HostedQueryRunRequest) {}},
		{"unknown-parameter", func(r *HostedQueryRunRequest) {
			r.Inputs = map[string]apicontract.TypedValueOrSet{"other": apicontract.ScalarValue(integer)}
		}},
		{"wrong-type", func(r *HostedQueryRunRequest) {
			r.Inputs = map[string]apicontract.TypedValueOrSet{"invoice_id": apicontract.ScalarValue(stringValue)}
		}},
		{"wrong-cardinality", func(r *HostedQueryRunRequest) {
			r.Inputs = map[string]apicontract.TypedValueOrSet{"invoice_id": {Set: &set}}
		}},
		{"invalid-scalar", func(r *HostedQueryRunRequest) {
			r.Inputs = map[string]apicontract.TypedValueOrSet{"invoice_id": {Scalar: &apicontract.TypedValue{Type: "invalid"}}}
		}},
		{"invalid-environment", func(r *HostedQueryRunRequest) { r.Environment = "outside" }},
		{"invalid-query", func(r *HostedQueryRunRequest) { r.QueryID = "../invoice-detail" }},
		{"invalid-operation", func(r *HostedQueryRunRequest) { r.OperationID = "../bad" }},
	}
	for i, test := range requests {
		t.Run(test.name, func(t *testing.T) {
			request := base
			request.OperationID = "invalid-query-" + string(rune('a'+i))
			test.mutate(&request)
			if _, err := service.RunSavedQuery(ctx, "actor", request); err == nil {
				t.Fatalf("invalid binding accepted: %+v", request)
			}
		})
	}
	if executor.calls != 0 {
		t.Fatalf("source executed for rejected query: %d", executor.calls)
	}
	valid := base
	valid.OperationID = "valid-query-after-rejects"
	valid.Inputs = map[string]apicontract.TypedValueOrSet{"invoice_id": apicontract.ScalarValue(integer)}
	if _, err := service.RunSavedQuery(ctx, "actor", valid); err != nil || executor.calls != 1 {
		t.Fatalf("valid query after rejects: calls=%d err=%v", executor.calls, err)
	}
}

func TestHostedOrdinaryQueryNeverTurnsFailedExecutionIntoEvidence(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	executor := &adverseQueryExecutor{}
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "query-failure-demo"})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"source-error", "wrong-revision", "malformed-result"} {
		t.Run(mode, func(t *testing.T) {
			executor.mode = mode
			before := executor.calls
			request := HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "query-failure-" + mode, QueryID: "detective/invoice-list", Environment: "demo"}
			if _, err := service.RunSavedQuery(ctx, "actor", request); err == nil {
				t.Fatal("failed source became a successful execution")
			}
			if executor.calls != before+1 {
				t.Fatalf("expected one source attempt, got %d", executor.calls-before)
			}
			if _, err := service.RunSavedQuery(ctx, "actor", request); err == nil || executor.calls != before+1 {
				t.Fatalf("failed execution retried within lease or completed: calls=%d err=%v", executor.calls-before, err)
			}
		})
	}
}

func TestCaseBoundCheckInputsMergesDefaultsWithoutMutatingCaller(t *testing.T) {
	manual := apicontract.NewStringValue("manual")
	bound := apicontract.NewIntegerValue("7")
	supplied := map[string]detective.InputValue{"note": {Scalar: &manual}}
	contextValues := map[string]detective.InputValue{"invoice_id": {Scalar: &bound}, "irrelevant": {Scalar: &manual}}
	merged, err := caseBoundCheckInputs([]detective.Input{{Name: "invoice_id", Type: "integer", Cardinality: "scalar"}}, supplied, contextValues)
	if err != nil || len(merged) != 2 || !reflect.DeepEqual(merged["invoice_id"], contextValues["invoice_id"]) || !reflect.DeepEqual(merged["note"], supplied["note"]) {
		t.Fatalf("Case default and manual input were not preserved: %+v %v", merged, err)
	}
	delete(merged, "note")
	if len(supplied) != 1 || len(contextValues) != 2 {
		t.Fatal("merged map aliases caller-owned inputs")
	}
}
