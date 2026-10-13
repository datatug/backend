package facade4datatug

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/strongo/aichat/ai"
)

type mutatingHostedAIProvider struct {
	*hostedAIProvider
	beforeFirstCall func()
}

type mutationBeforeHostedAIDispatch struct {
	hostedAIPorts
	mutate func() error
}

func (p mutationBeforeHostedAIDispatch) Dispatch(ctx context.Context, command detectiveai.Command) (detectiveai.Receipt, error) {
	if err := p.mutate(); err != nil {
		return detectiveai.Receipt{}, err
	}
	return p.hostedAIPorts.Dispatch(ctx, command)
}

func (p *mutatingHostedAIProvider) Stream(ctx context.Context, request ai.ChatRequest) iter.Seq2[ai.Event, error] {
	if p.beforeFirstCall != nil {
		callback := p.beforeFirstCall
		p.beforeFirstCall = nil
		callback()
	}
	return p.hostedAIProvider.Stream(ctx, request)
}

func TestHostedAIGenerationRejectsCatalogChangeDuringModelCall(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "stale-generation-demo"})
	if err != nil {
		t.Fatal(err)
	}
	provider := &mutatingHostedAIProvider{hostedAIProvider: &hostedAIProvider{draft: detectiveai.Draft{Kind: detectiveai.KindCheck, Title: "New Check", Check: &detective.Check{ID: "ai-stale-check", Title: "New Check", Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: "validate-invoice-list"}}}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}}}
	provider.beforeFirstCall = func() {
		_, mutationErr := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "catalog-change-during-ai", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &detective.Check{ID: "concurrent-check", Title: "Concurrent Check", Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: "validate-invoice-list"}}}}})
		if mutationErr != nil {
			t.Fatalf("concurrent catalog write: %v", mutationErr)
		}
	}
	request := HostedAIGenerate{HostedAIProjectRef: HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}, OperationID: "stale-generation", Text: "invoice 7"}
	if _, err := service.AIGenerate(ctx, "actor", request, provider); !errors.Is(err, detectiveai.ErrStale) {
		t.Fatalf("model result committed against stale catalog: %v", err)
	}
	page, err := service.AIProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(page.Proposals) != 0 {
		t.Fatalf("stale proposal persisted: %+v %v", page, err)
	}
	// A fresh invocation may use the new catalog; the failed operation did not
	// consume its idempotency key or write a mutation receipt.
	provider = &mutatingHostedAIProvider{hostedAIProvider: &hostedAIProvider{draft: provider.draft}}
	resumed, err := service.AIGenerate(ctx, "actor", request, provider)
	if err != nil || len(resumed.Proposals) != 1 || provider.calls != 2 {
		t.Fatalf("fresh model call after rejected stale result: %+v %v calls=%d", resumed, err, provider.calls)
	}
}

func TestHostedAIGenerationRejectsForgedSourcesAndChangedReplay(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "source-guards-demo"})
	if err != nil {
		t.Fatal(err)
	}
	provider := &hostedAIProvider{draft: detectiveai.Draft{Kind: detectiveai.KindRun, Title: "Run invoice reconciliation", Run: &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "demo"}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}}
	base := HostedAIGenerate{HostedAIProjectRef: HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}, OperationID: "source-guards-generate", Text: "invoice 7"}
	for _, source := range []detectiveai.Source{
		{ID: "catalog", Kind: "paste", Revision: "user-supplied", Text: base.Text},
		{ID: "case-forged", Kind: "paste", Revision: "user-supplied", Text: base.Text},
		{ID: "paste-1", Kind: "case", Revision: "user-supplied", Text: base.Text},
		{ID: "paste-1", Kind: "paste", Revision: "trusted-server", Text: base.Text},
	} {
		invalid := base
		invalid.Sources = []detectiveai.Source{source}
		if _, err := service.AIGenerate(ctx, "actor", invalid, provider); !errors.Is(err, ErrDetectiveInvalid) || provider.calls != 0 {
			t.Fatalf("forged source %+v reached model: %v, calls=%d", source, err, provider.calls)
		}
	}
	missingCase := base
	missingCase.CaseID = "not-a-case"
	if _, err := service.AIGenerate(ctx, "actor", missingCase, provider); err == nil || provider.calls != 0 {
		t.Fatalf("missing Case reached model: %v, calls=%d", err, provider.calls)
	}
	generated, err := service.AIGenerate(ctx, "actor", base, provider)
	if err != nil || len(generated.Proposals) != 1 || provider.calls != 2 {
		t.Fatalf("valid source generation: %+v %v calls=%d", generated, err, provider.calls)
	}
	changed := base
	changed.Text = "invoice 8"
	if _, err := service.AIGenerate(ctx, "actor", changed, provider); !errors.Is(err, ErrDetectiveConflict) || provider.calls != 2 {
		t.Fatalf("changed generation replay: %v, calls=%d", err, provider.calls)
	}
}

