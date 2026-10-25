package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type detectiveDemoSpace struct{ id string }

type detectiveFixtureExecutor struct{ calls int }

func (e *detectiveFixtureExecutor) ExecuteSavedQuery(_ context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	e.calls++
	result := apicontract.Result{Recordset: apicontract.Recordset{Columns: []apicontract.Column{{Name: "CustomerId", Type: "integer"}}, Rows: [][]apicontract.TypedValue{{apicontract.NewIntegerValue("7")}}}, Limitations: []apicontract.Limitation{}, BindingsApplied: []apicontract.Binding{}, Provenance: apicontract.Provenance{Source: "fixture://admitted", QueryID: request.QueryID, Mode: apicontract.ProvenanceModeLive, ObservedAt: time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC).Format(time.RFC3339), ExecutionProfile: apicontract.ExecutionProfileProtected}, Execution: &apicontract.ExecutionRef{StoreID: "firestore", ProjectID: request.ProjectID, ExecutionID: "fixture-execution"}}
	encoded, err := json.Marshal(result)
	return HostedSavedQueryResult{ResultJSON: encoded, Revision: request.Revision, Fingerprint: "fixture-fingerprint"}, err
}

func (d detectiveDemoSpace) EnsurePersonalSpace(_ context.Context, _ string) (PersonalAccount, error) {
	return PersonalAccount{ID: d.id, Title: "Personal"}, nil
}

func TestHostedDemoExecutorRejectsUnadmittedOrUnconfiguredOrigin(t *testing.T) {
	queries := embeddedDemoQueries()
	query := queries[0]
	request := HostedSavedQueryExecution{QueryID: "detective/" + query.ID}
	if _, err := (*HostedDemoExecutor)(nil).ExecuteSavedQuery(context.Background(), request); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("missing saved definition: %v", err)
	}
	encode := func() {
		t.Helper()
		var err error
		request.QueryJSON, err = json.Marshal(query)
		if err != nil {
			t.Fatal(err)
		}
	}
	encode()
	if _, err := (*HostedDemoExecutor)(nil).ExecuteSavedQuery(context.Background(), request); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("unconfigured embedded source: %v", err)
	}
	query.Federation.OVDBBaseURL = "https://demodb.dev/ovdb"
	encode()
	if _, err := (&HostedDemoExecutor{}).ExecuteSavedQuery(context.Background(), request); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("unconfigured public source: %v", err)
	}
	if _, err := (&HostedDemoExecutor{Public: &HostedOVDBExecutor{Origin: "https://other.example/ovdb"}}).ExecuteSavedQuery(context.Background(), request); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("mismatched public source: %v", err)
	}
	query.Federation.OVDBBaseURL = "https://unadmitted.example/ovdb"
	encode()
	if _, err := (&HostedDemoExecutor{}).ExecuteSavedQuery(context.Background(), request); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unknown source origin: %v", err)
	}
}

func TestPinnedDemoQueriesHaveOnlyAdmittedPublicSources(t *testing.T) {
	queries, err := loadAdmittedDemoQueries()
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) == 0 {
		t.Fatal("no admitted public query")
	}
	for _, query := range queries {
		if query.Federation == nil || (query.Federation.OVDBBaseURL != "https://demodb.dev/ovdb" && query.Federation.OVDBBaseURL != HostedEmbeddedDemoOrigin) || len(query.Targets) != 0 || query.Text == "" {
			t.Fatalf("unadmitted query %s/%s", query.FolderPath, query.ID)
		}
	}
}

