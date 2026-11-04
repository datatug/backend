package facade4datatug

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

// HostedKnowledgeProposal is a private, reviewable discovery. An exported
// proposal is a typed portable record; no route writes it to a public
// MeaningGraph or ModelSpec registry without that registry's own authority.
type HostedKnowledgeProposal struct {
	ID           string                   `json:"id"`
	CaseID       string                   `json:"caseId"`
	Kind         string                   `json:"kind"` // field-meaning | relationship | invariant | query | scenario
	Title        string                   `json:"title"`
	Statement    string                   `json:"statement"`
	EvidenceRefs []string                 `json:"evidenceRefs"`
	FindingRefs  []string                 `json:"findingRefs,omitempty"`
	ClaimStatus  string                   `json:"claimStatus"` // hypothesis | confirmed
	Status       string                   `json:"status"`      // draft | reviewed | rejected
	Version      int64                    `json:"version"`
	CreatedAt    time.Time                `json:"createdAt"`
	CreatedBy    string                   `json:"createdBy"`
	ReviewedAt   time.Time                `json:"reviewedAt,omitempty"`
	ReviewedBy   string                   `json:"reviewedBy,omitempty"`
	ReviewNote   string                   `json:"reviewNote,omitempty"`
	Handoffs     []HostedKnowledgeHandoff `json:"handoffs,omitempty"`
}

// A handoff identifies a specific external resource and the revision the
// reviewer expects to change. It is a private portable record, not a write to
// MeaningGraph or ModelSpec and not a claim that either accepted the proposal.
type HostedKnowledgeTarget struct {
	System           string `json:"system"` // meaninggraph | modelspec
	Repository       string `json:"repository"`
	ResourceID       string `json:"resourceId"`
	ExpectedRevision string `json:"expectedRevision"`
}

type HostedKnowledgeHandoff struct {
	Kind            string                `json:"kind"`
	Status          string                `json:"status"` // ready-for-target-review
	Target          HostedKnowledgeTarget `json:"target"`
	ProposalID      string                `json:"proposalId"`
	ProposalVersion int64                 `json:"proposalVersion"`
	CaseID          string                `json:"caseId"`
	ClaimStatus     string                `json:"claimStatus"`
	Statement       string                `json:"statement"`
	EvidenceRefs    []string              `json:"evidenceRefs"`
	FindingRefs     []string              `json:"findingRefs,omitempty"`
	PreparedAt      time.Time             `json:"preparedAt"`
	PreparedBy      string                `json:"preparedBy"`
	Receipt         string                `json:"receipt"`
}

type HostedKnowledgeAction struct {
	Storage     string                   `json:"storage"`
	SpaceID     string                   `json:"spaceID"`
	Project     string                   `json:"project"`
	OperationID string                   `json:"operationId"`
	IfMatch     int64                    `json:"ifMatch,omitempty"`
	Type        string                   `json:"type"` // save-draft | review | reject | export
	Proposal    *HostedKnowledgeProposal `json:"proposal,omitempty"`
	ProposalID  string                   `json:"proposalId,omitempty"`
	ReviewNote  string                   `json:"reviewNote,omitempty"`
	Target      *HostedKnowledgeTarget   `json:"target,omitempty"`
}

type HostedKnowledgeResponse struct {
	Proposal *HostedKnowledgeProposal `json:"proposal,omitempty"`
	Export   *HostedKnowledgeHandoff  `json:"export,omitempty"`
	Receipt  string                   `json:"receipt"`
}

type HostedKnowledgePage struct {
	Proposals  []HostedKnowledgeProposal `json:"proposals"`
	NextCursor string                    `json:"nextCursor,omitempty"`
	HasMore    bool                      `json:"hasMore"`
}

func (s *DetectiveService) KnowledgeProposals(ctx context.Context, actor, space, project, after string) (HostedKnowledgePage, error) {
	page := HostedKnowledgePage{Proposals: []HostedKnowledgeProposal{}}
	if s == nil || detectiveScope(actor, space, project) != nil || after != "" && !detectiveID(after) {
		return page, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.detectiveAccess(txCtx, tx, actor, space, project, false); err != nil {
			return err
		}
		return listDetectiveDocuments(txCtx, tx, space, project, models4datatug.DetectiveKnowledgeCollection, after, 51, func(raw []byte) error {
			var proposal HostedKnowledgeProposal
			if err := json.Unmarshal(raw, &proposal); err != nil || !detectiveID(proposal.ID) {
				return ErrDetectiveUnavailable
			}
			page.Proposals = append(page.Proposals, proposal)
			return nil
		})
	})
	if err != nil {
		return HostedKnowledgePage{}, err
	}
	if len(page.Proposals) > 50 {
		page.Proposals = page.Proposals[:50]
		page.HasMore = true
		page.NextCursor = page.Proposals[49].ID
	}
	return page, nil
}

