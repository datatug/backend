package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"strconv"
	"testing"

	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/strongo/aichat/ai"
)

type hostedAIProvider struct {
	calls   int
	request []ai.ChatRequest
	draft   detectiveai.Draft
	drafts  []detectiveai.Draft
}

func (*hostedAIProvider) Name() string { return "fixture" }

func (p *hostedAIProvider) Stream(_ context.Context, request ai.ChatRequest) iter.Seq2[ai.Event, error] {
	p.request = append(p.request, request)
	p.calls++
	call := p.calls
	return func(yield func(ai.Event, error) bool) {
		if call == 1 {
			drafts := p.drafts
			if len(drafts) == 0 {
				drafts = []detectiveai.Draft{p.draft}
			}
			for i, draft := range drafts {
				body, _ := json.Marshal(struct {
					Proposal detectiveai.Draft `json:"proposal"`
				}{draft})
				if !yield(ai.Event{Type: ai.EventToolCall, ToolCall: &ai.ToolCall{ID: fmt.Sprintf("draft-%d", i), Name: "submit_proposal", Arguments: body}}, nil) {
					return
				}
			}
			yield(ai.Event{Type: ai.EventCompleted, StopReason: ai.StopReasonToolCalls}, nil)
		} else {
			yield(ai.Event{Type: ai.EventCompleted, StopReason: ai.StopReasonEnd}, nil)
		}
	}
}

func TestHostedAIConfirmIsAtomicAndRecoverable(t *testing.T) {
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
	response, err := s.AIGenerate(ctx, "actor", generate, provider)
	if err != nil || len(response.Proposals) != 1 {
		t.Fatalf("generation: %+v %v", response, err)
	}
	if provider.calls != 2 || len(provider.request) != 2 {
		t.Fatalf("provider calls %d", provider.calls)
	}
	if _, err = s.AIGenerate(ctx, "actor", generate, provider); err != nil || provider.calls != 2 {
		t.Fatalf("lost-ack generation replay: %v, calls %d", err, provider.calls)
	}
	proposal := response.Proposals[0]
	confirm := HostedAIConfirm{HostedAIProjectRef: generate.HostedAIProjectRef, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: proposal.ID, Digest: proposal.Digest, OperationID: "ai-confirm-1"}}
	receipt, err := s.AIConfirm(ctx, "actor", confirm)
	if err != nil || receipt.ResourceID != "case-a" {
		t.Fatalf("confirm: %+v %v", receipt, err)
	}
	state, err := s.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Cases) != 1 || state.Cases[0].Title != "Revised case" || state.Cases[0].Version != created.Case.Version+1 {
		t.Fatalf("confirmed Case: %+v %v", state.Cases, err)
	}
	restarted, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	replay, err := restarted.AIConfirm(ctx, "actor", confirm)
	if err != nil || replay != receipt {
		t.Fatalf("restart replay: %+v %v, first %+v", replay, err, receipt)
	}
	changed := confirm
	changed.Digest = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	if _, err := restarted.AIConfirm(ctx, "actor", changed); err == nil {
		t.Fatal("changed proposal digest replayed")
	}
	if _, err := restarted.AIConfirm(ctx, "another-actor", confirm); err == nil {
		t.Fatal("cross-actor replayed")
	}
	if _, err := restarted.AIConfirm(ctx, "actor", HostedAIConfirm{HostedAIProjectRef: HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: "other-project"}, ConfirmRequest: confirm.ConfirmRequest}); err == nil {
		t.Fatal("cross-project replayed")
	}
	if _, err := restarted.AIConfirm(ctx, "actor", HostedAIConfirm{HostedAIProjectRef: confirm.HostedAIProjectRef, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: proposal.ID, Digest: proposal.Digest, OperationID: "new-operation"}}); !errors.Is(err, detectiveai.ErrStale) {
		t.Fatalf("stale new confirmation: %v", err)
	}
	stored, err := restarted.AIProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(stored.Proposals) != 1 || stored.Proposals[0].Draft.Case.Title != "Revised case" {
		t.Fatalf("private proposal page: %+v %v", stored, err)
	}
	foreign, err := restarted.AIProposals(ctx, "another-actor", ref.SpaceID, ref.ProjectID, "")
	if err == nil && len(foreign.Proposals) != 0 {
		t.Fatalf("foreign proposal leaked: %+v", foreign)
	}
	if _, err := restarted.AIProposals(ctx, "actor", ref.SpaceID, "other-project", ""); err == nil {
		t.Fatal("foreign project permitted")
	}
}

