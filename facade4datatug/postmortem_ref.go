package facade4datatug

import (
	"context"
	"errors"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

// WorkPostmortemRefsCollection holds one document per parent Work item that has
// an attached postmortem. The reference is denormalised from the postmortem in
// the same transaction, but it is deliberately NOT stored on the parent item:
// postmortem evidence includes the parent Work item, so bumping the parent
// version would invalidate a submitted report whenever its own state changed.
// Reads project the reference onto the parent item for the API.
const WorkPostmortemRefsCollection = "workPostmortemRefs"

// postmortemRefStates is the closed set of states exposed on a parent work item
// and accepted by the list filter.
var postmortemRefStates = []string{"draft", "in_review", "approved", "closed", "published"}

// postmortemState derives the parent-visible state of one postmortem. A
// published snapshot outranks the item status, so closing a published
// postmortem never hides that it was published.
func postmortemState(w m.WorkItem) string {
	if w.Postmortem != nil && len(w.Postmortem.PublicationIDs) > 0 {
		return "published"
	}
	switch w.Status {
	case "in-review":
		return "in_review"
	case "approved":
		return "approved"
	case "closed":
		return "closed"
	}
	return "draft"
}

// readPostmortemRef loads the reference for one parent. A missing reference is
// not an error; it is the "no postmortem" state.
func readPostmortemRef(ctx context.Context, tx dal.ReadTransaction, space, project, parentID string) (*m.WorkPostmortemRef, error) {
	if parentID == "" {
		return nil, nil
	}
	ref, e := postmortemRead[m.WorkPostmortemRef](ctx, tx, space, project, WorkPostmortemRefsCollection, parentID)
	if e != nil {
		if e == ErrWorkNotFound {
			return nil, nil
		}
		return nil, e
	}
	if ref.ID == "" {
		return nil, ErrDetectiveUnavailable
	}
	return &ref, nil
}

// derivePostmortemRef reconstructs the reference for a pre-existing postmortem
// that has no workPostmortemRefs document yet. It follows the canonical parent
// link written by every postmortem create, so it needs no collection scan and
// no backfill migration. The newest attached report wins if legacy duplicates
// exist.
func derivePostmortemRef(ctx context.Context, tx dal.ReadTransaction, space, project, parentID string) (*m.WorkPostmortemRef, error) {
	if parentID == "" {
		return nil, nil
	}
	links, _, _, e := workRelated(ctx, tx, space, project, parentID)
	if e != nil {
		return nil, e
	}
	var best *m.WorkPostmortemRef
	for _, link := range links {
		if link.Deleted || link.Relation != "parent" || link.SourceID != parentID || link.Target.Kind != "work" {
			continue
		}
		child, e := readWork(ctx, tx, space, project, link.Target.ID)
		if e != nil {
			if errors.Is(e, ErrWorkNotFound) {
				continue
			}
			return nil, e
		}
		if child.Type != "postmortem" || child.ParentID != parentID {
			continue
		}
		ref := &m.WorkPostmortemRef{ID: child.ID, ParentID: parentID, State: postmortemState(child), UpdatedAt: child.UpdatedAt}
		if best == nil || ref.UpdatedAt.After(best.UpdatedAt) || ref.UpdatedAt.Equal(best.UpdatedAt) && ref.ID < best.ID {
			best = ref
		}
	}
	return best, nil
}

// legacyPostmortemForParent reports whether a report written before the
// reference index exists for the parent. An indexed reference is deliberately
// not consulted here: the create transaction re-reads it as the authority, so
// pre-existing and concurrent creates are both refused.
func legacyPostmortemForParent(ctx context.Context, project *SharedProjectService, space, projectID, parentID string) (bool, error) {
	exists := false
	e := project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		ref, e := readPostmortemRef(ctx, tx, space, projectID, parentID)
		if e != nil {
			return e
		}
		if ref != nil {
			return nil
		}
		derived, e := derivePostmortemRef(ctx, tx, space, projectID, parentID)
		if e != nil {
			return e
		}
		exists = derived != nil
		return nil
	})
	return exists, e
}

// writePostmortemRef maintains the parent's reference in the same transaction
// as the postmortem item. A write that does not change the visible state is a
// no-op, so draft edits never touch the index.
func writePostmortemRef(ctx context.Context, u *workUnit, w m.WorkItem) error {
	if w.Type != "postmortem" || w.ParentID == "" {
		return nil
	}
	state := postmortemState(w)
	if prior, e := readPostmortemRef(ctx, u.tx, u.space, u.project, w.ParentID); e != nil {
		return e
	} else if prior != nil && prior.ID == w.ID && prior.State == state {
		return nil
	}
	ref := m.WorkPostmortemRef{ID: w.ID, ParentID: w.ParentID, State: state, UpdatedAt: u.at}
	return u.put(ctx, WorkPostmortemRefsCollection, w.ParentID, 1, ref)
}

// postmortemRefMatches reports whether a parent-side reference satisfies the
// requested list filter. Callers validate the filter before reaching this
// function.
func postmortemRefMatches(ref *m.WorkPostmortemRef, want string) bool {
	switch want {
	case "none":
		return ref == nil || ref.ID == ""
	case "any":
		return ref != nil && ref.ID != ""
	default:
		return ref != nil && ref.ID != "" && ref.State == want
	}
}
