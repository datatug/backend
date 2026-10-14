package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/strongo/aichat/ai"
)

const aiProposalLimit = 200
const aiProposalPageSize = 50

type HostedAIProjectRef struct {
	Storage string `json:"storage"`
	SpaceID string `json:"spaceID"`
	Project string `json:"project"`
}

type HostedAIGenerate struct {
	HostedAIProjectRef
	OperationID    string               `json:"operationId"`
	Text           string               `json:"text"`
	CaseID         string               `json:"caseId,omitempty"`
	ExpectedCounts map[string]int       `json:"expectedCounts,omitempty"`
	Sources        []detectiveai.Source `json:"sources,omitempty"`
}

type HostedAIReview struct {
	HostedAIProjectRef
	Type    string                            `json:"type"`
	Draft   *detectiveai.ReviewedDraftRequest `json:"draft,omitempty"`
	Context *detectiveai.ContextReviewRequest `json:"context,omitempty"`
}

type HostedAIConfirm struct {
	HostedAIProjectRef
	detectiveai.ConfirmRequest
}

type HostedAIPage struct {
	Proposals  []detectiveai.Proposal `json:"proposals"`
	HasMore    bool                   `json:"hasMore"`
	NextCursor string                 `json:"nextCursor,omitempty"`
}

func aiProjectScope(actor string, ref HostedAIProjectRef) (detectiveai.Scope, error) {
	if ref.Storage != models4datatug.FirestoreStoreID || detectiveScope(actor, ref.SpaceID, ref.Project) != nil {
		return detectiveai.Scope{}, ErrDetectiveInvalid
	}
	return detectiveai.Scope{Key: ref.SpaceID + ":" + models4datatug.DetectiveProjectScopeKey(ref.Storage, ref.Project, ""), Project: ref.Project, Actor: actor}, nil
}

type hostedAIPorts struct {
	s     *DetectiveService
	space string
	scope detectiveai.Scope
}

func (p hostedAIPorts) Get(ctx context.Context, id string) (detectiveai.Proposal, error) {
	var proposal detectiveai.Proposal
	if !detectiveID(id) {
		return proposal, detectiveai.ErrInvalid
	}
	err := p.s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := p.s.detectiveAccess(txCtx, tx, p.scope.Actor, p.space, p.scope.Project, true)
		if err != nil {
			return err
		}
		if err := p.getInTx(txCtx, tx, id, &proposal); err != nil {
			return err
		}
		if err := p.authorizeProposalInTx(txCtx, tx, access, proposal); err != nil {
			return err
		}
		return p.authorizeSourcesInTx(txCtx, tx, proposal.Sources)
	})
	return proposal, err
}

func (p hostedAIPorts) getInTx(ctx context.Context, tx dal.ReadTransaction, id string, proposal *detectiveai.Proposal) error {
	r, doc, err := readDetectiveDocument(ctx, tx, p.space, p.scope.Project, models4datatug.DetectiveAIProposalsCollection, id)
	if err != nil {
		return err
	}
	if !r.Exists() {
		return detective.ErrNotFound
	}
	if doc.Revision != 1 || json.Unmarshal(doc.Payload, proposal) != nil || proposal.ID != id || proposal.Scope != p.scope {
		return detectiveai.ErrUnauthorized
	}
	return nil
}