func (s *DetectiveService) KnowledgeAction(ctx context.Context, actor string, request HostedKnowledgeAction) (HostedKnowledgeResponse, error) {
	var response HostedKnowledgeResponse
	if s == nil || request.Storage != models4datatug.FirestoreStoreID || detectiveScope(actor, request.SpaceID, request.Project) != nil || !detectiveID(request.OperationID) || request.IfMatch < 0 || !knowledgeActionShape(request) {
		return response, ErrDetectiveInvalid
	}
	digest, _ := models4datatug.DetectiveRequestDigest(request.SpaceID, request.Project, actor, "knowledge:"+request.Type, request)
	err := s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if _, err := s.detectiveAccess(txCtx, tx, actor, request.SpaceID, request.Project, true); err != nil {
			return err
		}
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, rr); err != nil && !record.IsNotFound(err) {
			return err
		}
		if rr.Exists() {
			if !receipt.MatchesReplay(request.SpaceID, request.Project, actor, request.OperationID, "knowledge:"+request.Type, digest) || json.Unmarshal(receipt.Response, &response) != nil {
				return ErrDetectiveConflict
			}
			return nil
		}
		id := request.ProposalID
		if request.Proposal != nil {
			id = request.Proposal.ID
		}
		r, doc, err := readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveKnowledgeCollection, id)
		if err != nil {
			return err
		}
		var old HostedKnowledgeProposal
		if r.Exists() && json.Unmarshal(doc.Payload, &old) != nil {
			return ErrDetectiveUnavailable
		}
		at := s.now().UTC()
		var next HostedKnowledgeProposal
		switch request.Type {
		case "save-draft":
			if r.Exists() {
				if old.Status != "draft" || request.IfMatch != old.Version || request.Proposal.CaseID != old.CaseID {
					return ErrDetectiveConflict
				}
			} else if request.IfMatch != 0 {
				return ErrDetectiveConflict
			}
			if err := s.validateKnowledgeEvidence(txCtx, tx, request.SpaceID, request.Project, *request.Proposal); err != nil {
				return err
			}
			next = *request.Proposal
			if next.ClaimStatus == "" {
				next.ClaimStatus = "hypothesis"
			}
			next.Status = "draft"
			next.Version = request.IfMatch + 1
			next.Handoffs = nil
			if r.Exists() {
				next.CreatedAt, next.CreatedBy = old.CreatedAt, old.CreatedBy
			} else {
				if err := ensureDetectiveCatalogCapacity(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveKnowledgeCollection, false); err != nil {
					return err
				}
				next.CreatedAt, next.CreatedBy = at, actor
			}
			next.ReviewedAt, next.ReviewedBy, next.ReviewNote = time.Time{}, "", ""
		case "review", "reject":
			if !r.Exists() || request.IfMatch != old.Version || old.Status != "draft" {
				return ErrDetectiveConflict
			}
			if err := s.validateKnowledgeEvidence(txCtx, tx, request.SpaceID, request.Project, old); err != nil {
				return err
			}
			next = old
			next.Status, next.Version = "reviewed", old.Version+1
			if request.Type == "reject" {
				next.Status = "rejected"
			}
			next.ReviewedAt, next.ReviewedBy, next.ReviewNote = at, actor, request.ReviewNote
		case "export":
			if !r.Exists() || request.IfMatch != old.Version || old.Status != "reviewed" {
				return ErrDetectiveConflict
			}
			if len(old.Handoffs) >= 20 {
				return ErrDetectiveCapacity
			}
			if err := s.validateKnowledgeEvidence(txCtx, tx, request.SpaceID, request.Project, old); err != nil {
				return err
			}
			response.Export = &HostedKnowledgeHandoff{Kind: "knowledge-handoff", Status: "ready-for-target-review", Target: *request.Target, ProposalID: old.ID, ProposalVersion: old.Version, CaseID: old.CaseID, ClaimStatus: old.ClaimStatus, Statement: old.Statement, EvidenceRefs: append([]string(nil), old.EvidenceRefs...), FindingRefs: append([]string(nil), old.FindingRefs...), PreparedAt: at, PreparedBy: actor, Receipt: request.OperationID}
			next = old
			next.Version++
			next.Handoffs = append(append([]HostedKnowledgeHandoff(nil), old.Handoffs...), *response.Export)
		}
		persistReferences, err := prepareUnprojectedProjectWrite(txCtx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.Project}, at)
		if err != nil {
			return err
		}
		if err := persistReferences(); err != nil {
			return err
		}
		if err := writeDetectiveDocument(txCtx, tx, r, doc, request.SpaceID, request.Project, models4datatug.DetectiveKnowledgeCollection, id, next.Version, next, at); err != nil {
			return err
		}
		response.Proposal, response.Receipt = &next, request.OperationID
		if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID, detective.AuditEvent{ID: request.OperationID, At: at, Actor: actor, Project: request.Project, Action: "knowledge:" + request.Type, CaseID: next.CaseID}); err != nil {
			return err
		}
		encoded, _ := detectiveJSON(response)
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, Action: "knowledge:" + request.Type, RequestDigest: digest, Response: encoded, CreatedAt: at}
		return tx.Insert(txCtx, rr)
	})
	return response, err
}