func TestHostedDemoNestedChecksRespectCaseInvoiceSet(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(func() time.Time { return time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC) })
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
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "nested-demo"})
	if err != nil {
		t.Fatal(err)
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Checks) != 5 || len(state.Scenarios) != 1 {
		t.Fatalf("seeded catalog checks=%d scenarios=%d: %v", len(state.Checks), len(state.Scenarios), err)
	}
	standalone, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "run-all-ten", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"}})
	if err != nil || standalone.Run == nil {
		t.Fatalf("standalone: %v", err)
	}
	if standalone.Run.Outcome != "fail" || len(standalone.Run.Steps) != 1 || standalone.Run.Steps[0].RowCount != 10 {
		t.Fatalf("ten invoices: %+v", standalone.Run)
	}
	if got := failingInvoiceRows(standalone.Run.Steps[0].Validators); !reflect.DeepEqual(got, []int{6, 8, 9}) {
		t.Fatalf("standalone failed rows=%v", got)
	}
	values := make([]apicontract.TypedValue, 0, 7)
	for i := 1; i <= 7; i++ {
		values = append(values, apicontract.NewIntegerValue(strconv.Itoa(i)))
	}
	set, err := apicontract.NewTypedValueSet(values...)
	if err != nil {
		t.Fatal(err)
	}
	caseInput := detective.InputValue{Set: &set}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case-seven", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "case-seven", Title: "Seven pasted invoices", Context: map[string]detective.InputValue{"invoice_ids": caseInput}}}})
	if err != nil || created.Case == nil {
		t.Fatalf("Case: %v", err)
	}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "wrong-all-ten", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", CaseID: created.Case.ID, Environment: "demo"}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unbound standalone Check: %v", err)
	}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "wrong-all-ten-attach", IfMatch: created.Case.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "append-event", CaseID: created.Case.ID, Event: &detective.CaseEvent{Type: "link-evidence", Ref: standalone.Run.ID}}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unbound standalone run attached to seven-invoice Case: %v", err)
	}
	seven, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "run-case-seven", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-case-set", CaseID: created.Case.ID, Environment: "demo"}})
	if err != nil || seven.Run == nil {
		t.Fatalf("Case Check: %v", err)
	}
	if seven.Run.Outcome != "fail" || seven.Run.Steps[0].RowCount != 7 {
		t.Fatalf("Case count: %+v", seven.Run)
	}
	if got := failingInvoiceRows(seven.Run.Steps[0].Validators); !reflect.DeepEqual(got, []int{6}) {
		t.Fatalf("Case failed rows=%v", got)
	}
}

func failingInvoiceRows(validators []detective.ValidationResult) []int {
	var result []int
	for _, item := range validators {
		if item.ValidatorID == "each-invoice" && item.Outcome == "fail" && item.RowIndex != nil {
			result = append(result, *item.RowIndex)
		}
	}
	return result
}

func TestHostedDemoCasePersistsAndIsIsolated(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "demo-1"})
	if err != nil {
		t.Fatal(err)
	}
	if ref.StoreID != models4datatug.FirestoreStoreID || ref.SpaceID != "space" || ref.ProjectID == "" {
		t.Fatalf("demo ref %+v", ref)
	}
	other, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "demo-1", SpaceID: "space"})
	if err != nil || other != ref {
		t.Fatalf("demo replay %+v, %v", other, err)
	}
	resumed, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "demo-new-receipt", SpaceID: "space"})
	if err != nil || resumed != ref {
		t.Fatalf("existing admitted project could not issue a fresh operation receipt: %+v %v", resumed, err)
	}
	if _, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "demo-2", SpaceID: "foreign"}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign hint: %v", err)
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || !state.Capabilities.CanWrite || len(state.Environments) == 0 {
		t.Fatalf("state %+v, %v", state.Capabilities, err)
	}
	if len(state.Runs) != 0 || len(state.Cases) != 0 {
		t.Fatalf("unexpected demo history %+v", state)
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case-op-1", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "case-1", Title: "Investigate invoices"}}}
	created, err := service.Action(ctx, "actor", request)
	if err != nil || created.Case == nil || created.Case.Version != 1 {
		t.Fatalf("create case %+v, %v", created, err)
	}
	replayed, err := service.Action(ctx, "actor", request)
	if err != nil || replayed.Case == nil || replayed.Case.Version != created.Case.Version {
		t.Fatalf("replay case %+v, %v", replayed, err)
	}
	changed := request
	changed.Case = &detective.Case{ID: "case-1", Title: "Different payload"}
	if _, err := service.Action(ctx, "actor", changed); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("same operation with changed payload: %v", err)
	}
	closing := *created.Case
	closing.Status, closing.ClosureReason = "closed", "Reconciled the invoice mismatch"
	closed, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case-close-1", IfMatch: created.Case.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &closing}})
	if err != nil || closed.Case == nil || closed.Case.Status != "closed" || closed.Case.Version != 2 {
		t.Fatalf("close case %+v, %v", closed, err)
	}
	stale := closing
	stale.Title = "Stale edit"
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case-stale-1", IfMatch: 1, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &stale}}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("stale case edit: %v", err)
	}
	reopening := *closed.Case
	reopening.Status = "active"
	reopened, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case-reopen-1", IfMatch: closed.Case.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &reopening}})
	if err != nil || reopened.Case == nil || reopened.Case.Status != "active" || reopened.Case.Version != 3 {
		t.Fatalf("reopen case %+v, %v", reopened, err)
	}
	state, err = service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Cases) != 1 || state.Cases[0].ID != "case-1" {
		t.Fatalf("reloaded cases %+v, %v", state.Cases, err)
	}
	page, err := service.CaseEvents(ctx, "actor", ref.SpaceID, ref.ProjectID, "case-1", 0)
	if err != nil || len(page.Events) != 3 || page.Events[0].Type != "created" || page.Events[1].Type != "closed" || page.Events[2].Type != "reopened" {
		t.Fatalf("case events %+v, %v", page, err)
	}
	if _, err := service.State(ctx, "second-actor", ref.SpaceID, ref.ProjectID, ""); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("other actor read demo: %v", err)
	}
}

