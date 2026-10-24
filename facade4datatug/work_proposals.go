package facade4datatug

import (
	"context"
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
)

// Dismissal never reads context values and remains possible after source edits
// or source permission loss. Only the proposer can cancel; the target owner or
// project assignment manager can reject. Neither can modify the other item.
func (s *WorkService) dismissProposal(ctx context.Context, u *workUnit, actor string, a workAccess, item m.WorkItem, r m.WorkAction) error {
	if !detectiveID(r.ProposalID) {
		return ErrDetectiveInvalid
	}
	pr, pd, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, "workProposals", r.ProposalID)
	if e != nil {
		return e
	}
	var proposal m.WorkProposal
	if !pr.Exists() || json.Unmarshal(pd.Payload, &proposal) != nil || proposal.State != "proposed" {
		return ErrDetectiveConflict
	}
	switch r.Action {
	case "cancel-context":
		if proposal.SourceID != item.ID || proposal.ActorID != actor {
			return ErrDetectiveUnauthorized
		}
		proposal.State = "cancelled"
	case "reject-context":
		if proposal.TargetID != item.ID || item.OwnerID != actor && !a.access.CanManageAssignments {
			return ErrDetectiveUnauthorized
		}
		proposal.State = "rejected"
	default:
		return ErrDetectiveInvalid
	}
	if e = u.bumpGraph(ctx); e != nil {
		return e
	}
	return u.put(ctx, "workProposals", proposal.ID, pd.Revision+1, proposal)
}