func (p hostedAIPorts) Save(ctx context.Context, proposal detectiveai.Proposal) error {
	if proposal.Scope != p.scope || !detectiveID(proposal.ID) {
		return detectiveai.ErrUnauthorized
	}
	return p.s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := p.s.detectiveAccess(txCtx, tx, p.scope.Actor, p.space, p.scope.Project, true)
		if err != nil {
			return err
		}
		if err := p.authorizeProposalInTx(txCtx, tx, access, proposal); err != nil {
			return err
		}
		current, err := p.s.aiSnapshotInTx(txCtx, tx, p.scope.Actor, p.space, p.scope.Project)
		if err != nil {
			return err
		}
		if current.CatalogRevision != proposal.Basis.CatalogRevision {
			return detectiveai.ErrStale
		}
		if err := p.authorizeSourcesInTx(txCtx, tx, proposal.Sources); err != nil {
			return err
		}
		if err := ensureDetectiveCatalogCapacity(txCtx, tx, p.space, p.scope.Project, models4datatug.DetectiveAIProposalsCollection, false); err != nil {
			return err
		}
		r, doc, err := readDetectiveDocument(txCtx, tx, p.space, p.scope.Project, models4datatug.DetectiveAIProposalsCollection, proposal.ID)
		if err != nil {
			return err
		}
		if r.Exists() {
			return detective.ErrConflict
		}
		at := p.s.now().UTC()
		if err := writeDetectiveDocument(txCtx, tx, r, doc, p.space, p.scope.Project, models4datatug.DetectiveAIProposalsCollection, proposal.ID, 1, proposal, at); err != nil {
			return err
		}
		return writeDetectiveAudit(txCtx, tx, p.space, p.scope.Project, p.scope.Actor, proposal.ID, detective.AuditEvent{ID: proposal.ID, At: at, Actor: p.scope.Actor, Project: p.scope.Project, Action: "ai-review"})
	})
}

func (p hostedAIPorts) Current(ctx context.Context, _ detectiveai.Scope) (detectiveai.Snapshot, error) {
	var snapshot detectiveai.Snapshot
	err := p.s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		var err error
		snapshot, err = p.s.aiSnapshotInTx(txCtx, tx, p.scope.Actor, p.space, p.scope.Project)
		return err
	})
	return snapshot, err
}

func (p hostedAIPorts) Authorize(ctx context.Context, scope detectiveai.Scope, proposal detectiveai.Proposal) error {
	if scope != p.scope || proposal.Scope != scope {
		return detectiveai.ErrUnauthorized
	}
	return p.s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := p.s.detectiveAccess(txCtx, tx, scope.Actor, p.space, scope.Project, true)
		if err != nil {
			return detectiveai.ErrUnauthorized
		}
		return p.authorizeProposalInTx(txCtx, tx, access, proposal)
	})
}

func (p hostedAIPorts) authorizeProposalInTx(_ context.Context, _ dal.ReadTransaction, access sharedProjectQueryAccess, proposal detectiveai.Proposal) error {
	if !access.CanSave {
		return detectiveai.ErrUnauthorized
	}
	if proposal.Draft.Kind == detectiveai.KindRun {
		if proposal.Draft.Run == nil {
			return detectiveai.ErrUnauthorized
		}
		allowed := false
		for _, environment := range access.Environments {
			if environment == proposal.Draft.Run.Environment {
				allowed = true
				break
			}
		}
		if !access.CanRun || !allowed {
			return detectiveai.ErrUnauthorized
		}
	}
	return nil
}

func (p hostedAIPorts) authorizeRunSourcesInTx(ctx context.Context, tx dal.ReadTransaction, access sharedProjectQueryAccess, checkID, environment string) error {
	catalog, err := detective.LoadCatalog(ctx, checkID, "", detectiveCatalogReader{tx: tx, space: p.space, project: p.scope.Project})
	if err != nil {
		return detectiveai.ErrUnauthorized
	}
	for _, check := range catalog.Checks {
		for _, step := range check.Steps {
			if step.Kind != "query" {
				continue
			}
			folder, id, err := splitDetectiveQueryID(step.QueryID)
			if err != nil {
				return detectiveai.ErrUnauthorized
			}
			r, query := models4datatug.NewSharedProjectQueryRecord(p.space, p.scope.Project, folder, id)
			if tx.Get(ctx, r) != nil || query.Validate() != nil {
				return detectiveai.ErrUnauthorized
			}
			encoded, err := detectiveJSON(query.Query)
			if err != nil || admittedHostedQuerySource(access, environment, encoded) != nil {
				return detectiveai.ErrUnauthorized
			}
		}
	}
	return nil
}