func TestHostedDemoReplayRejectsMissingAdmission(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	request := DetectiveDemoProjectRequest{OperationID: "demo-admission-proof"}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", request)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDemoAdmissionRecord(ref.SpaceID, ref.ProjectID)
		return tx.Delete(txCtx, r.Key())
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateOrResumeDemo(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("receipt replay accepted project without admission: %v", err)
	}
}

func TestHostedDemoCheckRunLinksCaseAndReplaysReceipt(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	executor := new(detectiveFixtureExecutor)
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "demo-run-1"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case-run-1", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "case-run", Title: "Customer review"}}})
	if err != nil {
		t.Fatal(err)
	}
	check := detective.Check{ID: "customer-check", Title: "Customer ID present", Steps: []detective.Step{{ID: "customer-query", Kind: "query", QueryID: "hosted/chinook-customer-preview", Validators: []detective.Validator{{ID: "customer-present", Kind: "non-null", Scope: "row", Severity: "error", Field: "CustomerId"}}}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "save-check-1", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &check}}); err != nil {
		t.Fatal(err)
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "run-check-1", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: check.ID, CaseID: created.Case.ID, Environment: "demo"}}
	run, err := service.Action(ctx, "actor", request)
	if err != nil || run.Run == nil || run.Run.Outcome != "pass" || run.Run.ExecutionStatus != "completed" {
		t.Fatalf("run %+v: %v", run, err)
	}
	replay, err := service.Action(ctx, "actor", request)
	if err != nil || replay.Run == nil || replay.Run.ID != run.Run.ID || executor.calls != 1 {
		t.Fatalf("run retry %+v; calls=%d; err=%v", replay, executor.calls, err)
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Runs) != 1 || len(state.Cases) != 1 || state.Cases[0].Version != 2 {
		t.Fatalf("reload %+v: %v", state, err)
	}
	linked := state.Cases[0].RunRefs
	if len(linked) != 1 || linked[0] != run.Run.ID {
		t.Fatalf("case evidence %+v", linked)
	}
	page, err := service.CaseEvents(ctx, "actor", ref.SpaceID, ref.ProjectID, created.Case.ID, 0)
	if err != nil || len(page.Events) != 2 || page.Events[1].Type != "check-run" {
		t.Fatalf("case events %+v: %v", page, err)
	}
}