func TestHostedAIRunAcceptanceAndReplay(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	s, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := s.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "run-demo"})
	if err != nil {
		t.Fatal(err)
	}
	provider := &hostedAIProvider{draft: detectiveai.Draft{Kind: detectiveai.KindRun, Title: "Run invoice reconciliation", Run: &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "demo"}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}}
	refBody := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	generated, err := s.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: refBody, OperationID: "generate-run", Text: "invoice 7"}, provider)
	if err != nil || len(generated.Proposals) != 1 {
		t.Fatalf("run proposal: %+v %v", generated, err)
	}
	proposal := generated.Proposals[0]
	request := HostedAIConfirm{HostedAIProjectRef: refBody, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: proposal.ID, Digest: proposal.Digest, OperationID: "confirm-run"}}
	receipt, err := s.AIConfirm(ctx, "actor", request)
	if err != nil || receipt.ResourceID == "" {
		t.Fatalf("run acceptance: %+v %v", receipt, err)
	}
	run, err := s.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(run.Runs) != 1 || run.Runs[0].ID != receipt.ResourceID || run.Runs[0].Outcome != "fail" {
		t.Fatalf("run result: %+v %v", run.Runs, err)
	}
	replay, err := s.AIConfirm(ctx, "actor", request)
	if err != nil || replay != receipt {
		t.Fatalf("run replay: %+v %v", replay, err)
	}
	if len(run.Runs) != 1 {
		t.Fatalf("duplicate run: %+v", run.Runs)
	}
}

func TestHostedAIRunReplayRejectsRevokedPaidSource(t *testing.T) {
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
	save := sharedQuerySaveRequest(ref.ProjectID, "ai-paid-query")
	save.Query = query
	save.ProjectRef = dto.ProjectRef{StoreID: "firestore", ProjectID: ref.ProjectID}
	if _, err := project.SaveSharedProjectQuery(ctx, "actor", ref.SpaceID, save); err != nil {
		t.Fatal(err)
	}
	s, err := NewDetectiveService(project, &detectiveFixtureExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	binding := HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "invoices-db", Collection: "Invoice"}}}
	if err := s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	check := detective.Check{ID: "ai-paid-check", Title: "Paid invoice check", Steps: []detective.Step{{ID: "invoices", Kind: "query", QueryID: "detective/invoice-list", Validators: []detective.Validator{{ID: "has-customer", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}}}
	if _, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "save-ai-paid-check", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &check}}); err != nil {
		t.Fatal(err)
	}
	provider := &hostedAIProvider{draft: detectiveai.Draft{Kind: detectiveai.KindRun, Title: "Run paid invoice check", Run: &detectiveai.RunDraft{CheckID: check.ID, Environment: "prod"}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}}
	refBody := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	generated, err := s.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: refBody, OperationID: "generate-paid-run", Text: "invoice 7"}, provider)
	if err != nil || len(generated.Proposals) != 1 {
		t.Fatalf("paid proposal: %+v %v", generated, err)
	}
	proposal := generated.Proposals[0]
	confirm := HostedAIConfirm{HostedAIProjectRef: refBody, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: proposal.ID, Digest: proposal.Digest, OperationID: "confirm-paid-run"}}
	if _, err := s.AIConfirm(ctx, "actor", confirm); err != nil {
		t.Fatalf("paid confirm: %v", err)
	}
	binding.Sources = []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "crm", Collection: "Customer"}}
	if err := s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AIConfirm(ctx, "actor", confirm); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("revoked replay exposed receipt: %v", err)
	}
	// The actor may still review the inert draft; only the prior execution
	// receipt and its retained result are withheld after source revocation.
}

