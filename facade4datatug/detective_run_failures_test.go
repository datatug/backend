package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
)

type failingDetectiveExecutor struct {
	mode  string
	calls int
}

func TestHostedAssignedViewerCanRunButCannotSaveCheck(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	ref, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	queries, err := embeddedDemoQueries()
	if err != nil {
		t.Fatal(err)
	}
	save := sharedQuerySaveRequest(ref.ProjectID, "viewer-run-query")
	save.Query = queries[0]
	save.ProjectRef = dto.ProjectRef{StoreID: "firestore", ProjectID: ref.ProjectID}
	if _, err := project.SaveSharedProjectQuery(ctx, "actor", ref.SpaceID, save); err != nil {
		t.Fatal(err)
	}
	service, err := NewDetectiveService(project, &detectiveFixtureExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	binding := HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "invoices-db", Collection: "Invoice"}}}
	if err := service.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	check := detective.Check{ID: "viewer-check", Title: "Invoice customer", Steps: []detective.Step{{ID: "invoices", Kind: "query", QueryID: "detective/invoice-list", Validators: []detective.Validator{{ID: "present", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "viewer-check-save", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &check}}); err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "viewer-case-create", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "viewer-owned-case", Title: "Owner investigation"}}})
	if err != nil || created.Case == nil {
		t.Fatalf("owner creates Case: %+v %v", created, err)
	}
	viewer := contactFixtureRef(ref.SpaceID, "detective-viewer")
	seedProjectContact(t, db, viewer, "viewer-user", true)
	linkActivityContact(t, db, projectFixtureRef(ref.SpaceID, ref.ProjectID), viewer, string(models4datatug.ProjectRoleViewer))
	state, err := service.State(ctx, "viewer-user", ref.SpaceID, ref.ProjectID, "")
	if err != nil || !state.Capabilities.CanRun || state.Capabilities.CanWrite {
		t.Fatalf("viewer capability disagrees with assigned role: %+v %v", state.Capabilities, err)
	}
	if _, err := service.Action(ctx, "viewer-user", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "viewer-forbidden-save", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &check}}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("viewer edited catalog: %v", err)
	}
	run, err := service.Action(ctx, "viewer-user", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "viewer-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: check.ID, Environment: "prod"}})
	if err != nil || run.Run == nil || run.Run.ExecutionStatus != "completed" {
		t.Fatalf("assigned viewer could not run advertised Check: %+v %v", run, err)
	}
	caseRequest := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "viewer-case-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: check.ID, CaseID: created.Case.ID, Environment: "prod"}}
	caseRun, err := service.Action(ctx, "viewer-user", caseRequest)
	if err != nil || caseRun.Run == nil || caseRun.Run.ExecutionStatus != "completed" || caseRun.CaseLinkStatus != "link-unavailable" {
		t.Fatalf("viewer Run should complete without Case mutation: %+v %v", caseRun, err)
	}
	caseState, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(caseState.Cases) != 1 || caseState.Cases[0].Version != created.Case.Version || len(caseState.Cases[0].RunRefs) != 0 {
		t.Fatalf("viewer Run changed owner Case: %+v %v", caseState.Cases, err)
	}
	replay, err := service.Action(ctx, "viewer-user", caseRequest)
	if err != nil || replay.Run == nil || replay.Run.ID != caseRun.Run.ID || replay.CaseLinkStatus != "link-unavailable" {
		t.Fatalf("viewer Run replay changed linkage: %+v %v", replay, err)
	}
}

func TestHostedCompletedRunReplayRequiresCurrentSourceAdmission(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	ref, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	queries, err := embeddedDemoQueries()
	if err != nil {
		t.Fatal(err)
	}
	save := sharedQuerySaveRequest(ref.ProjectID, "run-replay-source")
	save.Query = queries[0]
	save.ProjectRef = dto.ProjectRef{StoreID: "firestore", ProjectID: ref.ProjectID}
	if _, err := project.SaveSharedProjectQuery(ctx, "actor", ref.SpaceID, save); err != nil {
		t.Fatal(err)
	}
	executor := &detectiveFixtureExecutor{}
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	binding := HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "invoices-db", Collection: "Invoice"}}}
	if err := service.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	check := detective.Check{ID: "replay-admission-check", Title: "Invoice customers", Steps: []detective.Step{{ID: "invoices", Kind: "query", QueryID: "detective/invoice-list", Validators: []detective.Validator{{ID: "present", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "replay-admission-save-check", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &check}}); err != nil {
		t.Fatal(err)
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "replay-admission-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: check.ID, Environment: "prod"}}
	first, err := service.Action(ctx, "actor", request)
	if err != nil || first.Run == nil || executor.calls != 1 {
		t.Fatalf("admitted source run: %+v %v calls=%d", first, err, executor.calls)
	}
	binding.Sources = []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "crm", Collection: "Customer"}}
	if err := service.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	if replay, err := service.Action(ctx, "actor", request); !errors.Is(err, ErrDetectiveUnauthorized) || replay.Run != nil || executor.calls != 1 {
		t.Fatalf("revoked source replay exposed retained evidence: %+v %v calls=%d", replay, err, executor.calls)
	}
}