func TestHostedOrdinaryQueryRetainsActorBoundSnapshot(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	executor := new(detectiveFixtureExecutor)
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "demo-query-1"})
	if err != nil {
		t.Fatal(err)
	}
	request := HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "ordinary-1", QueryID: "hosted/chinook-customer-preview", Environment: "demo"}
	first, err := service.RunSavedQuery(ctx, "actor", request)
	if err != nil || first.Result.Execution == nil || first.QueryRevision == "" || first.ResultFingerprint == "" {
		t.Fatalf("first query %+v: %v", first, err)
	}
	again, err := service.RunSavedQuery(ctx, "actor", request)
	if err != nil || again.Result.Execution == nil || *again.Result.Execution != *first.Result.Execution || executor.calls != 1 {
		t.Fatalf("retry %+v calls=%d: %v", again, executor.calls, err)
	}
	got, revision, fingerprint, _, err := service.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, request.QueryID, request.Environment, *first.Result.Execution)
	if err != nil || revision != first.QueryRevision || fingerprint != first.ResultFingerprint || len(got.Recordset.Rows) != 1 {
		t.Fatalf("snapshot %+v rev=%s fingerprint=%s: %v", got, revision, fingerprint, err)
	}
	validators := detective.QueryValidators{QueryID: request.QueryID, Validators: []detective.Validator{{ID: "present", Kind: "non-null", Scope: "row", Severity: "error", Field: "CustomerId"}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "validators-1", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-query-validators", QueryValidators: &validators}}); err != nil {
		t.Fatal(err)
	}
	overlay, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "overlay-1", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-query-validators", QueryID: request.QueryID, Environment: request.Environment, Execution: first.Result.Execution}})
	if err != nil || overlay.Run == nil || overlay.Run.Outcome != "pass" || executor.calls != 1 {
		t.Fatalf("same-execution overlay %+v calls=%d: %v", overlay, executor.calls, err)
	}
	if len(overlay.Run.Steps) == 0 || overlay.Run.Steps[0].Execution == nil || *overlay.Run.Steps[0].Execution != *first.Result.Execution {
		t.Fatalf("overlay root step lost displayed execution: %+v", overlay.Run)
	}
	createdCase, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "query-scenario-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "query-scenario-case", Title: "Review ordinary query"}}})
	if err != nil || createdCase.Case == nil {
		t.Fatalf("case: %v", err)
	}
	scenario := detective.Scenario{ID: "review-invoices", Title: "Review invoices", Steps: []detective.ScenarioStep{{ID: "open-query", Kind: "query", Ref: request.QueryID}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "query-scenario-save", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-scenario", Scenario: &scenario}}); err != nil {
		t.Fatal(err)
	}
	application, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "query-scenario-apply", IfMatch: createdCase.Case.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "apply-scenario", CaseID: createdCase.Case.ID, ScenarioID: scenario.ID, ApplicationID: "review-1"}})
	if err != nil || application.Case == nil {
		t.Fatalf("application: %v", err)
	}
	completed, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "query-scenario-complete", IfMatch: application.Case.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "record-scenario-step", CaseID: createdCase.Case.ID, ApplicationID: "review-1", StepID: "open-query", StepStatus: "completed", QueryID: request.QueryID, Environment: request.Environment, Execution: first.Result.Execution}})
	if err != nil || completed.Case == nil || len(completed.Case.ScenarioApplications) != 1 || completed.Case.ScenarioApplications[0].Steps[0].EvidenceOutcome != "unknown" || completed.Case.ScenarioApplications[0].Steps[0].Execution == nil {
		t.Fatalf("ordinary query procedural receipt %+v: %v", completed, err)
	}
	clientInputs := map[string]detective.InputValue{"forged": {Scalar: func() *apicontract.TypedValue { v := apicontract.NewIntegerValue("9"); return &v }()}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "overlay-forged-1", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-query-validators", QueryID: request.QueryID, Environment: request.Environment, Execution: first.Result.Execution, Inputs: clientInputs}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("client-reported overlay inputs: %v", err)
	}
	if _, _, _, _, err := service.readAuthorizedSnapshot(ctx, "second-actor", ref.SpaceID, ref.ProjectID, request.QueryID, request.Environment, *first.Result.Execution); err == nil {
		t.Fatal("other actor read snapshot")
	}
	if _, _, _, _, err := service.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, request.QueryID, "other-env", *first.Result.Execution); err == nil {
		t.Fatal("different environment read snapshot")
	}
	service.now = func() time.Time { return time.Now().Add(hostedSnapshotTTL + time.Minute) }
	if _, _, _, _, err := service.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, request.QueryID, request.Environment, *first.Result.Execution); !errors.Is(err, ErrDetectiveSnapshot) {
		t.Fatalf("expired snapshot: %v", err)
	}
}

type failNthInsertTx struct {
	dal.ReadwriteTransaction
	targetCall  int
	currentCall int
	err         error
}