func TestHostedAIQueryDraftUsesOnlyCurrentAdmittedTemplate(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	s, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := s.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "query-demo"})
	if err != nil {
		t.Fatal(err)
	}
	queries, err := embeddedDemoQueries()
	if err != nil {
		t.Fatal(err)
	}
	refBody := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	newDraft := func(selector string) detectiveai.Draft {
		return detectiveai.Draft{Kind: detectiveai.KindQuery, Title: "New admitted invoice query", Query: &detectiveai.QueryDraft{ID: "detective/ai-invoices", Title: "New admitted invoice query", Type: "DTQL", Text: queries[0].Text, ConnectionID: selector}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}
	}
	provider := &hostedAIProvider{draft: newDraft("detective/invoice-list")}
	generated, err := s.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: refBody, OperationID: "generate-query", Text: "invoice 7"}, provider)
	if err != nil || len(generated.Proposals) != 1 {
		t.Fatalf("query proposal: %+v %v", generated, err)
	}
	proposal := generated.Proposals[0]
	confirm := HostedAIConfirm{HostedAIProjectRef: refBody, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: proposal.ID, Digest: proposal.Digest, OperationID: "confirm-query"}}
	if _, err := s.AIConfirm(ctx, "actor", confirm); err != nil {
		t.Fatalf("admitted query save: %v", err)
	}
	saved, err := project.ReadSharedProjectQuery(ctx, "actor", ref.SpaceID, ref.ProjectID, "detective", "ai-invoices")
	if err != nil {
		t.Fatal(err)
	}
	var query struct {
		Federation any    `json:"federation"`
		Text       string `json:"text"`
	}
	if json.Unmarshal(saved.Query, &query) != nil || query.Federation == nil || query.Text != queries[0].Text {
		t.Fatalf("saved query lost admitted mapping: %s", saved.Query)
	}
	if _, err := s.AIConfirm(ctx, "actor", confirm); err != nil {
		t.Fatalf("query lost-ack replay: %v", err)
	}
	badProvider := &hostedAIProvider{draft: newDraft("unknown-source")}
	badProvider.draft.Query.ID = "detective/ai-bad-source"
	bad, err := s.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: refBody, OperationID: "generate-bad-query", Text: "invoice 7"}, badProvider)
	if err != nil || len(bad.Proposals) != 1 {
		t.Fatalf("editable unknown-source draft not retained: %+v %v", bad, err)
	}
	badConfirm := HostedAIConfirm{HostedAIProjectRef: refBody, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: bad.Proposals[0].ID, Digest: bad.Proposals[0].Digest, OperationID: "confirm-bad-query"}}
	if _, err := s.AIConfirm(ctx, "actor", badConfirm); err == nil {
		t.Fatal("unknown source committed")
	}
	edited := bad.Proposals[0].Draft
	edited.Query.ConnectionID = "detective/invoice-list"
	reviewRequest := HostedAIReview{HostedAIProjectRef: refBody, Type: "draft", Draft: &detectiveai.ReviewedDraftRequest{ProposalID: bad.Proposals[0].ID, Digest: bad.Proposals[0].Digest, Draft: edited}}
	reviewed, err := s.AIReview(ctx, "actor", reviewRequest)
	if err != nil || reviewed.ParentProposalID != bad.Proposals[0].ID {
		t.Fatalf("reviewed query: %+v %v", reviewed, err)
	}
	replayedReview, err := s.AIReview(ctx, "actor", reviewRequest)
	if err != nil || replayedReview.ID != reviewed.ID || replayedReview.Digest != reviewed.Digest {
		t.Fatalf("review lost-ack replay: %+v %v", replayedReview, err)
	}
	if _, err := s.AIConfirm(ctx, "actor", HostedAIConfirm{HostedAIProjectRef: refBody, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: reviewed.ID, Digest: reviewed.Digest, OperationID: "confirm-reviewed-query"}}); err != nil {
		t.Fatalf("reviewed query save: %v", err)
	}
	foreignSource := newDraft("detective/invoice-list")
	foreignSource.Query.ID = "detective/ai-foreign-source"
	foreignSource.Query.Text = queries[4].Text // CRM Customer, not the admitted Invoice template.
	foreignProvider := &hostedAIProvider{draft: foreignSource}
	foreign, err := s.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: refBody, OperationID: "generate-foreign-query", Text: "invoice 7"}, foreignProvider)
	if err != nil || len(foreign.Proposals) != 1 {
		t.Fatalf("foreign source draft: %+v %v", foreign, err)
	}
	if _, err := s.AIConfirm(ctx, "actor", HostedAIConfirm{HostedAIProjectRef: refBody, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: foreign.Proposals[0].ID, Digest: foreign.Proposals[0].Digest, OperationID: "confirm-foreign-query"}}); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("foreign DTQL source was saved: %v", err)
	}
	for _, test := range []struct {
		name  string
		draft detectiveai.Draft
		want  error
	}{
		{name: "unadmitted-template-alias", want: detectiveai.ErrUnauthorized, draft: func() detectiveai.Draft {
			draft := newDraft("invoices-db")
			draft.Query.ID = "detective/ai-ambiguous-source"
			return draft
		}()},
		{name: "malformed-dtql", want: detectiveai.ErrInvalid, draft: func() detectiveai.Draft {
			draft := newDraft("detective/invoice-list")
			draft.Query.ID = "detective/ai-malformed-dtql"
			draft.Query.Text = "from: ["
			return draft
		}()},
	} {
		t.Run(test.name, func(t *testing.T) {
			generated, err := s.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: refBody, OperationID: "generate-" + test.name, Text: "invoice 7"}, &hostedAIProvider{draft: test.draft})
			if err != nil || len(generated.Proposals) != 1 {
				t.Fatalf("reviewable draft: %+v %v", generated, err)
			}
			proposal := generated.Proposals[0]
			if _, err := s.AIConfirm(ctx, "actor", HostedAIConfirm{HostedAIProjectRef: refBody, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: proposal.ID, Digest: proposal.Digest, OperationID: "confirm-" + test.name}}); !errors.Is(err, test.want) {
				t.Fatalf("unsafe query draft accepted: %v", err)
			}
			_, queryID, err := splitDetectiveQueryID(test.draft.Query.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := project.ReadSharedProjectQuery(ctx, "actor", ref.SpaceID, ref.ProjectID, "detective", queryID); err == nil {
				t.Fatal("rejected query draft persisted")
			}
		})
	}
}

