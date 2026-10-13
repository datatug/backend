package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-core/pkg/dto"
)

type paidEnvironmentFixture struct {
	bindings []HostedProjectEnvironmentBinding
}

func (f paidEnvironmentFixture) ReadProjectEnvironments(context.Context, dal.ReadTransaction, string, string) ([]HostedProjectEnvironmentBinding, error) {
	return f.bindings, nil
}

func TestPaidEnvironmentRequiresExactAdmittedProjectAndSource(t *testing.T) {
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
	query := queries[0]
	save := sharedQuerySaveRequest(ref.ProjectID, "paid-query")
	save.Query = query
	save.ProjectRef = dto.ProjectRef{StoreID: "firestore", ProjectID: ref.ProjectID}
	if _, err := project.SaveSharedProjectQuery(ctx, "actor", ref.SpaceID, save); err != nil {
		t.Fatal(err)
	}
	executor := new(detectiveFixtureExecutor)
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	run := HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "paid-run", QueryID: "detective/" + query.ID, Environment: "prod"}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || state.Capabilities.CanRun || len(state.Environments) != 0 {
		t.Fatalf("unbound paid environment: %+v, %v", state.Capabilities, err)
	}
	if _, err := service.RunSavedQuery(ctx, "actor", run); !errors.Is(err, ErrDetectiveUnauthorized) || executor.calls != 0 {
		t.Fatalf("unbound paid execution: %v, calls=%d", err, executor.calls)
	}
	binding := HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "invoices-db", Collection: "Invoice"}}}
	set := func(bindings ...HostedProjectEnvironmentBinding) {
		t.Helper()
		if err := service.ConfigurePaidEnvironments(paidEnvironmentFixture{bindings}); err != nil {
			t.Fatal(err)
		}
	}
	foreign := binding
	foreign.SpaceID = "other-space"
	set(foreign)
	if _, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, ""); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign mapping: %v", err)
	}
	set(binding, binding)
	if _, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, ""); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("ambiguous environment: %v", err)
	}
	wrong := binding
	wrong.Sources = []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "crm", Collection: "Customer"}}
	set(wrong)
	if _, err := service.RunSavedQuery(ctx, "actor", run); !errors.Is(err, ErrDetectiveUnauthorized) || executor.calls != 0 {
		t.Fatalf("unadmitted query source: %v, calls=%d", err, executor.calls)
	}
	set(binding)
	state, err = service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || !state.Capabilities.CanRun || len(state.Environments) != 1 || state.Environments[0] != "prod" {
		t.Fatalf("admitted paid environment: %+v, %v", state, err)
	}
	result, err := service.RunSavedQuery(ctx, "actor", run)
	if err != nil || result.Result.Execution == nil || executor.calls != 1 {
		t.Fatalf("paid execution: %+v, calls=%d, error=%v", result, executor.calls, err)
	}
}