func (f *failNthInsertTx) Set(ctx context.Context, r record.Record) error {
	f.currentCall++
	if f.currentCall == f.targetCall {
		return f.err
	}
	return f.ReadwriteTransaction.Set(ctx, r)
}

func (f *failNthInsertTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	f.currentCall++
	if f.currentCall == f.targetCall {
		return f.err
	}
	return f.ReadwriteTransaction.Insert(ctx, r, options...)
}

func TestWriteDemoDetectiveDefinitions_Errors(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	want := errors.New("simulated insert error")

	// Fail on 1st check write
	err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		failing := &failNthInsertTx{ReadwriteTransaction: tx, targetCall: 1, err: want}
		return writeDemoDetectiveDefinitions(txCtx, failing, "s", "p", "a", time.Now().UTC())
	})
	if !errors.Is(err, want) {
		t.Fatalf("expected error %v, got %v", want, err)
	}

	// Fail on 6th write (the scenario)
	err = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		failing := &failNthInsertTx{ReadwriteTransaction: tx, targetCall: 6, err: want}
		return writeDemoDetectiveDefinitions(txCtx, failing, "s", "p", "a", time.Now().UTC())
	})
	if !errors.Is(err, want) {
		t.Fatalf("expected error %v, got %v", want, err)
	}
}

func TestDetectiveDemo_LoadAdmittedDemoQueries_Errors(t *testing.T) {
	orig := demoProjectFiles
	t.Cleanup(func() { demoProjectFiles = orig })

	// 1. Files load error
	demoProjectFiles = func(folder string) (map[string][]byte, error) {
		return nil, errors.New("failed")
	}
	if _, err := loadAdmittedDemoQueries(); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on files error, got %v", err)
	}

	// 2. Query JSON unmarshal error
	demoProjectFiles = func(folder string) (map[string][]byte, error) {
		return map[string][]byte{
			"datatug/queries/bad.query.json": []byte("invalid json"),
		}, nil
	}
	if _, err := loadAdmittedDemoQueries(); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on bad json, got %v", err)
	}

	// 3. Mismatched body extension (.query.sql missing)
	defJSON, _ := json.Marshal(datatug.QueryDef{
		Type:       datatug.QueryTypeSQL,
		Federation: &datatug.QueryFederation{OVDBBaseURL: "https://demodb.dev/ovdb"},
	})
	demoProjectFiles = func(folder string) (map[string][]byte, error) {
		return map[string][]byte{
			"datatug/queries/missing_body.query.json": defJSON,
		}, nil
	}
	if _, err := loadAdmittedDemoQueries(); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on missing body, got %v", err)
	}

	// 4. Empty body content
	demoProjectFiles = func(folder string) (map[string][]byte, error) {
		return map[string][]byte{
			"datatug/queries/empty_body.query.json": defJSON,
			"datatug/queries/empty_body.query.sql":  []byte(""),
		}, nil
	}
	if _, err := loadAdmittedDemoQueries(); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on empty body, got %v", err)
	}

	// 5. Query validation error (invalid query ID or text)
	badDefJSON, _ := json.Marshal(datatug.QueryDef{
		Type:       "unsupported-type",
		Federation: &datatug.QueryFederation{OVDBBaseURL: "https://demodb.dev/ovdb"},
	})
	demoProjectFiles = func(folder string) (map[string][]byte, error) {
		return map[string][]byte{
			"datatug/queries/bad_query.query.json":             badDefJSON,
			"datatug/queries/bad_query.query.unsupported-type": []byte("SELECT 1"),
		}, nil
	}
	if _, err := loadAdmittedDemoQueries(); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on invalid query, got %v", err)
	}

	// 6. Over catalog limit (> 200)
	tooManyFiles := make(map[string][]byte)
	for i := 0; i < 205; i++ {
		name := fmt.Sprintf("q%03d", i)
		qDef := datatug.QueryDef{
			ID:         name,
			Title:      "Query " + name,
			Type:       datatug.QueryTypeSQL,
			Text:       "SELECT 1",
			Federation: &datatug.QueryFederation{OVDBBaseURL: "https://demodb.dev/ovdb"},
		}
		qBytes, _ := json.Marshal(qDef)
		tooManyFiles[fmt.Sprintf("datatug/queries/%s.query.json", name)] = qBytes
		tooManyFiles[fmt.Sprintf("datatug/queries/%s.query.sql", name)] = []byte("SELECT 1")
	}
	demoProjectFiles = func(folder string) (map[string][]byte, error) {
		return tooManyFiles, nil
	}
	if _, err := loadAdmittedDemoQueries(); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on over catalog limit, got %v", err)
	}

	// 7. CreateOrResumeDemo fails when loadAdmittedDemoQueries fails
	demoProjectFiles = func(folder string) (map[string][]byte, error) {
		return nil, errors.New("load fail")
	}
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{})
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op-load-fail"}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on CreateOrResumeDemo load failure, got %v", err)
	}
}

