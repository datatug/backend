// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func knowledgeTestFixture(t *testing.T) (*DetectiveService, models4datatug.SharedProjectRef, string) {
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
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "knowledge-cov-demo"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		OperationID: "cov-case-op",
		ActionRequest: detective.ActionRequest{
			Project: ref.ProjectID,
			Type:    "create-case",
			Case: &detective.Case{
				ID:    "cov-case",
				Title: "Coverage Case",
				Evidence: []detective.EvidenceRef{
					{ID: "ev-1", Kind: "external", Ref: "ref-1"},
				},
				Findings: []detective.Finding{
					{ID: "find-1", Text: "Finding 1", Status: "confirmed", EvidenceRefs: []string{"ev-1"}},
				},
			},
		},
	})
	if err != nil || created.Case == nil {
		t.Fatalf("failed to create case: %v", err)
	}
	return service, ref, created.Case.ID
}

func TestKnowledgeProposals_CorruptRecord(t *testing.T) {
	service, ref, _ := knowledgeTestFixture(t)
	ctx := context.Background()

	// Insert a corrupt document in DetectiveKnowledgeCollection
	corruptDoc := models4datatug.DetectiveDocument{
		Version:   1,
		SpaceID:   ref.SpaceID,
		ProjectID: ref.ProjectID,
		Kind:      models4datatug.DetectiveKnowledgeCollection,
		ID:        "corrupt-proposal",
		Revision:  1,
		Payload:   []byte(`{"id": "-invalid-id"}`),
		UpdatedAt: time.Now().UTC(),
	}
	rec := record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveKnowledgeCollection, "corrupt-proposal"), &corruptDoc)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, rec)
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := service.KnowledgeProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, ""); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on corrupt proposal, got %v", err)
	}
}

func TestKnowledgeActionShape_EdgeCases(t *testing.T) {
	// 1. Review note too long or with null byte
	badNote := HostedKnowledgeAction{
		ReviewNote: "note with \x00 null byte",
	}
	if knowledgeActionShape(badNote) {
		t.Fatal("expected false for review note with null byte")
	}
	longNote := HostedKnowledgeAction{
		ReviewNote: strings.Repeat("x", 2001),
	}
	if knowledgeActionShape(longNote) {
		t.Fatal("expected false for too long review note")
	}

	// 2. Unknown action type
	if knowledgeActionShape(HostedKnowledgeAction{Type: "unknown-type"}) {
		t.Fatal("expected false for unknown action type")
	}

	// 3. save-draft with nil proposal
	if knowledgeActionShape(HostedKnowledgeAction{Type: "save-draft", Proposal: nil}) {
		t.Fatal("expected false for nil proposal")
	}

	// 3b. save-draft with invalid kind
	p := HostedKnowledgeProposal{
		ID:           "prop-1",
		CaseID:       "case-1",
		Kind:         "invalid-kind-xyz",
		Title:        "Title",
		Statement:    "Statement",
		EvidenceRefs: []string{"ev-1"},
	}
	if knowledgeActionShape(HostedKnowledgeAction{Type: "save-draft", Proposal: &p}) {
		t.Fatal("expected false for invalid proposal kind")
	}

	// 4. save-draft with duplicate finding refs
	p.Kind = "invariant"
	p.FindingRefs = []string{"find-1", "find-1"}
	if knowledgeActionShape(HostedKnowledgeAction{Type: "save-draft", Proposal: &p}) {
		t.Fatal("expected false for duplicate finding refs")
	}

	// 5. review with nil ProposalID
	if knowledgeActionShape(HostedKnowledgeAction{Type: "review", ProposalID: ""}) {
		t.Fatal("expected false for empty ProposalID on review")
	}

	// 6. Target validation edge cases
	badTarget := &HostedKnowledgeTarget{
		System:     "meaninggraph",
		Repository: "repo with spaces",
	}
	if validKnowledgeTarget(badTarget) {
		t.Fatal("expected false for repository with spaces")
	}
	badTarget2 := &HostedKnowledgeTarget{
		System:           "meaninggraph",
		Repository:       "owner/repo",
		ResourceID:       "res\x00null",
		ExpectedRevision: "rev",
	}
	if validKnowledgeTarget(badTarget2) {
		t.Fatal("expected false for resourceID with null")
	}
}