func knowledgeActionShape(request HostedKnowledgeAction) bool {
	if len(request.ReviewNote) > 2000 || strings.ContainsAny(request.ReviewNote, "\x00") {
		return false
	}
	switch request.Type {
	case "save-draft":
		p := request.Proposal
		if p == nil || request.Target != nil || request.ProposalID != "" || !detectiveID(p.ID) || !detectiveID(p.CaseID) || len(p.Title) == 0 || len(p.Title) > 200 || len(p.Statement) == 0 || len(p.Statement) > 4000 || len(p.EvidenceRefs) == 0 || len(p.EvidenceRefs) > 20 || len(p.FindingRefs) > 20 || request.ReviewNote != "" || p.ClaimStatus != "" && p.ClaimStatus != "hypothesis" && p.ClaimStatus != "confirmed" {
			return false
		}
		if p.Kind != "field-meaning" && p.Kind != "relationship" && p.Kind != "invariant" && p.Kind != "query" && p.Kind != "scenario" {
			return false
		}
		seen := map[string]bool{}
		for _, ref := range p.EvidenceRefs {
			if !detectiveID(ref) || seen[ref] {
				return false
			}
			seen[ref] = true
		}
		for _, ref := range p.FindingRefs {
			if !detectiveID(ref) || seen["finding:"+ref] {
				return false
			}
			seen["finding:"+ref] = true
		}
		return true
	case "review", "reject", "export":
		if request.Proposal != nil || !detectiveID(request.ProposalID) {
			return false
		}
		if request.Type == "export" {
			return request.ReviewNote == "" && validKnowledgeTarget(request.Target)
		}
		return request.Target == nil
	default:
		return false
	}
}

func validKnowledgeTarget(target *HostedKnowledgeTarget) bool {
	if target == nil || target.System != "meaninggraph" && target.System != "modelspec" {
		return false
	}
	if !strings.Contains(target.Repository, "/") || strings.ContainsAny(target.Repository, " \t") {
		return false
	}
	for _, value := range []string{target.Repository, target.ResourceID, target.ExpectedRevision} {
		if value == "" || len(value) > 512 || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n") {
			return false
		}
	}
	return true
}

func (s *DetectiveService) validateKnowledgeEvidence(ctx context.Context, tx dal.ReadTransaction, space, project string, p HostedKnowledgeProposal) error {
	var c detective.Case
	if err := readDetectiveTyped(ctx, tx, space, project, models4datatug.DetectiveCasesCollection, p.CaseID, &c); err != nil {
		return keepTxAbort(ErrDetectiveInvalid, err)
	}
	for _, ref := range p.EvidenceRefs {
		found := false
		for _, evidence := range c.Evidence {
			if evidence.ID == ref {
				found = true
				break
			}
		}
		if !found {
			// The Case is a bounded recent projection. An older Check-run
			// evidence anchor remains authoritative in its durable run and
			// Case-run link, even when no Finding pins it in the Case document.
			runID, ok := strings.CutPrefix(ref, "evidence-")
			if !ok || !detectiveID(runID) {
				return ErrDetectiveInvalid
			}
			run, err := readDetectiveRun(ctx, tx, space, project, runID)
			if err != nil || run.ID != runID || run.CaseID != p.CaseID || run.ExecutionStatus != "completed" {
				return keepTxAbort(ErrDetectiveInvalid, err)
			}
			linked, err := hasDetectiveCaseRunLink(ctx, tx, space, project, p.CaseID, runID)
			if err != nil || !linked {
				return keepTxAbort(ErrDetectiveInvalid, err)
			}
		}
	}
	if p.ClaimStatus == "confirmed" && len(p.FindingRefs) == 0 {
		return ErrDetectiveInvalid
	}
	confirmedEvidence := make(map[string]bool)
	for _, ref := range p.FindingRefs {
		found := false
		for _, finding := range c.Findings {
			if finding.ID == ref && (p.ClaimStatus != "confirmed" || finding.Status == "confirmed") {
				found = true
				for _, evidenceRef := range finding.EvidenceRefs {
					confirmedEvidence[evidenceRef] = true
				}
				break
			}
		}
		if !found {
			return ErrDetectiveInvalid
		}
	}
	if p.ClaimStatus == "confirmed" {
		for _, ref := range p.EvidenceRefs {
			if !confirmedEvidence[ref] {
				return ErrDetectiveInvalid
			}
		}
	}
	return nil
}