func (e *failingDetectiveExecutor) ExecuteSavedQuery(_ context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	e.calls++
	if e.mode == "error" {
		return HostedSavedQueryResult{}, errors.New("secret://credential-value")
	}
	return HostedSavedQueryResult{Revision: request.Revision, ResultJSON: []byte(`{"not":"a result"}`)}, nil
}

func TestHostedCheckRetainsUnknownEvidenceWithoutLeakingSourceFailure(t *testing.T) {
	for _, mode := range []string{"error", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			_, project := sharedProjectQueryServiceFixture(t)
			executor := &failingDetectiveExecutor{mode: mode}
			service, err := NewDetectiveService(project, executor)
			if err != nil {
				t.Fatal(err)
			}
			if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "failed-source-demo-" + mode})
			if err != nil {
				t.Fatal(err)
			}
			request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "failed-source-" + mode, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"}}
			result, err := service.Action(ctx, "actor", request)
			if err != nil || result.Run == nil {
				t.Fatalf("failed execution missing: %v", err)
			}
			if result.Run.Outcome != "unknown" || result.Run.ExecutionStatus != "error" || executor.calls != 1 {
				t.Fatalf("failed execution evidence: status=%v outcome=%v calls=%d", result.Run.ExecutionStatus, result.Run.Outcome, executor.calls)
			}
			if strings.Contains(result.Run.Steps[0].Message, "credential-value") {
				t.Fatal("upstream secret entered persisted evidence")
			}
			replayed, err := service.Action(ctx, "actor", request)
			if err != nil || replayed.Run == nil || executor.calls != 1 || replayed.Run.Outcome != "unknown" {
				t.Fatalf("failed execution replay re-ran source: %+v %v calls=%d", replayed.Run, err, executor.calls)
			}
			state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
			if err != nil || len(state.Runs) != 1 || state.Runs[0].Outcome != "unknown" {
				t.Fatalf("unknown evidence not retained: %+v %v", state.Runs, err)
			}
		})
	}
}

func TestHostedRunRejectsUnadmittedEnvironmentAndMissingCaseBeforeSource(t *testing.T) {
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
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "run-admission-demo"})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ operation, environment, caseID string }{
		{"unadmitted-env", "production", ""},
		{"missing-case", "demo", "absent-case"},
	} {
		_, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: item.operation, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: item.environment, CaseID: item.caseID}})
		if err == nil || executor.calls != 0 {
			t.Fatalf("%s reached source or was accepted: %v calls=%d", item.operation, err, executor.calls)
		}
	}
}

func TestHostedRunRequiresConfiguredExecutorAndUnambiguousEntry(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: "space", OperationID: "no-executor", ActionRequest: detective.ActionRequest{Project: "project", Type: "run-check", CheckID: "check", Environment: "demo"}}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("run accepted without protected executor: %v", err)
	}
	executor := &detectiveFixtureExecutor{}
	service.execute = executor
	for _, request := range []detective.ActionRequest{
		{Type: "run-check", CheckID: "check", Environment: ""},
		{Type: "run-check", CheckID: "", Environment: "demo"},
		{Type: "run-check", CheckID: "bad/id", Environment: "demo"},
		{Type: "run-check", CheckID: "check", QueryID: "folder/query", Environment: "demo"},
		{Type: "run-query-validators", QueryID: "bad//query", Environment: "demo"},
		{Type: "run-query-validators", CheckID: "check", QueryID: "folder/query", Environment: "demo"},
		{Type: "run-check", CheckID: "check", CaseID: "bad/id", Environment: "demo"},
	} {
		request.Project = "project"
		_, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: "space", OperationID: "bad-entry", ActionRequest: request})
		if !errors.Is(err, ErrDetectiveInvalid) || executor.calls != 0 {
			t.Fatalf("ambiguous run entry reached a source: %+v err=%v calls=%d", request, err, executor.calls)
		}
	}
}