type failingEnsureSpace struct {
	err error
	id  string
}

func (f failingEnsureSpace) EnsurePersonalSpace(context.Context, string) (PersonalAccount, error) {
	return PersonalAccount{ID: f.id}, f.err
}

func TestDetectiveDemo_CreateOrResumeDemo_EdgeCases(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Nil service
	if _, err := (*DetectiveService)(nil).CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op"}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on nil service, got %v", err)
	}

	// 2. Invalid inputs
	if _, err := service.CreateOrResumeDemo(context.Background(), "", DetectiveDemoProjectRequest{OperationID: "op"}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on empty actor, got %v", err)
	}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "bad ID!"}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on bad opID, got %v", err)
	}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op", SpaceID: "bad space!"}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on bad spaceID, got %v", err)
	}

	// 3. EnsurePersonalSpace errors
	service.demoSpace = failingEnsureSpace{err: errors.New("space fail")}
	service.demoAuthority = &sharedAuthority{}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op"}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized on EnsurePersonalSpace error, got %v", err)
	}
	service.demoSpace = failingEnsureSpace{id: "bad space with spaces!"}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op"}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized on invalid space id, got %v", err)
	}
	service.demoSpace = failingEnsureSpace{id: "space"}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op", SpaceID: "other-space"}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized on mismatched space, got %v", err)
	}

	// 4. demoAuthority.PrepareSharedProjectCreate error
	service.demoAuthority = &sharedAuthority{prepare: func(b SharedProjectCreateBinding) (PreparedSharedProjectCreate, error) {
		return PreparedSharedProjectCreate{}, errors.New("prepare fail")
	}}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op"}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized on prepare error, got %v", err)
	}

	// 5. observedAt zero / before issuedAt
	service.demoAuthority = &sharedAuthority{}
	service.now = func() time.Time { return time.Time{} }
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op"}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on zero now, got %v", err)
	}
	service.now = func() time.Time { return sharedTestTime.Add(-time.Hour) }
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op"}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on now before issued, got %v", err)
	}
	service.now = func() time.Time { return sharedTestTime }

	// 6. ValidateSharedProjectCreateInTransaction error
	service.demoAuthority = &sharedAuthority{check: func(context.Context, dal.ReadwriteTransaction, SharedProjectCreateBinding, time.Time) error {
		return errors.New("check fail")
	}}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op"}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized on validate error, got %v", err)
	}
	service.demoAuthority = &sharedAuthority{}

	// 7. Successful creation, then replay mismatch & project/admission existing states
	ref, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op-demo-replay"})
	if err != nil {
		t.Fatalf("create demo failed: %v", err)
	}

	// 7a. Corrupt receipt to cause conflict on replay (line 94)
	rRecord, rReceipt := models4datatug.NewDetectiveDemoCreateReceiptRecord("space", ref.ProjectID, "actor", "op-demo-replay")
	err = service.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Get(ctx, rRecord); err != nil {
			return err
		}
		rReceipt.ActorID = "other-actor"
		return tx.Set(ctx, rRecord)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op-demo-replay"}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on corrupted receipt, got %v", err)
	}

	// 7b. Delete receipt: projectRecord exists, but admissionRecord is deleted -> ErrDetectiveConflict (line 105)
	err = service.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		admRec, _ := models4datatug.NewDetectiveDemoAdmissionRecord("space", ref.ProjectID)
		_ = tx.Delete(ctx, rRecord.Key())
		return tx.Delete(ctx, admRec.Key())
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op-demo-replay"}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on project without admission, got %v", err)
	}

	// 7c. Delete projectRecord: admissionRecord exists, but projectRecord does not -> ErrDetectiveConflict (line 114)
	err = service.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		projRec, _ := models4datatug.NewSharedLinkedProjectRecord("space", ref.ProjectID)
		admRec, adm := models4datatug.NewDetectiveDemoAdmissionRecord("space", ref.ProjectID)
		adm.Version = 1
		adm.SpaceID, adm.ProjectID, adm.ActorID = "space", ref.ProjectID, "actor"
		_ = tx.Set(ctx, admRec)
		return tx.Delete(ctx, projRec.Key())
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "op-demo-replay"}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on admission without project, got %v", err)
	}
}

