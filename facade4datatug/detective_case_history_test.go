package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/datatug/datatug-core/pkg/detective"
)

func TestHostedCaseRetainsLinkedRunAndPagedEventsThroughLongLifecycle(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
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
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "history-demo"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "history-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "history-case", Title: "Inspect invoice evidence"}}})
	if err != nil || created.Case == nil {
		t.Fatalf("Case create: %+v %v", created, err)
	}
	standalone, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "history-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"}})
	if err != nil || standalone.Run == nil || standalone.Run.CaseID != "" {
		t.Fatalf("independent run: %+v %v", standalone, err)
	}
	current := *created.Case
	linked, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "history-link", IfMatch: current.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "append-event", CaseID: current.ID, Event: &detective.CaseEvent{Type: "link-evidence", Ref: standalone.Run.ID}}})
	if err != nil || linked.Case == nil || len(linked.Case.RunRefs) != 1 || linked.Case.RunRefs[0] != standalone.Run.ID {
		t.Fatalf("linked existing run: %+v %v", linked.Case, err)
	}
	current = *linked.Case
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "history-link-again", IfMatch: current.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "append-event", CaseID: current.ID, Event: &detective.CaseEvent{Type: "link-evidence", Ref: standalone.Run.ID}}}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("duplicate evidence link: %v", err)
	}
	for i := range 53 {
		operation := fmt.Sprintf("history-note-%02d", i)
		updated, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: operation, IfMatch: current.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "append-event", CaseID: current.ID, Event: &detective.CaseEvent{Type: "note", Message: fmt.Sprintf("Reviewed invoice %d", i)}}})
		if err != nil || updated.Case == nil {
			t.Fatalf("note %d: %+v %v", i, updated, err)
		}
		current = *updated.Case
	}
	if len(current.Timeline) != 40 || current.TimelineOffset == 0 {
		t.Fatalf("long-lived Case projection grew without bound: offset=%d timeline=%d", current.TimelineOffset, len(current.Timeline))
	}
	recent, err := service.CaseEvents(ctx, "actor", ref.SpaceID, ref.ProjectID, current.ID, 0)
	if err != nil || len(recent.Events) != 50 || !recent.HasMore || recent.NextBefore == 0 {
		t.Fatalf("recent event page: %+v %v", recent, err)
	}
	older, err := service.CaseEvents(ctx, "actor", ref.SpaceID, ref.ProjectID, current.ID, recent.NextBefore)
	if err != nil || len(older.Events) == 0 || older.HasMore || older.Events[0].Type != "created" {
		t.Fatalf("older event page: %+v %v", older, err)
	}
	for _, transition := range []struct{ status, reason string }{{"closed", "resolved after review"}, {"active", "resolved after review"}, {"closed", "confirmed after second review"}, {"archived", "confirmed after second review"}} {
		candidate := current
		candidate.Status, candidate.ClosureReason = transition.status, transition.reason
		operation := fmt.Sprintf("history-%s-%d", transition.status, current.Version)
		updated, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: operation, IfMatch: current.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &candidate}})
		if err != nil || updated.Case == nil || updated.Case.Status != transition.status || len(updated.Case.RunRefs) != 1 {
			t.Fatalf("%s Case transition: %+v %v", transition.status, updated.Case, err)
		}
		current = *updated.Case
	}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "history-archived-note", IfMatch: current.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "append-event", CaseID: current.ID, Event: &detective.CaseEvent{Type: "note", Message: "edit after archive"}}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("archived Case changed: %v", err)
	}
}
