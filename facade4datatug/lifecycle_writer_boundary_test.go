package facade4datatug

import (
	"context"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"reflect"
	"testing"
)

// Each operation reaches the owning authority and source writer before the
// injected shared fence failure. The unchanged source and same-operation retry
// prove that a failed generation cannot commit a reference-bearing write.
func TestShippingWritersRollbackWhenLifecycleFenceCannotCommit(t *testing.T) {
	for _, failure := range []string{"read", "commit"} {
		t.Run(failure, func(t *testing.T) {
			ctx := context.Background()
			t.Run("working copy", func(t *testing.T) {
				s, a := shippingTestFixture(t)
				base := s.project.db
				fault := sharedQueryWriteFaultDB{DB: base}
				if failure == "read" {
					fault.collection = projectLifecycleCollection
					fault.err = errUsageReader
				} else {
					fault.setErrCollection = projectLifecycleCollection
				}
				s.project.db = fault
				if _, err := s.ShippingAction(ctx, "actor", a); err == nil {
					t.Fatal("shipping action acknowledged failed lifecycle fence")
				}
				s.project.db = base
				if _, err := s.ShippingAction(ctx, "actor", a); err != nil {
					t.Fatal("same operation did not recover after fence rollback", err)
				}
			})
			t.Run("publication", func(t *testing.T) {
				s, a, _ := shippingPublishedFixture(t)
				base := s.project.db
				fault := sharedQueryWriteFaultDB{DB: base}
				if failure == "read" {
					fault.collection = projectLifecycleCollection
					fault.err = errUsageReader
				} else {
					fault.setErrCollection = projectLifecycleCollection
				}
				request := m.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "lifecycle-republish", ExpectedRevision: 1, Enabled: false}
				s.project.db = fault
				if _, err := s.PublishShippingSource(ctx, "actor", request); err == nil {
					t.Fatal("publication acknowledged failed lifecycle fence")
				}
				s.project.db = base
				if result, err := s.PublishShippingSource(ctx, "actor", request); err != nil || result.Revision != 2 {
					t.Fatal("publication did not preserve revision on rollback", result, err)
				}
			})
			t.Run("component", func(t *testing.T) {
				s, a, _ := shippingPublishedFixture(t)
				request := componentRequest(a)
				base := s.project.db
				fault := sharedQueryWriteFaultDB{DB: base}
				if failure == "read" {
					fault.collection = projectLifecycleCollection
					fault.err = errUsageReader
				} else {
					fault.setErrCollection = projectLifecycleCollection
				}
				s.project.db = fault
				if _, err := s.InstallShippingComponent(ctx, "actor", request); err == nil {
					t.Fatal("component acknowledged failed lifecycle fence")
				}
				s.project.db = base
				assertComponentNotInstalled(t, s, request)
				if _, err := s.InstallShippingComponent(ctx, "actor", request); err != nil {
					t.Fatal("same component operation did not recover", err)
				}
			})
		})
	}
}

func lifecycleAIWriterFixture(t *testing.T) (*DetectiveService, HostedAIGenerate, *hostedAIProvider) {
	t.Helper()
	_, project := sharedProjectQueryServiceFixture(t)
	s, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := s.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "ai-demo"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "ai-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "case-a", Title: "Original case"}}})
	if err != nil {
		t.Fatal(err)
	}
	provider := &hostedAIProvider{draft: detectiveai.Draft{Kind: detectiveai.KindCase, Title: "Revise the Case", Case: &detectiveai.CaseEdit{CaseID: "case-a", ExpectedVersion: created.Case.Version, Title: "Revised case"}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}}
	generate := HostedAIGenerate{HostedAIProjectRef: HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}, OperationID: "ai-generate-1", Text: "invoice 7", CaseID: "case-a"}
	return s, generate, provider
}