func TestHostedAIProposalAndGenerationReplayHideRevokedCaseSource(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "revoked-ai-case-demo"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "revoked-ai-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "revoked-ai-case", Title: "Review invoice"}}})
	if err != nil || created.Case == nil {
		t.Fatalf("Case source: %+v %v", created, err)
	}
	projectRef := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	request := HostedAIGenerate{HostedAIProjectRef: projectRef, OperationID: "revoked-ai-generate", Text: "invoice 7", CaseID: created.Case.ID}
	provider := &hostedAIProvider{draft: detectiveai.Draft{Kind: detectiveai.KindCheck, Title: "Review invoice", Check: &detective.Check{ID: "revoked-ai-check", Title: "Review invoice", Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: "validate-invoice-list"}}}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}}
	generated, err := service.AIGenerate(ctx, "actor", request, provider)
	if err != nil || len(generated.Proposals) != 1 {
		t.Fatalf("proposal: %+v %v", generated, err)
	}
	before, err := service.AIProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(before.Proposals) != 1 {
		t.Fatalf("Case-backed proposal not listed: %+v %v", before, err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, created.Case.ID)
		return tx.Delete(txCtx, r.Key())
	}); err != nil {
		t.Fatal(err)
	}
	after, err := service.AIProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(after.Proposals) != 0 {
		t.Fatalf("revoked Case source remained listable: %+v %v", after, err)
	}
	if _, err := service.AIGenerate(ctx, "actor", request, provider); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("generation replay exposed revoked Case source: %v", err)
	}
	if _, err := service.AIReview(ctx, "actor", HostedAIReview{HostedAIProjectRef: projectRef, Type: "draft", Draft: &detectiveai.ReviewedDraftRequest{ProposalID: generated.Proposals[0].ID, Digest: generated.Proposals[0].Digest, Draft: generated.Proposals[0].Draft}}); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("review used revoked Case source: %v", err)
	}
}