func TestKnowledgeAction_DraftAndReviewErrors(t *testing.T) {
	service, ref, caseID := knowledgeTestFixture(t)
	ctx := context.Background()

	// 1. IfMatch != 0 on new draft
	p := HostedKnowledgeProposal{
		ID:           "new-proposal-1",
		CaseID:       caseID,
		Kind:         "invariant",
		Title:        "Title",
		Statement:    "Statement",
		EvidenceRefs: []string{"ev-1"},
	}
	req := HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-ifmatch-nonzero",
		IfMatch:     5,
		Type:        "save-draft",
		Proposal:    &p,
	}
	if _, err := service.KnowledgeAction(ctx, "actor", req); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on non-zero IfMatch for new draft, got %v", err)
	}

}

func TestKnowledgeAction_CorruptOldProposal(t *testing.T) {
	service, ref, _ := knowledgeTestFixture(t)
	ctx := context.Background()

	corruptDoc := models4datatug.DetectiveDocument{
		Version:   1,
		SpaceID:   ref.SpaceID,
		ProjectID: ref.ProjectID,
		Kind:      models4datatug.DetectiveKnowledgeCollection,
		ID:        "corrupt-old-prop",
		Revision:  1,
		Payload:   []byte("12345"),
		UpdatedAt: time.Now().UTC(),
	}
	rec := record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveKnowledgeCollection, "corrupt-old-prop"), &corruptDoc)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, rec)
	}); err != nil {
		t.Fatal(err)
	}

	reqCorrupt := HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-corrupt-read",
		Type:        "review",
		ProposalID:  "corrupt-old-prop",
		IfMatch:     1,
	}
	if _, err := service.KnowledgeAction(ctx, "actor", reqCorrupt); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on corrupt old proposal, got %v", err)
	}
}

func TestKnowledgeAction_CorruptDocumentValidation(t *testing.T) {
	service, ref, _ := knowledgeTestFixture(t)
	ctx := context.Background()

	// Insert document where doc.Validate fails (invalid json)
	corruptDoc := models4datatug.DetectiveDocument{
		Version:   1,
		SpaceID:   ref.SpaceID,
		ProjectID: ref.ProjectID,
		Kind:      models4datatug.DetectiveKnowledgeCollection,
		ID:        "corrupt-doc-invalid",
		Revision:  1,
		Payload:   []byte("not valid json"),
		UpdatedAt: time.Now().UTC(),
	}
	rec := record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveKnowledgeCollection, "corrupt-doc-invalid"), &corruptDoc)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, rec)
	}); err != nil {
		t.Fatal(err)
	}

	reqCorrupt := HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-corrupt-doc-read",
		Type:        "review",
		ProposalID:  "corrupt-doc-invalid",
		IfMatch:     1,
	}
	if _, err := service.KnowledgeAction(ctx, "actor", reqCorrupt); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on corrupt document validation, got %v", err)
	}
}

