package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

type leaseAdvancingExecutor struct {
	now   *time.Time
	step  time.Duration
	inner detectiveFixtureExecutor
}

func (e *leaseAdvancingExecutor) ExecuteSavedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	result, err := e.inner.ExecuteSavedQuery(ctx, request)
	*e.now = e.now.Add(e.step)
	return result, err
}

func TestExpiredCheckAttemptIsVisibleAndCannotSilentlyRerun(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	now := sharedTestTime
	executor := &leaseAdvancingExecutor{now: &now, step: detectiveRunLease}
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return now }
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "lease-demo"})
	if err != nil {
		t.Fatal(err)
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "lease-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"}}
	if _, err := service.Action(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("late finalize must not claim completed evidence: %v", err)
	}
	acceptedRecord, accepted := models4datatug.NewDetectiveRunAcceptanceRecord(ref.SpaceID, ref.ProjectID, "actor", request.OperationID)
	if err := db.Get(ctx, acceptedRecord); err != nil || accepted.Completed || len(accepted.AcceptedQueries) == 0 {
		t.Fatalf("accepted Check definition snapshot: %+v, %v", accepted, err)
	}
	for _, query := range accepted.AcceptedQueries {
		if query.Revision == "" || len(query.JSON) == 0 {
			t.Fatalf("accepted saved query snapshot missing: %+v", query)
		}
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Runs) != 1 || state.Runs[0].ExecutionStatus != "error" || state.Runs[0].Outcome != "unknown" || len(state.Runs[0].Steps) == 0 || state.Runs[0].Steps[0].ErrorCode != "EXECUTION_INTERRUPTED" {
		t.Fatalf("interrupted run projection: %+v, %v", state.Runs, err)
	}
	count := executor.inner.calls
	if _, err := service.Action(ctx, "actor", request); !errors.Is(err, ErrDetectiveInterrupted) || executor.inner.calls != count {
		t.Fatalf("same operation silently reran: %v calls=%d/%d", err, executor.inner.calls, count)
	}
	executor.step = 0
	request.OperationID = "explicit-new-run"
	if result, err := service.Action(ctx, "actor", request); err != nil || result.Run == nil || executor.inner.calls <= count {
		t.Fatalf("explicit new authorized attempt: run=%+v calls=%d/%d error=%v", result.Run, executor.inner.calls, count, err)
	}
}

func TestExpiredOrdinaryQueryAttemptCannotSilentlyRerun(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	now := sharedTestTime
	executor := &leaseAdvancingExecutor{now: &now, step: 30 * time.Second}
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return now }
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "query-lease-demo"})
	if err != nil {
		t.Fatal(err)
	}
	request := HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "query-lease", QueryID: "hosted/chinook-customer-preview", Environment: "demo"}
	if _, err := service.RunSavedQuery(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("late query finalize: %v", err)
	}
	acceptedRecord, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(ref.SpaceID, ref.ProjectID, "actor", request.OperationID)
	if err := db.Get(ctx, acceptedRecord); err != nil || accepted.Completed || accepted.Revision == "" || len(accepted.SavedQuery) == 0 || accepted.AcceptedAt.IsZero() {
		t.Fatalf("accepted ordinary-query snapshot: %+v, %v", accepted, err)
	}
	count := executor.inner.calls
	if _, err := service.RunSavedQuery(ctx, "actor", request); !errors.Is(err, ErrDetectiveInterrupted) || executor.inner.calls != count {
		t.Fatalf("same query operation silently reran: %v calls=%d/%d", err, executor.inner.calls, count)
	}
	executor.step = 0
	request.OperationID = "query-explicit-retry"
	if result, err := service.RunSavedQuery(ctx, "actor", request); err != nil || result.Result.Execution == nil || executor.inner.calls <= count {
		t.Fatalf("explicit new query attempt: %+v %v", result, err)
	}
}