func TestHostedAIExistingQueryEditRequiresExactRevisionAndSource(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "edit-query-demo"})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := project.ReadSharedProjectQuery(ctx, "actor", ref.SpaceID, ref.ProjectID, "detective", "invoice-list")
	if err != nil {
		t.Fatal(err)
	}
	var query datatug.QueryDefWithFolderPath
	if err := json.Unmarshal(stored.Query, &query); err != nil {
		t.Fatal(err)
	}
	projectRef := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	makeDraft := func(revision, source string) detectiveai.Draft {
		return detectiveai.Draft{Kind: detectiveai.KindQuery, Title: "Reviewed invoice list", Query: &detectiveai.QueryDraft{ID: "detective/invoice-list", Title: "Reviewed invoice list", Type: string(query.Type), Text: query.Text, ConnectionID: source, ExpectedRevision: revision}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}
	}
	generate := func(operation string, draft detectiveai.Draft) detectiveai.Proposal {
		t.Helper()
		response, err := service.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: projectRef, OperationID: operation, Text: "invoice 7"}, &hostedAIProvider{draft: draft})
		if err != nil || len(response.Proposals) != 1 {
			t.Fatalf("generation %s: %+v %v", operation, response, err)
		}
		return response.Proposals[0]
	}
	confirm := func(operation string, proposal detectiveai.Proposal) error {
		_, err := service.AIConfirm(ctx, "actor", HostedAIConfirm{HostedAIProjectRef: projectRef, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: proposal.ID, Digest: proposal.Digest, OperationID: operation}})
		return err
	}
	wrongSource := generate("edit-wrong-source", makeDraft(stored.Revision, "detective/crm-customer"))
	if err := confirm("confirm-wrong-source", wrongSource); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("existing query source switched: %v", err)
	}
	stale, err := service.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: projectRef, OperationID: "edit-stale-revision", Text: "invoice 7"}, &hostedAIProvider{draft: makeDraft("obsolete-revision", query.ConnectionID)})
	if err != nil || len(stale.Proposals) != 0 {
		t.Fatalf("model supplied stale source revision accepted: %+v %v", stale, err)
	}
	good := generate("edit-current-query", makeDraft(stored.Revision, query.ConnectionID))
	if err := confirm("confirm-current-query", good); err != nil {
		t.Fatalf("reviewed query edit: %v", err)
	}
	updated, err := project.ReadSharedProjectQuery(ctx, "actor", ref.SpaceID, ref.ProjectID, "detective", "invoice-list")
	if err != nil || updated.Revision == stored.Revision {
		t.Fatalf("query edit did not advance revision: %+v %v", updated, err)
	}
	if err := confirm("confirm-current-query", good); err != nil {
		t.Fatalf("lost-ack query edit retry: %v", err)
	}
	if err := confirm("confirm-stale-replay-key", good); !errors.Is(err, detectiveai.ErrStale) {
		t.Fatalf("new confirmation of stale proposal accepted: %v", err)
	}
}