func TestKnowledgeAction_ReviewDoubleReviewConflict(t *testing.T) {
	service, ref, caseID := knowledgeTestFixture(t)
	ctx := context.Background()
	pValid := HostedKnowledgeProposal{
		ID:           "valid-prop-for-double-review",
		CaseID:       caseID,
		Kind:         "invariant",
		Title:        "Title",
		Statement:    "Statement",
		EvidenceRefs: []string{"ev-1"},
	}
	resDraft, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-save-valid-draft",
		Type:        "save-draft",
		Proposal:    &pValid,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-review-1",
		Type:        "review",
		ProposalID:  resDraft.Proposal.ID,
		IfMatch:     resDraft.Proposal.Version,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Try to reject or review when status is already "reviewed"
	_, err = service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-review-already-reviewed",
		Type:        "reject",
		ProposalID:  resDraft.Proposal.ID,
		IfMatch:     resDraft.Proposal.Version + 1,
	})
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict when reviewing non-draft, got %v", err)
	}

	// 4. Update an existing draft (r.Exists() == true)
	pUpdate := HostedKnowledgeProposal{
		ID:           "valid-prop-for-update",
		CaseID:       caseID,
		Kind:         "invariant",
		Title:        "Title V1",
		Statement:    "Statement V1",
		EvidenceRefs: []string{"ev-1"},
	}
	resDraft1, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-save-v1",
		Type:        "save-draft",
		Proposal:    &pUpdate,
	})
	if err != nil {
		t.Fatal(err)
	}

	pUpdate.Title = "Title V2"
	resDraft2, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-save-v2",
		Type:        "save-draft",
		IfMatch:     resDraft1.Proposal.Version,
		Proposal:    &pUpdate,
	})
	if err != nil || resDraft2.Proposal.Version != 2 || resDraft2.Proposal.Title != "Title V2" {
		t.Fatalf("expected successful update of existing draft, got %+v, %v", resDraft2, err)
	}

	// 5. Unauthorized actor on KnowledgeAction
	_, err = service.KnowledgeAction(ctx, "other-unauthorized", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-unauth",
		Type:        "save-draft",
		Proposal:    &pUpdate,
	})
	if !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized on foreign actor, got %v", err)
	}
}

func TestKnowledgeAction_MissingCaseValidation(t *testing.T) {
	service, ref, caseID := knowledgeTestFixture(t)
	ctx := context.Background()

	p := HostedKnowledgeProposal{
		ID:           "prop-missing-case-test",
		CaseID:       caseID,
		Kind:         "invariant",
		Title:        "Title",
		Statement:    "Statement",
		EvidenceRefs: []string{"ev-1"},
	}
	draft, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-draft-before-delete-case",
		Type:        "save-draft",
		Proposal:    &p,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Delete the case from DB
	caseRec := record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, caseID), new(models4datatug.DetectiveDocument))
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, caseRec.Key())
	}); err != nil {
		t.Fatal(err)
	}

	// Review should fail with ErrDetectiveInvalid
	_, err = service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-review-missing-case",
		Type:        "review",
		ProposalID:  draft.Proposal.ID,
		IfMatch:     draft.Proposal.Version,
	})
	if !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on review with missing case, got %v", err)
	}
}

func TestKnowledgeAction_ExportMissingCaseValidation(t *testing.T) {
	service, ref, caseID := knowledgeTestFixture(t)
	ctx := context.Background()

	p := HostedKnowledgeProposal{
		ID:           "prop-export-missing-case",
		CaseID:       caseID,
		Kind:         "invariant",
		Title:        "Title",
		Statement:    "Statement",
		EvidenceRefs: []string{"ev-1"},
	}
	draft, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-draft-for-export",
		Type:        "save-draft",
		Proposal:    &p,
	})
	if err != nil {
		t.Fatal(err)
	}

	reviewed, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-review-for-export",
		Type:        "review",
		ProposalID:  draft.Proposal.ID,
		IfMatch:     draft.Proposal.Version,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Delete the case from DB before export
	caseRec := record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, caseID), new(models4datatug.DetectiveDocument))
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, caseRec.Key())
	}); err != nil {
		t.Fatal(err)
	}

	// Export should fail with ErrDetectiveInvalid
	_, err = service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-export-missing-case",
		Type:        "export",
		ProposalID:  reviewed.Proposal.ID,
		IfMatch:     reviewed.Proposal.Version,
		Target: &HostedKnowledgeTarget{
			System:           "meaninggraph",
			Repository:       "owner/repo",
			ResourceID:       "res-1",
			ExpectedRevision: "rev-1",
		},
	})
	if !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on export with missing case, got %v", err)
	}
}

