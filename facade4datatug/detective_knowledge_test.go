package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func TestHostedKnowledgeProposalReviewAndPrivateExport(t *testing.T) {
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
	unsupported := proposal
	unsupported.ID, unsupported.FindingRefs = "unsupported-confirmation", nil
	if _, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "unsupported-confirmation", Type: "save-draft", Proposal: &unsupported}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unsupported confirmed claim: %v", err)
	}
	unsupported.FindingRefs = []string{"missing-finding"}
	if _, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "foreign-finding", Type: "save-draft", Proposal: &unsupported}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("missing confirmed finding: %v", err)
	}
	unsupported.FindingRefs, unsupported.EvidenceRefs = []string{"customer-absent"}, []string{"unrelated-note"}
	if _, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "unsupported-evidence-claim", Type: "save-draft", Proposal: &unsupported}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("confirmed finding claimed unrelated evidence: %v", err)
	}
	unsupported.EvidenceRefs = []string{"source-note", "source-note"}
	if _, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "duplicate-evidence-claim", Type: "save-draft", Proposal: &unsupported}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("duplicate evidence claim: %v", err)
	}
	request := HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "knowledge-draft", Type: "save-draft", Proposal: &proposal}
	draft, err := service.KnowledgeAction(ctx, "actor", request)
	if err != nil || draft.Proposal == nil || draft.Proposal.Status != "draft" || draft.Proposal.Version != 1 {
		t.Fatalf("draft %+v: %v", draft, err)
	}
	page, err := service.KnowledgeProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(page.Proposals) != 1 || page.Proposals[0].Statement != proposal.Statement {
		t.Fatalf("private page %+v: %v", page, err)
	}
	if _, err := service.KnowledgeProposals(ctx, "other", ref.SpaceID, ref.ProjectID, ""); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign reader: %v", err)
	}
	if _, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "early-export", Type: "export", ProposalID: proposal.ID, IfMatch: 1, Target: &HostedKnowledgeTarget{System: "meaninggraph", Repository: "datatug/meaninggraph", ResourceID: "invoice.customer", ExpectedRevision: "mg-r17"}}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("unreviewed export: %v", err)
	}
	reviewRequest := HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "knowledge-review", Type: "review", ProposalID: proposal.ID, IfMatch: 1, ReviewNote: "Checked against case evidence"}
	reviewed, err := service.KnowledgeAction(ctx, "actor", reviewRequest)
	if err != nil || reviewed.Proposal == nil || reviewed.Proposal.Status != "reviewed" || reviewed.Proposal.ReviewedBy != "actor" {
		t.Fatalf("review %+v: %v", reviewed, err)
	}
	replay, err := service.KnowledgeAction(ctx, "actor", reviewRequest)
	if err != nil || replay.Receipt != reviewed.Receipt {
		t.Fatalf("review replay %+v: %v", replay, err)
	}
	target := &HostedKnowledgeTarget{System: "meaninggraph", Repository: "datatug/meaninggraph", ResourceID: "invoice.customer", ExpectedRevision: "mg-r17"}
	if _, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "no-target-export", Type: "export", ProposalID: proposal.ID, IfMatch: 2}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("targetless export: %v", err)
	}
	if _, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "unversioned-target-export", Type: "export", ProposalID: proposal.ID, IfMatch: 2, Target: &HostedKnowledgeTarget{System: "meaninggraph", Repository: "datatug/meaninggraph", ResourceID: "invoice.customer"}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("handoff without target revision: %v", err)
	}
	exportRequest := HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "knowledge-export", Type: "export", ProposalID: proposal.ID, IfMatch: 2, Target: target}
	export, err := service.KnowledgeAction(ctx, "actor", exportRequest)
	if err != nil || export.Export == nil || export.Export.Status != "ready-for-target-review" || export.Export.Statement != proposal.Statement || export.Export.Target != *target || export.Export.ClaimStatus != "confirmed" || export.Export.ProposalVersion != 2 || export.Export.Receipt != "knowledge-export" {
		t.Fatalf("export %+v: %v", export, err)
	}
	if export.Proposal == nil || export.Proposal.Version != 3 || len(export.Proposal.Handoffs) != 1 {
		t.Fatalf("durable handoff projection: %+v", export.Proposal)
	}
	cold, err := service.KnowledgeProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(cold.Proposals) != 1 || len(cold.Proposals[0].Handoffs) != 1 || cold.Proposals[0].Handoffs[0].Target != *target {
		t.Fatalf("cold handoff recovery: %+v %v", cold, err)
	}
	replayedExport, err := service.KnowledgeAction(ctx, "actor", exportRequest)
	if err != nil || replayedExport.Export == nil || replayedExport.Export.Target != *target {
		t.Fatalf("handoff replay %+v: %v", replayedExport, err)
	}
	changedTarget := exportRequest
	changedTarget.Target = &HostedKnowledgeTarget{System: "modelspec", Repository: "datatug/modelspec", ResourceID: "invoice", ExpectedRevision: "ms-r8"}
	if _, err := service.KnowledgeAction(ctx, "actor", changedTarget); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("changed target replay: %v", err)
	}
	changed := reviewRequest
	changed.ReviewNote = "changed"
	if _, err := service.KnowledgeAction(ctx, "actor", changed); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("reused operation with changed content: %v", err)
	}
	var lastExport HostedKnowledgeAction
	for i := 2; i <= 20; i++ {
		lastExport = exportRequest
		lastExport.OperationID = fmt.Sprintf("knowledge-export-%02d", i)
		lastExport.IfMatch = int64(i + 1)
		if result, err := service.KnowledgeAction(ctx, "actor", lastExport); err != nil || result.Proposal == nil || len(result.Proposal.Handoffs) != i {
			t.Fatalf("bounded handoff %d: %+v %v", i, result, err)
		}
	}
	full := lastExport
	full.OperationID, full.IfMatch = "knowledge-export-over-capacity", 22
	if _, err := service.KnowledgeAction(ctx, "actor", full); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("twenty-first handoff was accepted: %v", err)
	}
	if retry, err := service.KnowledgeAction(ctx, "actor", lastExport); err != nil || retry.Export == nil || retry.Proposal == nil || len(retry.Proposal.Handoffs) != 20 {
		t.Fatalf("completed twentieth handoff lost replay after capacity: %+v %v", retry, err)
	}
}