func TestHostedAIContextRequiresReviewedCaseEdit(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	s, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := s.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "context-demo"})
	if err != nil {
		t.Fatal(err)
	}
	order := apicontract.NewIntegerValue("1")
	previousInvoice := apicontract.NewIntegerValue("6")
	created, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "context-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "case-a", Title: "Investigate invoices", Context: map[string]detective.InputValue{"order_id": {Scalar: &order}, "invoice_id": {Scalar: &previousInvoice}}}}})
	if err != nil {
		t.Fatal(err)
	}
	value := apicontract.NewIntegerValue("7")
	input := detective.InputValue{Scalar: &value}
	provider := &hostedAIProvider{draft: detectiveai.Draft{Kind: detectiveai.KindContext, Title: "Extract invoice ID", Context: map[string]detectiveai.ExtractedValue{"invoice_id": {Value: input, Provenance: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .8, Ambiguous: true}}}}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .8, Ambiguous: true}}}}
	refBody := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	generated, err := s.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: refBody, OperationID: "extract-invoice", Text: "invoice 7", ExpectedCounts: map[string]int{"invoice_id": 1}}, provider)
	if err != nil || len(generated.Proposals) != 1 {
		t.Fatalf("extraction: %+v %v", generated, err)
	}
	original := generated.Proposals[0]
	if _, err := s.AIConfirm(ctx, "actor", HostedAIConfirm{HostedAIProjectRef: refBody, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: original.ID, Digest: original.Digest, OperationID: "confirm-raw-extraction"}}); !errors.Is(err, detectiveai.ErrUnsupported) {
		t.Fatalf("raw extraction applied: %v", err)
	}
	reviewed, err := s.AIReview(ctx, "actor", HostedAIReview{HostedAIProjectRef: refBody, Type: "context", Context: &detectiveai.ContextReviewRequest{ProposalID: original.ID, Digest: original.Digest, CaseID: "case-a", ExpectedVersion: created.Case.Version, Context: map[string]detective.InputValue{"invoice_id": input}}})
	if err != nil || reviewed.Draft.Kind != detectiveai.KindCase || reviewed.ParentProposalID != original.ID {
		t.Fatalf("context review: %+v %v", reviewed, err)
	}
	if _, err := s.AIConfirm(ctx, "actor", HostedAIConfirm{HostedAIProjectRef: refBody, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: reviewed.ID, Digest: reviewed.Digest, OperationID: "confirm-context"}}); err != nil {
		t.Fatalf("reviewed context confirm: %v", err)
	}
	state, err := s.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Cases) != 1 || state.Cases[0].Context["invoice_id"].Scalar == nil || state.Cases[0].Context["invoice_id"].Scalar.Str != "7" || state.Cases[0].Context["order_id"].Scalar == nil || state.Cases[0].Context["order_id"].Scalar.Str != "1" {
		t.Fatalf("Case context: %+v %v", state.Cases, err)
	}
}

func TestHostedAIConfirmsNestedCheckAndScenarioThroughCatalogMutations(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "ai-catalog-demo"})
	if err != nil {
		t.Fatal(err)
	}
	projectRef := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	projection := []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}
	validator := detective.PublishedValidator{ID: "ai-customer-present", Title: "Customer identifier present", Validator: detective.Validator{ID: "customer-present", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}
	check := detective.Check{ID: "ai-invoice-check", Title: "AI reviewed invoice count", Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: "validate-invoice-list"}}}
	scenario := detective.Scenario{ID: "ai-invoice-scenario", Title: "AI reviewed investigation", Steps: []detective.ScenarioStep{{ID: "check", Kind: "check", Ref: check.ID}}}
	for i, draft := range []detectiveai.Draft{
		{Kind: detectiveai.KindValidator, Title: validator.Title, Validator: &validator, Sources: projection},
		{Kind: detectiveai.KindCheck, Title: check.Title, Check: &check, Sources: projection},
		{Kind: detectiveai.KindScenario, Title: scenario.Title, Scenario: &scenario, Sources: projection},
	} {
		operation := "ai-catalog-" + strconv.Itoa(i)
		provider := &hostedAIProvider{draft: draft}
		generated, err := service.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: projectRef, OperationID: operation, Text: "invoice 7"}, provider)
		if err != nil || len(generated.Proposals) != 1 {
			t.Fatalf("%s generation: %+v %v", draft.Kind, generated, err)
		}
		proposal := generated.Proposals[0]
		confirmed, err := service.AIConfirm(ctx, "actor", HostedAIConfirm{HostedAIProjectRef: projectRef, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: proposal.ID, Digest: proposal.Digest, OperationID: operation + "-confirm"}})
		if err != nil || confirmed.ResourceID == "" {
			t.Fatalf("%s confirmation: %+v %v", draft.Kind, confirmed, err)
		}
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, item := range state.Checks {
		if item.ID == check.ID && item.Version == 1 {
			found++
		}
	}
	for _, item := range state.Scenarios {
		if item.ID == scenario.ID && item.Version == 1 {
			found++
		}
	}
	for _, item := range state.Validators {
		if item.ID == validator.ID && item.Version == 1 && item.Validator.Field == "CustomerId" {
			found++
		}
	}
	if found != 3 {
		t.Fatalf("confirmed catalog resources missing: checks=%v validators=%v scenarios=%v", state.Checks, state.Validators, state.Scenarios)
	}
}