func (p hostedAIPorts) authorizeQueryReceiptInTx(ctx context.Context, tx dal.ReadTransaction, access sharedProjectQueryAccess, queryID string) error {
	folder, id, err := splitDetectiveQueryID(queryID)
	if err != nil {
		return detectiveai.ErrUnauthorized
	}
	r, query := models4datatug.NewSharedProjectQueryRecord(p.space, p.scope.Project, folder, id)
	if tx.Get(ctx, r) != nil || !r.Exists() || query.Validate() != nil {
		return detectiveai.ErrUnauthorized
	}
	encoded, err := detectiveJSON(query.Query)
	if err != nil {
		return err
	}
	for _, environment := range access.Environments {
		if admittedHostedQuerySource(access, environment, encoded) == nil {
			return nil
		}
	}
	return detectiveai.ErrUnauthorized
}

func (p hostedAIPorts) AuthorizeSources(ctx context.Context, scope detectiveai.Scope, sources []detectiveai.SourceEvidence) error {
	if scope != p.scope {
		return detectiveai.ErrUnauthorized
	}
	return p.s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if _, err := p.s.detectiveAccess(txCtx, tx, scope.Actor, p.space, scope.Project, false); err != nil {
			return err
		}
		return p.authorizeSourcesInTx(txCtx, tx, sources)
	})
}

func (p hostedAIPorts) authorizeSourcesInTx(ctx context.Context, tx dal.ReadTransaction, sources []detectiveai.SourceEvidence) error {
	for _, source := range sources {
		if source.ID == "" || source.Digest == "" || source.Length <= 0 {
			return detectiveai.ErrUnauthorized
		}
		switch source.Kind {
		case "paste":
			if source.Revision != "user-supplied" {
				return detectiveai.ErrUnauthorized
			}
		case "case":
			id := strings.TrimPrefix(source.ID, "case-")
			var current detective.Case
			if id == source.ID || readDetectiveTyped(ctx, tx, p.space, p.scope.Project, models4datatug.DetectiveCasesCollection, id, &current) != nil {
				return detectiveai.ErrUnauthorized
			}
			// A version advanced by this same confirmed Case edit must not make
			// an exact lost-ack retry fail. Fresh confirms still compare the
			// complete proposal Basis in the mutation transaction.
		default:
			return detectiveai.ErrUnauthorized
		}
	}
	return nil
}

func (p hostedAIPorts) PriorReceipt(ctx context.Context, scope detectiveai.Scope, operationID string) (detectiveai.Receipt, bool, error) {
	var prior detectiveai.Receipt
	var found bool
	if scope != p.scope {
		return prior, false, detectiveai.ErrUnauthorized
	}
	err := p.s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := p.s.detectiveAccess(txCtx, tx, scope.Actor, p.space, scope.Project, true)
		if err != nil {
			return err
		}
		r, receipt := models4datatug.NewDetectiveReceiptRecord(p.space, scope.Project, scope.Actor, operationID)
		if err := tx.Get(txCtx, r); err != nil && !record.IsNotFound(err) {
			return err
		}
		if !r.Exists() {
			return nil
		}
		if !strings.HasPrefix(receipt.Action, "ai-confirm-") || receipt.ActorID != scope.Actor || receipt.SpaceID != p.space || receipt.ProjectID != scope.Project || json.Unmarshal(receipt.Response, &prior) != nil {
			return ErrDetectiveConflict
		}
		var proposal detectiveai.Proposal
		if err := p.getInTx(txCtx, tx, prior.ProposalID, &proposal); err != nil {
			return err
		}
		if err := p.authorizeProposalInTx(txCtx, tx, access, proposal); err != nil {
			return err
		}
		if err := p.authorizeSourcesInTx(txCtx, tx, proposal.Sources); err != nil {
			return err
		}
		if proposal.Draft.Kind == detectiveai.KindRun {
			if proposal.Draft.Run == nil {
				return detectiveai.ErrUnauthorized
			}
			h := sha256.Sum256([]byte(p.scope.Key + ":" + p.scope.Actor + ":" + operationID))
			internalID := "ai-run-" + hex.EncodeToString(h[:16])
			ar, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(p.space, scope.Project, scope.Actor, internalID)
			if tx.Get(txCtx, ar) != nil || !ar.Exists() || acceptance.RunID != prior.ResourceID {
				return detectiveai.ErrUnauthorized
			}
			for _, accepted := range acceptance.AcceptedQueries {
				if admittedHostedQuerySource(access, proposal.Draft.Run.Environment, accepted.JSON) != nil {
					return detectiveai.ErrUnauthorized
				}
			}
			if err := p.authorizeRunSourcesInTx(txCtx, tx, access, proposal.Draft.Run.CheckID, proposal.Draft.Run.Environment); err != nil {
				return err
			}
		}
		if proposal.Draft.Kind == detectiveai.KindQuery {
			if err := p.authorizeQueryReceiptInTx(txCtx, tx, access, prior.ResourceID); err != nil {
				return err
			}
		}
		found = true
		return nil
	})
	return prior, found, err
}

