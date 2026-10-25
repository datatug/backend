package facade4datatug

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

func (s *WorkService) workLink(ctx context.Context, u *workUnit, actor string, item m.WorkItem, r m.WorkAction) error {
	// The graph generation is shared by every edge mutation, so validation and
	// uniqueness cannot race against a concurrent graph change.
	gr, gd, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, m.WorkControlCollection, "graph")
	if e != nil {
		return e
	}
	generation := int64(1)
	if gr.Exists() {
		generation = gd.Revision + 1
	}
	var link m.WorkLink
	var version int64 = 1
	if r.Action == "unlink" {
		lr, ld, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, m.WorkLinksCollection, r.LinkID)
		if e != nil {
			return e
		}
		if !lr.Exists() || json.Unmarshal(ld.Payload, &link) != nil || link.Deleted {
			return ErrWorkNotFound
		}
		if link.SourceID != item.ID && (link.Target.Kind != "work" || link.Target.ID != item.ID) {
			return ErrDetectiveUnauthorized
		}
		if link.Relation == "parent" {
			return ErrDetectiveInvalid
		}
		link.Deleted = true
		version = ld.Revision + 1
	} else {
		if r.Target == nil || !slices.Contains([]string{"related", "blocks", "duplicates", "reference"}, r.Relation) {
			return ErrDetectiveInvalid
		}
		target := *r.Target
		if target.Kind == "work" {
			if target.ID == item.ID || target.StoreID != "" || target.ProjectID != "" || target.Folder != "" || target.Environment != "" || r.Relation == "reference" {
				return ErrDetectiveInvalid
			}
			if _, e = readWork(ctx, u.tx, u.space, u.project, target.ID); e != nil {
				return e
			}
		} else {
			if r.Relation != "reference" || target.StoreID != m.FirestoreStoreID || target.ProjectID != u.project || !detectiveID(target.ID) {
				return ErrDetectiveInvalid
			}
			switch target.Kind {
			case "watch":
				if target.Folder != "" || m.ValidateSharedProjectIdentifier(target.Environment) != nil {
					return ErrDetectiveInvalid
				}
				if s.watchArtifact == nil {
					return ErrDetectiveUnavailable
				}
				if e = s.watchArtifact(ctx, u.tx, actor, u.space, u.project, target.Environment, target.ID); e != nil {
					return e
				}
			case "check":
				if target.Folder != "" {
					return ErrDetectiveInvalid
				}
				cr, _, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, m.DetectiveChecksCollection, target.ID)
				if e != nil {
					return e
				}
				if !cr.Exists() {
					return ErrWorkNotFound
				}
			case "query":
				if validSharedQueryLocation(target.Folder, target.ID) != nil {
					return ErrDetectiveInvalid
				}
				qr, q := m.NewSharedProjectQueryRecord(u.space, u.project, target.Folder, target.ID)
				if e = u.tx.Get(ctx, qr); e != nil {
					if record.IsNotFound(e) {
						return ErrWorkNotFound
					}
					return e
				}
				if q.Validate() != nil {
					return ErrDetectiveUnavailable
				}
			default:
				return ErrDetectiveUnavailable
			}
		}
		ids := []string{item.ID}
		if target.Kind == "work" {
			ids = append(ids, target.ID)
		} else {
			ids = append(ids, workArtifactSubject(target))
		}
		if e = u.reserveRelated(ctx, m.WorkLinksCollection, ids...); e != nil {
			return e
		}
		if r.Relation == "blocks" {
			if e = u.validateBlocks(ctx, item.ID, target.ID); e != nil {
				return e
			}
		}
		link = m.WorkLink{SourceID: item.ID, Relation: r.Relation, Target: target, CreatedBy: actor, CreatedAt: u.at}
		link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
		lr, ld, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, m.WorkLinksCollection, link.ID)
		if e != nil {
			return e
		}
		if lr.Exists() {
			var prior m.WorkLink
			if json.Unmarshal(ld.Payload, &prior) != nil {
				return ErrDetectiveUnavailable
			}
			if !prior.Deleted {
				return ErrDetectiveConflict
			}
			version = ld.Revision + 1
		}
	}
	if e = u.put(ctx, m.WorkControlCollection, "graph", generation, struct {
		Generation int64 `json:"generation"`
	}{generation}); e != nil {
		return e
	}
	return u.put(ctx, m.WorkLinksCollection, link.ID, version, link)
}

// The caller holds the graph-generation read fence until commit. Traverse only
// outgoing blocks edges so concurrent A→B/B→A proposals cannot both commit.
func (u *workUnit) validateBlocks(ctx context.Context, source, target string) error {
	pending := []string{target}
	seen := map[string]bool{}
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if current == source {
			return ErrDetectiveConflict
		}
		if seen[current] {
			continue
		}
		seen[current] = true
		if len(seen) > 5000 {
			return ErrDetectiveCapacity
		}
		if e := listWorkRelated(ctx, u.tx, u.space, u.project, m.WorkLinksCollection, current, 201, func(raw []byte) error {
			var edge m.WorkLink
			if json.Unmarshal(raw, &edge) != nil {
				return ErrDetectiveUnavailable
			}
			if !edge.Deleted && edge.SourceID == current && edge.Relation == "blocks" && edge.Target.Kind == "work" {
				pending = append(pending, edge.Target.ID)
			}
			return nil
		}); e != nil {
			return e
		}
	}
	return nil
}
func (u *workUnit) validateParentDepth(ctx context.Context, parent m.WorkItem) error {
	seen := map[string]bool{}
	for depth := 1; ; depth++ {
		if depth > 32 || seen[parent.ID] {
			return ErrDetectiveCapacity
		}
		seen[parent.ID] = true
		if parent.ParentID == "" {
			return nil
		}
		next, e := readWork(ctx, u.tx, u.space, u.project, parent.ParentID)
		if e != nil {
			return e
		}
		parent = next
	}
}
