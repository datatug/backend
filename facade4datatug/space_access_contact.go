package facade4datatug

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

func (s *SharedProjectService) readContactAccessSnapshot(ctx context.Context, tx dal.ReadTransaction, actor string, req m.SpaceAccessRequest, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject) (*spaceAccessSnapshot, error) {
	target := req.ContactRef
	contact := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(target.SpaceID), ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: target.ContactID}}
	current, err := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, tx, contact)
	if err != nil {
		return nil, err
	}
	direct, err := readProjectContactRoles(ref.SpaceID, p.WithRelatedAndIDs, s.ownerLinks.catalog)
	if err != nil {
		return nil, err
	}
	before := direct[contact]
	cr, cg := m.NewProjectContactLinkageRecord(contact)
	if err = tx.Get(ctx, cr); err != nil {
		return nil, spaceAccessError("denied")
	}
	edge, err := graphItem(*cg, contact.SpaceID, ref)
	if err != nil || !slices.Equal(rolesOf(edge, false), before) {
		return nil, spaceAccessError("conflict")
	}
	if req.Intent == m.SpaceAccessUnlinkContact {
		req.Roles = []string{}
	} else if req.Intent == m.SpaceAccessReadmitContact {
		req.Roles = slices.Clone(before)
	}
	if len(req.Roles) > 0 && (!current.Exists || !current.Active || current.UserID == "") {
		return nil, spaceAccessError("denied")
	}
	// New cross-Space direct assignments need current directory visibility;
	// selecting an arbitrary unknown contact cannot disclose or grant it access.
	if len(before) == 0 && len(req.Roles) > 0 && target.SpaceID != string(ref.SpaceID) {
		if _, err = nativeSpaceMember(ctx, tx, target.SpaceID, actor); err != nil {
			return nil, spaceAccessError("denied")
		}
	}
	sr, state, err := readSpaceAccessState(ctx, tx, ref)
	if err != nil {
		return nil, err
	}
	active, err := readActiveSpaceAdmissions(ctx, tx, ref)
	if err != nil {
		return nil, err
	}
	var readmit *m.SpaceGrantAdmission
	if req.Intent == m.SpaceAccessReadmitContact {
		if _, err = nativeSpaceMember(ctx, tx, target.SpaceID, actor); err != nil {
			return nil, spaceAccessError("denied")
		}
		member, e := nativeSpaceMember(ctx, tx, target.SpaceID, current.UserID)
		if e != nil || member.ContactID != target.ContactID {
			return nil, spaceAccessError("denied")
		}
		grant, associated, e := nativeReciprocalSpaceRoles(ctx, tx, ref, p, target.SpaceID)
		slot := state.Slots[target.SpaceID]
		if e != nil || !associated || len(grant) == 0 || slot.Revoked || slot.Generation < 1 {
			return nil, spaceAccessError("denied")
		}
		readmit = &m.SpaceGrantAdmission{OwningSpaceID: string(ref.SpaceID), ProjectID: ref.ItemRef.ItemID, GranteeSpaceID: target.SpaceID, GrantGeneration: slot.Generation, MembershipGeneration: member.MembershipGeneration, BindingGeneration: member.BindingGeneration, ContactSpaceID: target.SpaceID, ContactID: target.ContactID, State: "admitted"}
	}
	proposed := cloneProjectLinkage(p.WithRelatedAndIDs)
	reverse := cloneProjectLinkage(*cg)
	targetKey := target.ContactID
	if contact.SpaceID != ref.SpaceID {
		targetKey += "@" + target.SpaceID
	}
	projectKey := ref.ItemRef.ItemID
	if contact.SpaceID != ref.SpaceID {
		projectKey += "@" + string(ref.SpaceID)
	}
	forward := contract4linkage.RelationshipItemRolesCommand{ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: targetKey}}
	backward := contract4linkage.RelationshipItemRolesCommand{ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: projectKey}}
	if len(before) > 0 {
		forward.Remove = &contract4linkage.RolesCommand{RolesOfItem: before}
		backward.Remove = &contract4linkage.RolesCommand{RolesToItem: before}
	}
	// Two directed commands avoid treating overlapping before/after role IDs as
	// simultaneous add/remove, and avoid person-role opposite-role inference.
	if _, err = proposed.ApplyDirectedRelationshipAndID(s.now().UTC(), actor, ref.SpaceID, forward); err != nil {
		return nil, err
	}
	if _, err = reverse.ApplyDirectedRelationshipAndID(s.now().UTC(), actor, contact.SpaceID, backward); err != nil {
		return nil, err
	}
	if len(req.Roles) > 0 {
		forward.Remove = nil
		backward.Remove = nil
		forward.Add = &contract4linkage.RolesCommand{RolesOfItem: req.Roles}
		backward.Add = &contract4linkage.RolesCommand{RolesToItem: req.Roles}
		if _, err = proposed.ApplyDirectedRelationshipAndID(s.now().UTC(), actor, ref.SpaceID, forward); err != nil {
			return nil, err
		}
		if _, err = reverse.ApplyDirectedRelationshipAndID(s.now().UTC(), actor, contact.SpaceID, backward); err != nil {
			return nil, err
		}
	}
	next := *p
	next.WithRelatedAndIDs = proposed
	if err = validateSpaceGrantEnvelope(&next); err != nil {
		return nil, err
	}
	after, err := readProjectContactRoles(ref.SpaceID, proposed, s.ownerLinks.catalog)
	if err != nil {
		return nil, err
	}
	// While no trusted recovery is qualified, a managed edit may remove the
	// original Owner but must preserve an independently eligible direct Owner.
	directOwners := map[string]bool{}
	for cref, roles := range after {
		if !slices.Contains(roles, "owner") {
			continue
		}
		cs, e := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, tx, cref)
		if e != nil {
			return nil, e
		}
		if cs.Exists && cs.Active && cs.UserID != "" && currentDirectPrincipal(ctx, tx, cref, cs.UserID) {
			directOwners[cs.UserID] = true
		}
	}
	if len(directOwners) == 0 {
		return nil, spaceAccessError("recovery_unavailable")
	}
	counting := active
	if req.Intent == m.SpaceAccessUnlinkContact {
		counting = map[string]*m.SpaceGrantAdmission{}
		for key, a := range active {
			if a.ContactSpaceID != target.SpaceID || a.ContactID != target.ContactID {
				counting[key] = a
			}
		}
	}
	union := admissionContactUnion(after, counting, "")
	if readmit != nil {
		union[qualifiedContactKey(readmit.ContactSpaceID, readmit.ContactID)] = true
	}
	funding := spaceAccessFunding{Kind: "none"}
	counts := m.SpaceAccessCounts{Reserved: len(union), MaxCohort: m.SpaceAccessMaxCohort}
	adds := false
	for _, role := range req.Roles {
		if !slices.Contains(before, role) {
			adds = true
		}
	}
	if adds || req.Intent == m.SpaceAccessReadmitContact {
		funding, err = s.spaceAccessFunding(ctx, tx, ref, p)
		if err != nil {
			return nil, err
		}
		counts.ContactLimit = funding.ContactLimit
		if funding.ContactLimit >= 0 && int64(len(union)) > funding.ContactLimit {
			return nil, spaceAccessError("capacity_exceeded")
		}
	}
	body, _ := json.Marshal([]any{req, p, state, *cg, active, current, readmit, funding, sortedContactKeys(union), directOwners, m.SpaceAccessPolicyVersion})
	return &spaceAccessSnapshot{Request: req, Ref: ref, Project: p, StateRecord: sr, State: state, Admissions: active, Roles: req.Roles, Before: before, Funding: funding, Counts: counts, Digest: m.SpaceAccessIdentity(string(body)), ContactRecord: cr, ContactGraph: cg, ContactRef: contact, ProposedProjectGraph: proposed, ProposedContactGraph: reverse, ReadmitAdmission: readmit}, nil
}