type stagedAIStore struct{ proposals []detectiveai.Proposal }

func (s *stagedAIStore) Save(_ context.Context, proposal detectiveai.Proposal) error {
	s.proposals = append(s.proposals, proposal)
	return nil
}
func (s *stagedAIStore) Get(context.Context, string) (detectiveai.Proposal, error) {
	return detectiveai.Proposal{}, detective.ErrNotFound
}

func (s *DetectiveService) AIProposals(ctx context.Context, actor, space, project, after string) (HostedAIPage, error) {
	page := HostedAIPage{Proposals: []detectiveai.Proposal{}}
	if s == nil || detectiveScope(actor, space, project) != nil || after != "" && !detectiveID(after) {
		return page, ErrDetectiveInvalid
	}
	scope, _ := aiProjectScope(actor, HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: project})
	var scanned int
	var last string
	err := s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveAccess(txCtx, tx, actor, space, project, true)
		if err != nil {
			return err
		}
		return listDetectiveDocuments(txCtx, tx, space, project, models4datatug.DetectiveAIProposalsCollection, after, aiProposalPageSize+1, func(raw []byte) error {
			var proposal detectiveai.Proposal
			if json.Unmarshal(raw, &proposal) != nil {
				return ErrDetectiveUnavailable
			}
			scanned++
			if scanned <= aiProposalPageSize {
				last = proposal.ID
				ports := hostedAIPorts{s: s, space: space, scope: scope}
				if proposal.Scope == scope && ports.authorizeProposalInTx(txCtx, tx, access, proposal) == nil && ports.authorizeSourcesInTx(txCtx, tx, proposal.Sources) == nil {
					page.Proposals = append(page.Proposals, proposal)
				}
			}
			return nil
		})
	})
	if err != nil {
		return HostedAIPage{}, err
	}
	if scanned > aiProposalPageSize {
		page.HasMore = true
		page.NextCursor = last
	}
	return page, nil
}

