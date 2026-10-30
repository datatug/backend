package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

type caseMutationDuringQueryExecutor struct {
	delegate HostedDetectiveQueryExecutor
	calls    int
	onFirst  func()
}

func TestHostedCompletedRunDoesNotLinkToChangedCaseCohort(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	executor := &caseMutationDuringQueryExecutor{delegate: &HostedDemoExecutor{Embedded: embedded}}
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "cohort-during-run-demo"})
	if err != nil {
		t.Fatal(err)
	}
	expected := apicontract.NewIntegerValue("1")
	check := detective.Check{ID: "cohort-bound-check", Title: "Verify invoice exists", Inputs: []detective.Input{{Name: "invoice_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "invoice", Kind: "query", QueryID: "detective/invoice-detail", Bindings: []detective.Binding{{Input: "invoice_id", FromInput: "invoice_id"}}, Validators: []detective.Validator{{ID: "invoice-exists", Scope: "set", Kind: "row-count", Severity: "error", Expected: &expected}}}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "cohort-bound-check-save", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &check}}); err != nil {
		t.Fatal(err)
	}
	value := apicontract.NewIntegerValue("7")
	caseValue := detective.Case{ID: "cohort-during-run-case", Title: "Invoice seven", Context: map[string]detective.InputValue{"invoice_id": {Scalar: &value}}}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "cohort-run-case-create", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &caseValue}})
	if err != nil || created.Case == nil {
		t.Fatalf("create Case: %+v %v", created, err)
	}
	executor.onFirst = func() {
		changed := *created.Case
		other := apicontract.NewIntegerValue("99")
		changed.Context = map[string]detective.InputValue{"invoice_id": {Scalar: &other}}
		if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "cohort-run-case-update", IfMatch: changed.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &changed}}); err != nil {
			t.Fatalf("change cohort during execution: %v", err)
		}
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "cohort-during-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: check.ID, CaseID: caseValue.ID, Environment: "demo"}}
	completed, err := service.Action(ctx, "actor", request)
	if err != nil || completed.Run == nil || completed.Run.ExecutionStatus != "completed" || completed.CaseLinkStatus != "case-changed" {
		t.Fatalf("changed cohort affected completed run: run=%+v link=%s err=%v", completed.Run, completed.CaseLinkStatus, err)
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Runs) != 1 || state.Runs[0].ID != completed.Run.ID || len(state.Cases) != 1 || len(state.Cases[0].RunRefs) != 0 {
		t.Fatalf("changed Case acquired stale run evidence: %+v %v", state, err)
	}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "cohort-run-stale-attach", IfMatch: state.Cases[0].Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "append-event", CaseID: caseValue.ID, Event: &detective.CaseEvent{Type: "link-evidence", Ref: completed.Run.ID}}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("changed-cohort run linked through manual evidence action: %v", err)
	}
	replay, err := service.Action(ctx, "actor", request)
	if err != nil || replay.CaseLinkStatus != "case-changed" || executor.calls != 1 {
		t.Fatalf("changed cohort retry reexecuted or changed receipt: %+v calls=%d err=%v", replay, executor.calls, err)
	}
}

func (e *caseMutationDuringQueryExecutor) ExecuteSavedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	if e.calls == 0 {
		e.onFirst()
	}
	e.calls++
	return e.delegate.ExecuteSavedQuery(ctx, request)
}

