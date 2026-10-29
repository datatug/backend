package facade4datatug

import (
	"context"
	"github.com/datatug/datatug-core/pkg/detective"
	"testing"
)

func lifecycleKnowledgeWriterFixture(t *testing.T) (*DetectiveService, HostedKnowledgeAction) {
	t.Helper()
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "knowledge-demo"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "knowledge-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "knowledge-case", Title: "Customer absence", Evidence: []detective.EvidenceRef{{ID: "source-note", Kind: "external", Ref: "reviewed-ticket"}, {ID: "unrelated-note", Kind: "external", Ref: "another-ticket"}}, Findings: []detective.Finding{{ID: "customer-absent", Text: "Customer missing", Status: "confirmed", EvidenceRefs: []string{"source-note"}}}}}})
	if err != nil || created.Case == nil {
		t.Fatal(err)
	}
	proposal := HostedKnowledgeProposal{ID: "missing-customer-rule", CaseID: created.Case.ID, Kind: "invariant", Title: "Invoice customer must exist", Statement: "Each invoice customer identifier should resolve in CRM.", EvidenceRefs: []string{"source-note"}, FindingRefs: []string{"customer-absent"}, ClaimStatus: "confirmed"}
	return service, HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "knowledge-fence", Type: "save-draft", Proposal: &proposal}
}

func TestKnowledgeWriterRefusesMissingLifecycleFenceBeforeSavingContent(t *testing.T) {
	for _, failure := range []string{"read", "commit", "content insert"} {
		t.Run(failure, func(t *testing.T) {
			s, r := lifecycleKnowledgeWriterFixture(t)
			base := s.project.db
			fault := sharedQueryWriteFaultDB{DB: base}
			if failure == "read" {
				fault.collection = projectLifecycleCollection
				fault.err = errUsageReader
			} else {
				fault.setErrCollection = projectLifecycleCollection
			}
			if failure == "content insert" {
				fault.setErrCollection = ""
				fault.insertErrCollection = "detectiveKnowledge"
			}
			s.project.db = fault
			if _, e := s.KnowledgeAction(context.Background(), "actor", r); e == nil {
				t.Fatal("knowledge content saved without lifecycle fence")
			}
			s.project.db = base
			result, e := s.KnowledgeAction(context.Background(), "actor", r)
			if e != nil || result.Proposal == nil || result.Proposal.Version != 1 {
				t.Fatal("failed knowledge mutation consumed operation/version", result, e)
			}
		})
	}
}