func TestHostedKnowledgeDraftRevisionRejectionAndPagination(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "knowledge-pages-demo"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "knowledge-pages-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "knowledge-pages-case", Title: "Review", Evidence: []detective.EvidenceRef{{ID: "reviewed-note", Kind: "external", Ref: "ticket"}}}}})
	if err != nil || created.Case == nil {
		t.Fatalf("create evidence Case: %+v %v", created, err)
	}
	proposal := HostedKnowledgeProposal{ID: "knowledge-00", CaseID: created.Case.ID, Kind: "field-meaning", Title: "Customer meaning", Statement: "Customer identifies a buyer", EvidenceRefs: []string{"reviewed-note"}}
	first, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "knowledge-first-save", Type: "save-draft", Proposal: &proposal})
	if err != nil || first.Proposal == nil || first.Proposal.ClaimStatus != "hypothesis" || first.Proposal.Version != 1 {
		t.Fatalf("hypothesis default: %+v %v", first, err)
	}
	proposal.Statement = "Customer identifies a buyer in the invoice system"
	edited, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "knowledge-revision", Type: "save-draft", IfMatch: first.Proposal.Version, Proposal: &proposal})
	if err != nil || edited.Proposal == nil || edited.Proposal.Version != 2 || edited.Proposal.Statement != proposal.Statement || edited.Proposal.CreatedAt != first.Proposal.CreatedAt {
		t.Fatalf("draft revision: %+v %v", edited, err)
	}
	if _, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "knowledge-stale-revision", Type: "save-draft", IfMatch: 1, Proposal: &proposal}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("stale draft edit: %v", err)
	}
	rejected, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "knowledge-reject", Type: "reject", ProposalID: proposal.ID, IfMatch: edited.Proposal.Version, ReviewNote: "Evidence does not establish the proposed meaning"})
	if err != nil || rejected.Proposal == nil || rejected.Proposal.Status != "rejected" || rejected.Proposal.ReviewNote == "" {
		t.Fatalf("rejection: %+v %v", rejected, err)
	}
	if _, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "knowledge-rejected-edit", Type: "save-draft", IfMatch: rejected.Proposal.Version, Proposal: &proposal}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("rejected proposal was editable: %v", err)
	}
	for i := 1; i <= 50; i++ {
		item := proposal
		item.ID = fmt.Sprintf("knowledge-%02d", i)
		if _, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: fmt.Sprintf("knowledge-page-save-%02d", i), Type: "save-draft", Proposal: &item}); err != nil {
			t.Fatalf("save page item %d: %v", i, err)
		}
	}
	firstPage, err := service.KnowledgeProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(firstPage.Proposals) != 50 || !firstPage.HasMore || firstPage.NextCursor != "knowledge-49" {
		t.Fatalf("bounded first page: %+v %v", firstPage, err)
	}
	secondPage, err := service.KnowledgeProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, firstPage.NextCursor)
	if err != nil || len(secondPage.Proposals) != 1 || secondPage.Proposals[0].ID != "knowledge-50" || secondPage.HasMore {
		t.Fatalf("continued page: %+v %v", secondPage, err)
	}
	if _, err := service.KnowledgeProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, "bad/cursor"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("invalid cursor was read: %v", err)
	}
}

