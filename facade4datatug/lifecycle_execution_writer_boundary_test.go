package facade4datatug

import (
	"context"
	"testing"
	"time"

	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

func TestQueryExecutionLifecycleFenceFailuresPreserveAcceptedOutcomeBoundary(t *testing.T) {
	for _, mode := range []string{"active read", "acceptance read", "final read", "final commit", "final clock"} {
		t.Run(mode, func(t *testing.T) {
			s, space, project, query := setupQueryRunTest(t)
			base := s.project.db
			executor := s.execute
			calls := 0
			request := HostedQueryRunRequest{Storage: m.FirestoreStoreID, SpaceID: space, Project: project, OperationID: "lifecycle-query", QueryID: query, Environment: "demo"}
			if mode == "active read" || mode == "acceptance read" {
				at := 1
				if mode == "acceptance read" {
					at = 2
				}
				s.project.db = &lifecycleControlFaultDB{DB: base, readAt: at}
			}
			s.execute = &customQueryExecutor{fn: func(ctx context.Context, r HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
				calls++
				result, err := executor.ExecuteSavedQuery(ctx, r)
				if err != nil {
					return result, err
				}
				switch mode {
				case "final read":
					s.project.db = sharedQueryWriteFaultDB{DB: base, collection: projectLifecycleCollection, err: errUsageReader}
				case "final commit":
					s.project.db = sharedQueryWriteFaultDB{DB: base, setErrCollection: projectLifecycleCollection}
				case "final clock":
					s.now = func() time.Time { return time.Time{} }
				}
				return result, nil
			}}
			if _, err := s.RunSavedQuery(context.Background(), "actor", request); err == nil {
				t.Fatal("failed lifecycle boundary acknowledged")
			}
			receipt, _ := m.NewDetectiveReceiptRecord(space, project, "actor", request.OperationID)
			if err := base.Get(context.Background(), receipt); !record.IsNotFound(err) {
				t.Fatal("failed finalization persisted replay success", err)
			}
			acceptance, stored := m.NewDetectiveQueryAcceptanceRecord(space, project, "actor", request.OperationID)
			err := base.Get(context.Background(), acceptance)
			if mode == "active read" || mode == "acceptance read" {
				if !record.IsNotFound(err) || calls != 0 {
					t.Fatal("failed admission accepted/executed source", calls, err)
				}
				s.project.db = base
				s.execute = executor
				if _, err = s.RunSavedQuery(context.Background(), "actor", request); err != nil {
					t.Fatal("same unaccepted operation did not recover", err)
				}
			} else if err != nil || calls != 1 || stored.Completed {
				t.Fatal("unknown final outcome lost immutable acceptance or reexecuted", calls, stored, err)
			}
		})
	}
}