func (s *DetectiveService) AIGenerate(ctx context.Context, actor string, request HostedAIGenerate, provider ai.LLMProvider) (detectiveai.Response, error) {
	var response detectiveai.Response
	scope, err := aiProjectScope(actor, request.HostedAIProjectRef)
	if err != nil || provider == nil || !detectiveID(request.OperationID) || len(request.Text) == 0 || len(request.Text) > 16<<10 || request.CaseID != "" && !detectiveID(request.CaseID) {
		return response, ErrDetectiveInvalid
	}
	if len(request.Sources) == 0 {
		request.Sources = []detectiveai.Source{{ID: "paste-1", Kind: "paste", Revision: "user-supplied", Text: request.Text}}
	}
	for _, source := range request.Sources {
		if source.Kind != "paste" || source.Revision != "user-supplied" || source.ID == "catalog" || strings.HasPrefix(source.ID, "case-") {
			return response, ErrDetectiveInvalid
		}
	}
	digest, err := models4datatug.DetectiveRequestDigest(request.SpaceID, request.Project, actor, "ai-generate", request)
	if err != nil {
		return response, ErrDetectiveInvalid
	}
	var replay bool
	err = s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveAccess(txCtx, tx, actor, request.SpaceID, request.Project, true)
		if err != nil {
			return err
		}
		r, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, r); err != nil && !record.IsNotFound(err) {
			return err
		}
		if !r.Exists() {
			return nil
		}
		if !receipt.MatchesReplay(request.SpaceID, request.Project, actor, request.OperationID, "ai-generate", digest) || json.Unmarshal(receipt.Response, &response) != nil {
			return ErrDetectiveConflict
		}
		for _, proposal := range response.Proposals {
			ports := hostedAIPorts{s: s, space: request.SpaceID, scope: scope}
			if err := ports.authorizeProposalInTx(txCtx, tx, access, proposal); err != nil {
				return err
			}
			if err := ports.authorizeSourcesInTx(txCtx, tx, proposal.Sources); err != nil {
				return err
			}
		}
		replay = true
		return nil
	})
	if err != nil || replay {
		return response, err
	}
	ports := hostedAIPorts{s: s, space: request.SpaceID, scope: scope}
	snapshot, err := ports.Current(ctx, scope)
	if err != nil {
		return response, err
	}
	// The model sees a bounded logical source-template hint. Physical URLs and
	// mappings remain in the server's admitted saved-query records. The hint
	// is ephemeral prompt context, not evidence persisted in a proposal.
	assistantText := request.Text
	if len(snapshot.Queries) != 0 {
		hint := "\n\nExisting saved-query source template IDs for a new query's connectionId:"
		for _, query := range snapshot.Queries {
			entry := " " + query.ID
			if len(assistantText)+len(hint)+len(entry) > 16<<10 {
				break
			}
			hint += entry
		}
		if len(assistantText)+len(hint) <= 16<<10 {
			assistantText += hint
		}
	}
	if request.CaseID != "" {
		var caseValue detective.Case
		err = s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
			if _, err := s.detectiveAccess(txCtx, tx, actor, request.SpaceID, request.Project, false); err != nil {
				return err
			}
			return readDetectiveTyped(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveCasesCollection, request.CaseID, &caseValue)
		})
		if err != nil {
			return response, err
		}
		caseExcerpt, err := json.Marshal(struct {
			Title    string                          `json:"title"`
			Context  map[string]detective.InputValue `json:"context"`
			Findings []detective.Finding             `json:"findings"`
		}{caseValue.Title, caseValue.Context, caseValue.Findings})
		if err != nil || len(caseExcerpt) > 16<<10 {
			return response, ErrDetectiveCapacity
		}
		request.Sources = append(request.Sources, detectiveai.Source{ID: "case-" + request.CaseID, Kind: "case", Revision: fmt.Sprint(caseValue.Version), Text: string(caseExcerpt)})
	}
	staged := &stagedAIStore{}
	response, err = (detectiveai.Assistant{Provider: provider, Store: staged, Now: s.now}).Run(ctx, detectiveai.Request{Scope: scope, Snapshot: snapshot, Text: assistantText, Sources: request.Sources, ExpectedCounts: request.ExpectedCounts})
	if err != nil {
		return response, err
	}
	err = s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.detectiveAccess(txCtx, tx, actor, request.SpaceID, request.Project, true)
		if err != nil {
			return err
		}
		r, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, r); err != nil && !record.IsNotFound(err) {
			return err
		}
		if r.Exists() {
			if !receipt.MatchesReplay(request.SpaceID, request.Project, actor, request.OperationID, "ai-generate", digest) || json.Unmarshal(receipt.Response, &response) != nil {
				return ErrDetectiveConflict
			}
			for _, proposal := range response.Proposals {
				if err := ports.authorizeProposalInTx(txCtx, tx, access, proposal); err != nil {
					return err
				}
				if err := ports.authorizeSourcesInTx(txCtx, tx, proposal.Sources); err != nil {
					return err
				}
			}
			return nil
		}
		current, err := s.aiSnapshotInTx(txCtx, tx, actor, request.SpaceID, request.Project)
		if err != nil {
			return err
		}
		if current.CatalogRevision != snapshot.CatalogRevision {
			return detectiveai.ErrStale
		}
		count := 0
		if err := listDetectiveDocuments(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveAIProposalsCollection, "", aiProposalLimit, func([]byte) error { count++; return nil }); err != nil {
			return err
		}
		if count+len(staged.proposals) > aiProposalLimit {
			return ErrDetectiveCapacity
		}
		// Firestore transactions require every read to precede the first write.
		// Check the complete batch before persisting any proposal.
		type pendingProposal struct {
			proposal detectiveai.Proposal
			record   record.Record
			doc      *models4datatug.DetectiveDocument
		}
		pending := make([]pendingProposal, 0, len(staged.proposals))
		seen := make(map[string]bool, len(staged.proposals))
		for _, proposal := range staged.proposals {
			if seen[proposal.ID] {
				return ErrDetectiveConflict
			}
			seen[proposal.ID] = true
			if err := ports.authorizeProposalInTx(txCtx, tx, access, proposal); err != nil {
				return err
			}
			if err := ports.authorizeSourcesInTx(txCtx, tx, proposal.Sources); err != nil {
				return err
			}
			pr, doc, err := readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveAIProposalsCollection, proposal.ID)
			if err != nil || pr.Exists() {
				return ErrDetectiveConflict
			}
			pending = append(pending, pendingProposal{proposal: proposal, record: pr, doc: doc})
		}
		for _, item := range pending {
			if err := writeDetectiveDocument(txCtx, tx, item.record, item.doc, request.SpaceID, request.Project, models4datatug.DetectiveAIProposalsCollection, item.proposal.ID, 1, item.proposal, s.now().UTC()); err != nil {
				return err
			}
		}
		at := s.now().UTC()
		if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID, detective.AuditEvent{ID: request.OperationID, At: at, Actor: actor, Project: request.Project, Action: "ai-generate", CaseID: request.CaseID}); err != nil {
			return err
		}
		encoded, err := detectiveJSON(response)
		if err != nil {
			return err
		}
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, Action: "ai-generate", RequestDigest: digest, Response: encoded, CreatedAt: at}
		return tx.Insert(txCtx, r)
	})
	return response, err
}

