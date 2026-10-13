package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/datatug/datatug-core/pkg/detective"
)

type failingDetectiveExecutor struct {
	mode  string
	calls int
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