func TestDetectiveDemoCreateDatabaseFaults(t *testing.T) {
	cases := []struct {
		name       string
		failGet    int
		failInsert int
		failSet    int
		failUpdate int
	}{
		{name: "receipt get", failGet: 1},
		{name: "project get", failGet: 2},
		{name: "admission get", failGet: 3},
		{name: "project insert", failInsert: 1},
		{name: "admission insert", failInsert: 2},
		{name: "query insert", failInsert: 3},
		{name: "definitions set", failSet: 1},
		{name: "contact update", failUpdate: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base, project := sharedProjectQueryServiceFixture(t)
			faultDB := sharedFaultDB{
				DB: base,
				wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
					return &sharedFaultTx{
						ReadwriteTransaction: tx,
						failGet:              tc.failGet,
						failInsert:           tc.failInsert,
						failSet:              tc.failSet,
						failUpdate:           tc.failUpdate,
					}
				},
			}
			project.db = faultDB
			service, err := NewDetectiveService(project, nil)
			if err != nil {
				t.Fatal(err)
			}
			_ = service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{})
			opID := "op-fault-" + strings.ReplaceAll(tc.name, " ", "-")
			_, err = service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: opID})
			if err == nil {
				t.Fatalf("expected error on %s, got nil", tc.name)
			}
		})
	}
}

func TestHostedDemoResumesProjectSeededFromOlderTemplate(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	request := DetectiveDemoProjectRequest{OperationID: "old-template-1"}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", request)
	if err != nil {
		t.Fatal(err)
	}
	mutateAdmission := func(change func(*models4datatug.DetectiveDemoAdmission)) {
		t.Helper()
		if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			r, admission := models4datatug.NewDetectiveDemoAdmissionRecord(ref.SpaceID, ref.ProjectID)
			if err := tx.Get(txCtx, r); err != nil {
				return err
			}
			change(admission)
			return tx.Set(txCtx, r)
		}); err != nil {
			t.Fatal(err)
		}
	}
	readAdmission := func() models4datatug.DetectiveDemoAdmission {
		t.Helper()
		var got models4datatug.DetectiveDemoAdmission
		if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
			r, admission := models4datatug.NewDetectiveDemoAdmissionRecord(ref.SpaceID, ref.ProjectID)
			if err := tx.Get(txCtx, r); err != nil {
				return err
			}
			got = *admission
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// Simulate a demo seeded before the template was refreshed.
	mutateAdmission(func(a *models4datatug.DetectiveDemoAdmission) {
		a.TemplateCommit = "0000000000000000000000000000000000000001"
		a.CreatedAt = a.CreatedAt.Add(-time.Hour)
	})
	before := readAdmission()
	resumed, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "old-template-2"})
	if err != nil || resumed != ref {
		t.Fatalf("older-template demo must resume with the same ref: %+v %v", resumed, err)
	}
	if replay, err := service.CreateOrResumeDemo(ctx, "actor", request); err != nil || replay != ref {
		t.Fatalf("older-template receipt replay: %+v %v", replay, err)
	}
	if after := readAdmission(); after.TemplateCommit != before.TemplateCommit || !after.CreatedAt.Equal(before.CreatedAt) {
		t.Fatalf("resume must not re-seed or rewrite the admission: %+v -> %+v", before, after)
	}
	// Genuine mismatches still conflict.
	mutateAdmission(func(a *models4datatug.DetectiveDemoAdmission) { a.ActorID = "someone-else" })
	if _, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "old-template-3"}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("foreign admission on resume: %v", err)
	}
	if _, err := service.CreateOrResumeDemo(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("foreign admission on receipt replay: %v", err)
	}
}