func (s *DetectiveService) AIReview(ctx context.Context, actor string, request HostedAIReview) (detectiveai.Proposal, error) {
	scope, err := aiProjectScope(actor, request.HostedAIProjectRef)
	if err != nil {
		return detectiveai.Proposal{}, err
	}
	ports := hostedAIPorts{s: s, space: request.SpaceID, scope: scope}
	encoded, err := detectiveJSON(request)
	if err != nil {
		return detectiveai.Proposal{}, ErrDetectiveInvalid
	}
	hash := sha256.Sum256(append([]byte(scope.Key+":"+scope.Actor+":"), encoded...))
	id := "review-" + hex.EncodeToString(hash[:16])
	if existing, getErr := ports.Get(ctx, id); getErr == nil {
		return existing, nil
	} else if !errors.Is(getErr, detective.ErrNotFound) {
		return detectiveai.Proposal{}, getErr
	}
	makeID := func() (string, error) { return id, nil }
	switch request.Type {
	case "draft":
		if request.Draft == nil || request.Context != nil {
			return detectiveai.Proposal{}, ErrDetectiveInvalid
		}
		return detectiveai.PrepareReviewedDraft(ctx, scope, *request.Draft, ports, s.now().UTC(), makeID)
	case "context":
		if request.Context == nil || request.Draft != nil {
			return detectiveai.Proposal{}, ErrDetectiveInvalid
		}
		return detectiveai.PrepareContextCaseEdit(ctx, scope, *request.Context, ports, s.now().UTC(), makeID)
	default:
		return detectiveai.Proposal{}, ErrDetectiveInvalid
	}
}

func (s *DetectiveService) AIConfirm(ctx context.Context, actor string, request HostedAIConfirm) (detectiveai.Receipt, error) {
	scope, err := aiProjectScope(actor, request.HostedAIProjectRef)
	if err != nil {
		return detectiveai.Receipt{}, err
	}
	ports := hostedAIPorts{s: s, space: request.SpaceID, scope: scope}
	return detectiveai.Confirm(ctx, scope, request.ConfirmRequest, ports, s.now().UTC())
}

var _ detectiveai.ConfirmationPorts = hostedAIPorts{}