func TestAIWritersRollbackReferenceFenceBeforeProposalAndConfirmation(t *testing.T) {
	for _, operation := range []string{"generate", "review", "confirm", "proposal insert"} {
		for _, failure := range []string{"read", "commit"} {
			if operation == "proposal insert" && failure == "read" {
				continue
			}
			t.Run(operation+"/"+failure, func(t *testing.T) {
				ctx := context.Background()
				s, generate, provider := lifecycleAIWriterFixture(t)
				base := s.project.db
				var proposal detectiveai.Proposal
				if operation == "review" || operation == "confirm" {
					result, err := s.AIGenerate(ctx, "actor", generate, provider)
					if err != nil || len(result.Proposals) != 1 {
						t.Fatal(result, err)
					}
					proposal = result.Proposals[0]
				}
				before, err := s.State(ctx, "actor", generate.SpaceID, generate.Project, "")
				if err != nil {
					t.Fatal(err)
				}
				fault := sharedQueryWriteFaultDB{DB: base}
				if failure == "read" {
					fault.collection = projectLifecycleCollection
					fault.err = errUsageReader
				} else {
					fault.setErrCollection = projectLifecycleCollection
				}
				if operation == "proposal insert" {
					fault.setErrCollection = ""
					fault.insertErrCollection = m.DetectiveAIProposalsCollection
				}
				s.project.db = fault
				review := HostedAIReview{HostedAIProjectRef: generate.HostedAIProjectRef, Type: "draft", Draft: &detectiveai.ReviewedDraftRequest{ProposalID: proposal.ID, Digest: proposal.Digest, Draft: proposal.Draft}}
				confirm := HostedAIConfirm{HostedAIProjectRef: generate.HostedAIProjectRef, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: proposal.ID, Digest: proposal.Digest, OperationID: "ai-fence-confirm"}}
				switch operation {
				case "generate", "proposal insert":
					_, err = s.AIGenerate(ctx, "actor", generate, provider)
				case "review":
					_, err = s.AIReview(ctx, "actor", review)
				case "confirm":
					_, err = s.AIConfirm(ctx, "actor", confirm)
				}
				if err == nil {
					t.Fatal("failed fence acknowledged", operation, failure)
				}
				s.project.db = base
				after, err := s.State(ctx, "actor", generate.SpaceID, generate.Project, "")
				if err != nil || !reflect.DeepEqual(before, after) {
					t.Fatal("failed AI mutation changed current state", err)
				}
				switch operation {
				case "generate", "proposal insert":
					result, e := s.AIGenerate(ctx, "actor", generate, &hostedAIProvider{draft: provider.draft})
					if e != nil || len(result.Proposals) != 1 {
						t.Fatal("generation recovery", result, e)
					}
				case "review":
					if _, e := s.AIReview(ctx, "actor", review); e != nil {
						t.Fatal("review recovery", e)
					}
				case "confirm":
					if _, e := s.AIConfirm(ctx, "actor", confirm); e != nil {
						t.Fatal("confirmation recovery", e)
					}
				}
			})
		}
	}
}
func TestIncidentMessageWriterDoesNotAdvanceSequenceWithoutLifecycleFence(t *testing.T) {
	for _, failure := range []string{"read", "commit"} {
		t.Run(failure, func(t *testing.T) {
			s, request := incidentMessageFixture(t)
			base := s.project.db
			fault := sharedQueryWriteFaultDB{DB: base}
			if failure == "read" {
				fault.collection = projectLifecycleCollection
				fault.err = errUsageReader
			} else {
				fault.setErrCollection = projectLifecycleCollection
			}
			s.project.db = fault
			if _, err := s.IncidentAction(context.Background(), "actor", request); err == nil {
				t.Fatal("message acknowledged failed fence")
			}
			s.project.db = base
			result, err := s.IncidentAction(context.Background(), "actor", request)
			if err != nil || result.Event == nil || result.Event.Seq != *request.ExpectedSeq+1 {
				t.Fatal("failed message consumed sequence/operation", result, err)
			}
		})
	}
}
