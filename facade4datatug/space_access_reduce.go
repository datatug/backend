package facade4datatug

import (
	"context"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/linkage/dbo4linkage"
	"github.com/sneat-co/sneat-core-modules/linkage/facade4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

// applyOrphanSpaceReduction is the product's narrowly privileged cleanup for an
// authoritatively missing reciprocal document, read/fenced in the same snapshot.
// It cannot add access roles, add a new association, or recreate a deleted Space.
// The true before/proposed project-only batch still passes the ordinary product
// policy and native CAS; ordinary generic foreign-Space guards stay unchanged.
func (s *SharedProjectService) applyOrphanSpaceReduction(ctx context.Context, tx dal.ReadwriteTransaction, actor string, snap *spaceAccessSnapshot) error {
	if !snap.OrphanReduction || len(snap.Roles) > 0 || snap.Request.Intent == m.SpaceAccessLink {
		return spaceAccessError("denied")
	}
	before := snap.Project.WithRelatedAndIDs
	next := cloneProjectLinkage(before)
	target := facade4linkage.RootSpaceRelationshipRef(coretypes.SpaceID(snap.Request.GranteeSpaceID)).ItemRef
	target.ItemID = snap.Request.GranteeSpaceID + "@" + snap.Request.GranteeSpaceID
	edge := dbo4linkage.GetRelatedItemByRef(next.Related, target, false)
	if edge == nil || !edge.Associated {
		return spaceAccessError("conflict")
	}
	if snap.Request.Intent == m.SpaceAccessUnlink {
		next.RemoveRelatedItem(target)
	} else {
		edge.RolesOfItem = nil
		edge.RolesToItem = nil
	}
	dbo4linkage.UpdateRelatedIDs(snap.Ref.SpaceID, &next.WithRelated, &next.WithRelatedIDs)
	batch := contract4linkage.RelationshipMutationBatch{ActorUserID: actor, ObservedAt: s.now().UTC(), Source: snap.Ref, Entities: []contract4linkage.RelationshipEntityMutation{{Ref: snap.Ref, Before: before, Proposed: next}}}
	if err := (authorizedSpaceMutation{Snapshot: snap, Actor: actor}).AuthorizeRelationshipMutation(ctx, tx, batch); err != nil {
		return err
	}
	adapter := nativeProjectSpaceAdapter{}
	endpoint, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, snap.Ref)
	if err != nil {
		return err
	}
	return adapter.UpdateProjectSpaceEndpoint(ctx, tx, endpoint, snap.Project.LinkageRevision, next)
}
