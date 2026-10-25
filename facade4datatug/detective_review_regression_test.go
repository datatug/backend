package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func TestExpiredPaidServiceDeniesDetectiveMutationAndReceiptReplay(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	ref, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "paid-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "paid-case", Title: "Paid case"}}}
	if _, err := service.Action(ctx, "actor", request); err != nil {
		t.Fatal(err)
	}
	project.now = func() time.Time { return sharedTestTime.AddDate(20, 0, 0) }
	service.now = project.now
	if _, err := service.Action(ctx, "actor", request); err == nil {
		t.Fatal("expired paid grant replayed mutation receipt")
	}
	request.OperationID = "expired-case"
	request.Case.ID = "expired-case"
	if _, err := service.Action(ctx, "actor", request); err == nil {
		t.Fatal("expired paid grant created a Case")
	}
}

func TestDetectiveReplayBindsIfMatch(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, _ := NewDetectiveService(project, nil)
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "digest-demo"})
	if err != nil {
		t.Fatal(err)
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "digest-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "digest-case", Title: "Case"}}}
	if _, err := service.Action(ctx, "actor", request); err != nil {
		t.Fatal(err)
	}
	request.IfMatch = 999
	if _, err := service.Action(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("changed optimistic precondition replayed: %v", err)
	}
}

func TestCaseProjectionKeepsFindingEvidenceAfterFortyRuns(t *testing.T) {
	at := time.Now().UTC()
	c, _, err := detective.CreateCase(detective.Case{ID: "case", Title: "Case"}, "actor", at)
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 41; n++ {
		id := fmt.Sprintf("run-%d", n)
		c, _, err = detective.AttachRun(c, detective.CheckRun{ID: id, CaseID: c.ID}, id, "actor", at)
		if err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			next := c
			next.Findings = []detective.Finding{{ID: "finding", Text: "Anchored", Status: "confirmed", EvidenceRefs: []string{"evidence-run-1"}}}
			c, _, err = detective.UpdateCase(c, next, "actor", at)
			if err != nil {
				t.Fatal(err)
			}
		}
		trimDetectiveCaseRunProjection(&c)
	}
	if len(c.Evidence) > 41 {
		t.Fatalf("projection unexpectedly expanded: %d", len(c.Evidence))
	}
	next := c
	next.Status, next.ClosureReason = "closed", "reviewed"
	if _, _, err := detective.UpdateCase(c, next, "actor", at); err != nil {
		t.Fatalf("finding evidence was trimmed and prevented close: %v", err)
	}
}

func TestIncidentProjectScopeUsesUnambiguousComponents(t *testing.T) {
	first := hostedIncidentStoreID("incidents", "a--b", "c")
	second := hostedIncidentStoreID("incidents", "a", "b--c")
	if first == second {
		t.Fatal("distinct Space/project pairs collided")
	}
}

func TestCheckNodeExecutionReceiptIsRetained(t *testing.T) {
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
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "receipt-demo"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: models4datatug.FirestoreStoreID, SpaceID: ref.SpaceID, OperationID: "receipt-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"}})
	if err != nil || result.Run == nil || len(result.Run.Steps) == 0 || result.Run.Steps[0].Execution == nil {
		t.Fatalf("Check execution: %+v, %v", result, err)
	}
	step := result.Run.Steps[0]
	retained, revision, fingerprint, _, err := service.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, step.QueryID, "demo", *step.Execution)
	if err != nil || revision != step.QueryRevision || fingerprint != step.ResultFingerprint || len(retained.Recordset.Rows) != step.RowCount {
		t.Fatalf("Check node receipt: rows=%d revision=%q fingerprint=%q error=%v", len(retained.Recordset.Rows), revision, fingerprint, err)
	}
	if _, _, _, _, err := service.readAuthorizedSnapshot(ctx, "other", ref.SpaceID, ref.ProjectID, step.QueryID, "demo", *step.Execution); err == nil {
		t.Fatal("another actor read private Check node snapshot")
	}
}