func TestHostedCompletedRunRetainsEvidenceWhenUnverifiedArchiveIsRejected(t *testing.T) {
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
		closed := *created.Case
		closed.Status, closed.ClosureReason = "closed", "Analyst closed while query was running"
		response, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "archive-run-case-close", IfMatch: closed.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &closed}})
		if err != nil || response.Case == nil {
			t.Fatalf("close during execution: %+v %v", response, err)
		}
		archived := *response.Case
		archived.Status = "archived"
		if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "archive-run-case-archive", IfMatch: archived.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &archived}}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
			t.Fatalf("unverified archive during execution: %v", err)
		}
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "archive-during-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: check.ID, CaseID: caseValue.ID, Environment: "demo"}}
	completed, err := service.Action(ctx, "actor", request)
	if err != nil || completed.Run == nil || completed.Run.ExecutionStatus != "completed" || completed.CaseLinkStatus != "linked" || executor.calls != 1 {
		t.Fatalf("completed source evidence lost after Case archival: run=%+v calls=%d err=%v", completed.Run, executor.calls, err)
	}
	replayed, err := service.Action(ctx, "actor", request)
	if err != nil || replayed.Run == nil || replayed.Run.ID != completed.Run.ID || replayed.CaseLinkStatus != "linked" || executor.calls != 1 {
		t.Fatalf("lost-ack replay re-executed source: first=%+v replay=%+v calls=%d err=%v", completed.Run, replayed.Run, executor.calls, err)
	}
	if len(completed.Run.Steps) != 1 || completed.Run.Steps[0].Execution == nil {
		t.Fatalf("completed run lost query execution reference: %+v", completed.Run.Steps)
	}
	if result, _, _, _, err := service.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, "hosted/chinook-customer-preview", "demo", *completed.Run.Steps[0].Execution); err != nil || len(result.Recordset.Rows) != 1 {
		t.Fatalf("completed query evidence not retained: %+v %v", result, err)
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Runs) != 1 || state.Runs[0].ID != completed.Run.ID || state.Cases[0].Status != "closed" || len(state.Cases[0].RunRefs) != 1 {
		t.Fatalf("completed evidence not retained in state: %+v %v", state, err)
	}
}

func TestHostedCompletedRunRetainsEvidenceWhenCaseDisappearsDuringExecution(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	executor := &caseMutationDuringQueryExecutor{delegate: &detectiveFixtureExecutor{}}
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "case-gone-during-run-demo"})
	if err != nil {
		t.Fatal(err)
	}
	check := detective.Check{ID: "case-gone-check", Title: "Verify customer", Steps: []detective.Step{{ID: "customer", Kind: "query", QueryID: "hosted/chinook-customer-preview", Validators: []detective.Validator{{ID: "present", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case-gone-check-save", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &check}}); err != nil {
		t.Fatal(err)
	}
	caseValue := detective.Case{ID: "case-gone", Title: "Customer review"}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case-gone-create", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &caseValue}}); err != nil {
		t.Fatal(err)
	}
	executor.onFirst = func() {
		if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			r, _ := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, caseValue.ID)
			return tx.Delete(txCtx, r.Key())
		}); err != nil {
			t.Fatalf("remove Case during source execution: %v", err)
		}
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case-gone-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: check.ID, CaseID: caseValue.ID, Environment: "demo"}}
	completed, err := service.Action(ctx, "actor", request)
	if err != nil || completed.Run == nil || completed.Run.ExecutionStatus != "completed" || completed.CaseLinkStatus != "case-unavailable" || executor.calls != 1 {
		t.Fatalf("disappearing Case discarded source evidence: %+v %v calls=%d", completed, err, executor.calls)
	}
	if len(completed.Run.Steps) != 1 || completed.Run.Steps[0].Execution == nil {
		t.Fatalf("query receipt missing from completed Run: %+v", completed.Run.Steps)
	}
	if _, _, _, _, err := service.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, "hosted/chinook-customer-preview", "demo", *completed.Run.Steps[0].Execution); err != nil {
		t.Fatalf("completed query receipt lost with Case: %v", err)
	}
	replay, err := service.Action(ctx, "actor", request)
	if err != nil || replay.CaseLinkStatus != "case-unavailable" || replay.Run == nil || replay.Run.ID != completed.Run.ID || executor.calls != 1 {
		t.Fatalf("lost-ack retry reexecuted source: %+v %v calls=%d", replay, err, executor.calls)
	}
}