func TestHostedAIReviewedDraftRequiresCurrentProposalAndWellFormedEnvelope(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "review-guards-demo"})
	if err != nil {
		t.Fatal(err)
	}
	scope := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	draft := detectiveai.Draft{Kind: detectiveai.KindScenario, Title: "Manual Check", Scenario: &detective.Scenario{ID: "manual-check-draft", Title: "Manual Check", Steps: []detective.ScenarioStep{{ID: "inspect", Kind: "check", Ref: "validate-invoice-list"}}}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}
	generated, err := service.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: scope, OperationID: "generate-review-guards", Text: "invoice 7"}, &hostedAIProvider{draft: draft})
	if err != nil || len(generated.Proposals) != 1 {
		t.Fatalf("proposal: %+v %v", generated, err)
	}
	proposal := generated.Proposals[0]
	base := HostedAIReview{HostedAIProjectRef: scope, Type: "draft", Draft: &detectiveai.ReviewedDraftRequest{ProposalID: proposal.ID, Digest: proposal.Digest, Draft: proposal.Draft}}
	for _, invalid := range []HostedAIReview{
		{HostedAIProjectRef: scope, Type: "unknown", Draft: base.Draft},
		{HostedAIProjectRef: scope, Type: "draft", Draft: base.Draft, Context: &detectiveai.ContextReviewRequest{}},
		{HostedAIProjectRef: scope, Type: "context", Draft: base.Draft},
	} {
		if _, err := service.AIReview(ctx, "actor", invalid); !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("invalid review envelope accepted: %+v %v", invalid, err)
		}
	}
	wrong := base
	wrong.Draft = &detectiveai.ReviewedDraftRequest{ProposalID: proposal.ID, Digest: "bad-digest", Draft: proposal.Draft}
	if _, err := service.AIReview(ctx, "actor", wrong); err == nil {
		t.Fatal("review with changed parent digest accepted")
	}
	if _, err := service.AIReview(ctx, "other-actor", base); err == nil {
		t.Fatal("another actor reviewed private proposal")
	}
	reviewed, err := service.AIReview(ctx, "actor", base)
	if err != nil || reviewed.ParentProposalID != proposal.ID {
		t.Fatalf("valid reviewed draft: %+v %v", reviewed, err)
	}
	if _, err := service.AIConfirm(ctx, "actor", HostedAIConfirm{HostedAIProjectRef: scope, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: reviewed.ID, Digest: reviewed.Digest, OperationID: "confirm-reviewed-manual"}}); err != nil {
		t.Fatalf("reviewed draft confirmation: %v", err)
	}
	if _, err := service.AIReview(ctx, "actor", base); err != nil {
		t.Fatalf("exact review replay lost: %v", err)
	}
}

func TestHostedAIConfirmRechecksCatalogInsideMutationTransaction(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "confirm-race-demo"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "confirm-race-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "confirm-race-case", Title: "Before review"}}})
	if err != nil || created.Case == nil {
		t.Fatalf("Case: %+v %v", created, err)
	}
	scope := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	draft := detectiveai.Draft{Kind: detectiveai.KindCase, Title: "Revise Case", Case: &detectiveai.CaseEdit{CaseID: created.Case.ID, ExpectedVersion: created.Case.Version, Title: "After review"}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}
	generated, err := service.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: scope, OperationID: "confirm-race-generate", Text: "invoice 7", CaseID: created.Case.ID}, &hostedAIProvider{draft: draft})
	if err != nil || len(generated.Proposals) != 1 {
		t.Fatalf("proposal: %+v %v", generated, err)
	}
	proposal := generated.Proposals[0]
	coreScope, err := aiProjectScope("actor", scope)
	if err != nil {
		t.Fatal(err)
	}
	ports := mutationBeforeHostedAIDispatch{hostedAIPorts: hostedAIPorts{s: service, space: ref.SpaceID, scope: coreScope}, mutate: func() error {
		_, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "confirm-race-check-save", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &detective.Check{ID: "confirm-race-check", Title: "Changed catalog", Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: "validate-invoice-list"}}}}})
		return err
	}}
	confirm := detectiveai.ConfirmRequest{ProposalID: proposal.ID, Digest: proposal.Digest, OperationID: "confirm-race-operation"}
	if _, err := detectiveai.Confirm(ctx, coreScope, confirm, ports, service.now().UTC()); !errors.Is(err, detectiveai.ErrStale) {
		t.Fatalf("catalog changed after Core precheck but before transaction: %v", err)
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Cases) != 1 || state.Cases[0].Title != "Before review" {
		t.Fatalf("stale confirmed edit mutated Case: %+v %v", state.Cases, err)
	}
	if _, found, err := ports.PriorReceipt(ctx, coreScope, confirm.OperationID); err != nil || found {
		t.Fatalf("stale dispatch wrote confirmation receipt: found=%v err=%v", found, err)
	}
}
