// Copyright 2026 DataTug
package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
)

type revokingQueryExecutor struct {
	inner   HostedDetectiveQueryExecutor
	service *DetectiveService
	binding HostedProjectEnvironmentBinding
}

func (e revokingQueryExecutor) ExecuteSavedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	result, err := e.inner.ExecuteSavedQuery(ctx, request)
	if err != nil {
		return result, err
	}
	e.binding.Sources = []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "crm", Collection: "Customer"}}
	if err := e.service.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{e.binding}}); err != nil {
		return HostedSavedQueryResult{}, err
	}
	return result, nil
}

func TestReviewR2PaidSourceRevocation(t *testing.T) {
	_, p := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	ref, err := p.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	queries, err := embeddedDemoQueries()
	if err != nil {
		t.Fatal(err)
	}
	q := queries[0]
	save := sharedQuerySaveRequest(ref.ProjectID, "paid-query")
	save.Query = q
	save.ProjectRef = dto.ProjectRef{StoreID: "firestore", ProjectID: ref.ProjectID}
	if _, err = p.SaveSharedProjectQuery(ctx, "actor", ref.SpaceID, save); err != nil {
		t.Fatal(err)
	}
	embedded, err := NewHostedEmbeddedDemoExecutor(p.now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = embedded.Close() }()
	s, _ := NewDetectiveService(p, &HostedDemoExecutor{Embedded: embedded})
	binding := HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "invoices-db", Collection: "Invoice"}}}
	if err = s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	req := HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "paid-run", QueryID: "detective/" + q.ID, Environment: "prod"}
	got, err := s.RunSavedQuery(ctx, "actor", req)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("real paid execution rows=%d", len(got.Result.Recordset.Rows))
	binding.Sources = []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "crm", Collection: "Customer"}}
	if err = s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	replay, e1 := s.RunSavedQuery(ctx, "actor", req)
	snap, _, _, _, e2 := s.readAuthorizedSnapshot(ctx, "actor", ref.SpaceID, ref.ProjectID, req.QueryID, "prod", *got.Result.Execution)
	req.OperationID = "fresh"
	_, e3 := s.RunSavedQuery(ctx, "actor", req)
	t.Logf("revoked source replay=%v rows=%d snapshot=%v rows=%d fresh=%v", e1, len(replay.Result.Recordset.Rows), e2, len(snap.Recordset.Rows), e3)
	if e1 == nil || e2 == nil {
		t.Error("revoked source still reveals retained results")
	}
}

func TestReviewR2SourceRevocationDuringExecutionPreventsFinalize(t *testing.T) {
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
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = embedded.Close() }()
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	binding := HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "invoices-db", Collection: "Invoice"}}}
	if err := service.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	service.execute = revokingQueryExecutor{inner: &HostedDemoExecutor{Embedded: embedded}, service: service, binding: binding}
	request := HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "revoked-during-run", QueryID: "detective/" + query.ID, Environment: "prod"}
	if _, err := service.RunSavedQuery(ctx, "actor", request); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("revoked source finalized: %v", err)
	}
	r, _ := models4datatug.NewDetectiveReceiptRecord(ref.SpaceID, ref.ProjectID, "actor", request.OperationID)
	if err := project.db.Get(ctx, r); !record.IsNotFound(err) {
		t.Fatalf("failed finalization persisted receipt: %v", err)
	}
}
func TestReviewR2KnowledgeRunEvidenceSurvivesProjection(t *testing.T) {
	_, p := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(p.now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = embedded.Close() }()
	s, _ := NewDetectiveService(p, &HostedDemoExecutor{Embedded: embedded})
	_ = s.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{})
	ctx := context.Background()
	ref, err := s.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "case", Title: "Case"}}})
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 41; n++ {
		id := fmt.Sprintf("run-%d", n)
		run, e := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: id, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo", CaseID: "case"}})
		if e != nil {
			t.Fatal(e)
		}
		if n == 1 {
			_, e = s.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "proposal", Type: "save-draft", Proposal: &HostedKnowledgeProposal{ID: "proposal", CaseID: "case", Kind: "invariant", Title: "Hypothesis", Statement: "Possible invariant", ClaimStatus: "hypothesis", EvidenceRefs: []string{"evidence-" + run.Run.ID}}})
			if e != nil {
				t.Fatal(e)
			}
		}
	}
	_, err = s.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "review", Type: "review", ProposalID: "proposal", IfMatch: 1})
	t.Logf("review persisted hypothesis after 41 real runs=%v", err)
	if err != nil {
		t.Error("persisted knowledge proposal loses its valid evidence anchor")
	}
}