func currentDirectPrincipal(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, userID string) bool {
	space := dbo4spaceus.NewSpaceEntry(ref.SpaceID)
	user := dbo4userus.NewUserEntry(userID)
	if tx.GetMulti(ctx, []record.Record{space.Record, user.Record}) != nil {
		return false
	}
	brief := user.Data.Spaces[string(ref.SpaceID)]
	return space.Data.Status == dbmodels.StatusActive && user.Data.Status == dbmodels.StatusActive && user.Data.MergedIntoUserID == "" && slices.Contains(space.Data.UserIDs, userID) && slices.Contains(user.Data.SpaceIDs, string(ref.SpaceID)) && brief != nil && brief.UserContactID == ref.ItemRef.ItemID
}

func (s *SharedProjectService) commitContactAccess(ctx context.Context, tx dal.ReadwriteTransaction, actor string, snap *spaceAccessSnapshot, key string) (m.SpaceAccessCommit, error) {
	var out m.SpaceAccessCommit
	snap.State.Policy = m.SpaceAccessPolicyVersion
	snap.State.Revision++
	r, _ := m.NewSharedLinkedProjectRecord(string(snap.Ref.SpaceID), snap.Ref.ItemRef.ItemID)
	if err := tx.Update(ctx, r.Key(), []update.Update{update.ByFieldName("related", snap.ProposedProjectGraph.Related), update.ByFieldName("relatedIDs", snap.ProposedProjectGraph.RelatedIDs), update.ByFieldName("linkageRevision", snap.Project.LinkageRevision+1)}); err != nil {
		return out, err
	}
	if err := tx.Update(ctx, snap.ContactRecord.Key(), []update.Update{update.ByFieldName("related", snap.ProposedContactGraph.Related), update.ByFieldName("relatedIDs", snap.ProposedContactGraph.RelatedIDs)}); err != nil {
		return out, err
	}
	if snap.Request.Intent == m.SpaceAccessUnlinkContact {
		for id, a := range snap.Admissions {
			if a.ContactSpaceID == string(snap.ContactRef.SpaceID) && a.ContactID == snap.ContactRef.ItemRef.ItemID {
				copy := *a
				copy.State = "suppressed"
				if err := tx.Set(ctx, m.NewSpaceAccessRecord(a.OwningSpaceID, a.ProjectID, "spaceGrantAdmissions", id, &copy)); err != nil {
					return out, err
				}
			}
		}
	}
	if a := snap.ReadmitAdmission; a != nil {
		if err := tx.Set(ctx, m.NewSpaceAccessRecord(a.OwningSpaceID, a.ProjectID, "spaceGrantAdmissions", a.Key(), a)); err != nil {
			return out, err
		}
	}
	if err := tx.Set(ctx, snap.StateRecord); err != nil {
		return out, err
	}
	if err := applyPendingSpaceFunding(ctx, tx, snap.Ref, snap.Funding); err != nil {
		return out, err
	}
	audit := &spaceAccessAudit{Actor: actor, Intent: string(snap.Request.Intent), SpaceID: string(snap.ContactRef.SpaceID), Policy: m.SpaceAccessPolicyVersion, Reason: "confirmed", Before: snap.Before, After: snap.Roles, Revision: snap.State.Revision, At: s.now().UTC()}
	if err := tx.Set(ctx, m.NewSpaceAccessRecord(string(snap.Ref.SpaceID), snap.Ref.ItemRef.ItemID, "spaceGrantAudit", key, audit)); err != nil {
		return out, err
	}
	out = m.SpaceAccessCommit{GranteeSpaceID: string(snap.ContactRef.SpaceID), Revision: snap.State.Revision, AdmissionCounts: snap.Counts, AuditReceipt: key}
	return out, nil
}