func TestKnowledgeAction_CatalogCapacity(t *testing.T) {
	service, ref, caseID := knowledgeTestFixture(t)
	ctx := context.Background()

	// Fill DetectiveKnowledgeCollection up to detectiveCatalogLimit (200)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < detectiveCatalogLimit; i++ {
			id := fmt.Sprintf("cap-prop-%03d", i)
			r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveKnowledgeCollection, id)
			prop := HostedKnowledgeProposal{ID: id, CaseID: caseID, Kind: "invariant", Title: id, Statement: id, Version: 1, Status: "draft"}
			if err := writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveKnowledgeCollection, id, 1, prop, sharedTestTime); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	p := HostedKnowledgeProposal{
		ID:           "prop-over-capacity",
		CaseID:       caseID,
		Kind:         "invariant",
		Title:        "Title",
		Statement:    "Statement",
		EvidenceRefs: []string{"ev-1"},
	}
	_, err := service.KnowledgeAction(ctx, "actor", HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-draft-over-capacity",
		Type:        "save-draft",
		Proposal:    &p,
	})
	if !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity, got %v", err)
	}
}

type knowledgeFaultTx struct {
	dal.ReadwriteTransaction
	failKeyContains string
	failSet         bool
	failAudit       bool
}

func (tx *knowledgeFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.failKeyContains != "" && strings.Contains(r.Key().String(), tx.failKeyContains) {
		return errors.New("simulated tx.Get error")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx *knowledgeFaultTx) Set(ctx context.Context, r record.Record) error {
	if tx.failSet {
		return errors.New("simulated tx.Set error")
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func (tx *knowledgeFaultTx) Insert(ctx context.Context, r record.Record, opts ...dal.InsertOption) error {
	if tx.failAudit && strings.Contains(r.Key().String(), models4datatug.DetectiveAuditCollection) {
		return errors.New("simulated tx.Insert audit error")
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, opts...)
}

func TestKnowledgeAction_DBFaults(t *testing.T) {
	service, ref, caseID := knowledgeTestFixture(t)
	ctx := context.Background()
	origDB := service.project.db

	p := HostedKnowledgeProposal{
		ID:           "prop-faults",
		CaseID:       caseID,
		Kind:         "invariant",
		Title:        "Title",
		Statement:    "Statement",
		EvidenceRefs: []string{"ev-1"},
	}
	draftReq := HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-fault-draft",
		Type:        "save-draft",
		Proposal:    &p,
	}

	// 1. tx.Get failure on receipt record (line 129)
	service.project.db = sharedFaultDB{
		DB: origDB,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &knowledgeFaultTx{
				ReadwriteTransaction: tx,
				failKeyContains:      models4datatug.DetectiveReceiptsCollection,
			}
		},
	}
	if _, err := service.KnowledgeAction(ctx, "actor", draftReq); err == nil || !strings.Contains(err.Error(), "simulated tx.Get error") {
		t.Fatalf("expected simulated tx.Get error, got %v", err)
	}

	// Create the draft with origDB so it exists
	service.project.db = origDB
	createdDraft, err := service.KnowledgeAction(ctx, "actor", draftReq)
	if err != nil {
		t.Fatal(err)
	}

	// 2. tx.Set failure in writeDetectiveDocument (line 208)
	service.project.db = sharedFaultDB{
		DB: origDB,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &knowledgeFaultTx{
				ReadwriteTransaction: tx,
				failSet:              true,
			}
		},
	}
	reviewReq := HostedKnowledgeAction{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "op-fault-set",
		Type:        "review",
		ProposalID:  createdDraft.Proposal.ID,
		IfMatch:     createdDraft.Proposal.Version,
	}
	if _, err := service.KnowledgeAction(ctx, "actor", reviewReq); err == nil || !strings.Contains(err.Error(), "simulated tx.Set error") {
		t.Fatalf("expected simulated tx.Set error, got %v", err)
	}

	// 3. tx.Insert failure in writeDetectiveAudit (line 212)
	service.project.db = sharedFaultDB{
		DB: origDB,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &knowledgeFaultTx{
				ReadwriteTransaction: tx,
				failAudit:            true,
			}
		},
	}
	reviewReq.OperationID = "op-fault-audit"
	if _, err := service.KnowledgeAction(ctx, "actor", reviewReq); err == nil || !strings.Contains(err.Error(), "simulated tx.Insert audit error") {
		t.Fatalf("expected simulated tx.Insert audit error, got %v", err)
	}

	service.project.db = origDB
}