func TestHostedKnowledgeOlderRunEvidenceRequiresDurableCaseLink(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, &detectiveFixtureExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "knowledge-old-run-demo"})
	if err != nil {
		t.Fatal(err)
	}
	check := detective.Check{ID: "knowledge-old-run-check", Title: "Verify customer", Steps: []detective.Step{{ID: "customer", Kind: "query", QueryID: "hosted/chinook-customer-preview", Validators: []detective.Validator{{ID: "present", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}}}
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "knowledge-old-check-save", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "save-check", Check: &check}}); err != nil {
		t.Fatal(err)
	}
	caseID := "knowledge-old-run-case"
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "knowledge-old-case-create", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: caseID, Title: "Review customer"}}}); err != nil {
		t.Fatal(err)
	}
	run, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "knowledge-old-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: check.ID, CaseID: caseID, Environment: "demo"}})
	if err != nil || run.Run == nil || run.CaseLinkStatus != "linked" {
		t.Fatalf("linked run evidence: %+v %v", run, err)
	}
	// The bounded recent Case projection may drop old evidence anchors. The
	// completed Run and durable Case-run link must still prove this reference.
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, caseID)
		if err := tx.Get(txCtx, r); err != nil {
			return err
		}
		var current detective.Case
		if err := json.Unmarshal(doc.Payload, &current); err != nil {
			return err
		}
		current.Evidence = nil
		encoded, err := json.Marshal(current)
		if err != nil {
			return err
		}
		doc.Payload = encoded
		return tx.Set(txCtx, r)
	}); err != nil {
		t.Fatal(err)
	}
	proposal := HostedKnowledgeProposal{ID: "knowledge-old-anchor", CaseID: caseID, Kind: "invariant", Title: "Customer should exist", Statement: "The customer is present in CRM", EvidenceRefs: []string{"evidence-" + run.Run.ID}}
	request := HostedKnowledgeAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "knowledge-old-anchor-save", Type: "save-draft", Proposal: &proposal}
	if result, err := service.KnowledgeAction(ctx, "actor", request); err != nil || result.Proposal == nil {
		t.Fatalf("durable old evidence refused: %+v %v", result, err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCaseRunLinksCollection, detectiveCaseRunLinkID(caseID, run.Run.ID))
		return tx.Delete(txCtx, r.Key())
	}); err != nil {
		t.Fatal(err)
	}
	proposal.ID = "knowledge-unlinked-anchor"
	request.OperationID, request.Proposal = "knowledge-unlinked-anchor-save", &proposal
	if _, err := service.KnowledgeAction(ctx, "actor", request); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unlinked old run became knowledge evidence: %v", err)
	}
	request.OperationID, proposal.ID = "knowledge-missing-case-save", "knowledge-missing-case"
	proposal.CaseID = "deleted-case"
	if _, err := service.KnowledgeAction(ctx, "actor", request); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("missing Case became knowledge evidence: %v", err)
	}
	proposal.CaseID, proposal.ID = caseID, "knowledge-non-run-anchor"
	proposal.EvidenceRefs = []string{"missing-note"}
	request.OperationID = "knowledge-non-run-anchor-save"
	if _, err := service.KnowledgeAction(ctx, "actor", request); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unrecorded note became knowledge evidence: %v", err)
	}
	proposal.ID, proposal.EvidenceRefs = "knowledge-missing-run", []string{"evidence-missing-run"}
	request.OperationID = "knowledge-missing-run-save"
	if _, err := service.KnowledgeAction(ctx, "actor", request); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("missing run became knowledge evidence: %v", err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		linkRecord, link := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCaseRunLinksCollection, detectiveCaseRunLinkID(caseID, run.Run.ID))
		if err := tx.Get(txCtx, linkRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		link.Payload, err = json.Marshal(detective.CaseRunLink{CaseID: caseID, RunID: run.Run.ID, Actor: "actor", At: run.Run.StartedAt})
		if err != nil {
			return err
		}
		return tx.Insert(txCtx, linkRecord)
	}); err != nil {
		t.Fatal(err)
	}
	proposal.ID, proposal.EvidenceRefs = "knowledge-nonterminal-run", []string{"evidence-" + run.Run.ID}
	request.OperationID = "knowledge-nonterminal-run-save"
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveRunsCollection, run.Run.ID)
		if err := tx.Get(txCtx, r); err != nil {
			return err
		}
		var stored detective.CheckRun
		if err := json.Unmarshal(doc.Payload, &stored); err != nil {
			return err
		}
		stored.ExecutionStatus = "running"
		encoded, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		doc.Payload = encoded
		return tx.Set(txCtx, r)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.KnowledgeAction(ctx, "actor", request); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("nonterminal run became knowledge evidence: %v", err)
	}
}
