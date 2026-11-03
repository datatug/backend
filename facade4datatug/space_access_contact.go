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

// applyDirectedRelationshipAndID is a test-only fault port over the canonical
// linkage mutator. Its default is the exact real model method; tests replace it
// only to exercise defensive directed-graph error returns, never to authorize.
var applyDirectedRelationshipAndID = (*contract4linkage.WithRelatedAndIDs).ApplyDirectedRelationshipAndID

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
	contactRecordExists := true
	if err = tx.Get(ctx, cr); err != nil {
		if !record.IsNotFound(err) || len(before) > 0 {
			return nil, spaceAccessError("denied")
		}
		// A Space grant may create no direct project-contact edge yet. A new
		// direct assignment/suppression may start from an empty reciprocal graph.
		contactRecordExists = false
		*cg = contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}
	}
	edge, err := graphItem(*cg, contact.SpaceID, ref)
	if err != nil || !slices.Equal(rolesOf(edge, false), before) {
		return nil, spaceAccessError("conflict")
	}
	switch req.Intent {
	case m.SpaceAccessUnlinkContact:
		req.Roles = []string{}
	case m.SpaceAccessReadmitContact:
		req.Roles = slices.Clone(before)
	}
	if len(req.Roles) > 0 && (!current.Exists || !current.Active || current.UserID == "") {
		return nil, spaceAccessError("denied")
	}
	// New cross-Space direct assignments need current directory visibility;
	// selecting an arbitrary unknown contact cannot disclose or grant it access.
	if len(before) == 0 && len(req.Roles) > 0 && target.SpaceID != string(ref.SpaceID) {
		// Direct project assignments need current directory visibility, not a
		// business native-membership requirement on the foreign Space.
		if _, err = nativeDirectoryMember(ctx, tx, target.SpaceID, actor); err != nil {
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
	var readmitMember *spaceAccessMember
	rootProofs := []spaceRootLifecycleProof{}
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
		if rootProofs, err = s.readSpaceRootProofs(ctx, tx, target.SpaceID); err != nil {
			return nil, err
		}
		readmitMember = &member
		readmit = &m.SpaceGrantAdmission{OwningSpaceID: string(ref.SpaceID), ProjectID: ref.ItemRef.ItemID, GranteeSpaceID: target.SpaceID, GrantGeneration: slot.Generation, RootLifecycleEpoch: rootProofs[0].LifecycleEpoch, ProjectLifecycleEpoch: p.ProjectLifecycleEpoch, MembershipGeneration: member.MembershipGeneration, BindingGeneration: member.BindingGeneration, ContactSpaceID: target.SpaceID, ContactID: target.ContactID, State: "admitted"}
	}
	// An explicit unlink/suppression is anchored to the CURRENT native tuple in
	// every bounded current grant slot, including rows that are currently
	// blocked/suppressed (not admitted-only). A missing/legacy proof keeps the
	// refusal with an explicitly unreliable anchor in the preview digest.
	anchors := []spaceContactAnchor{}
	if req.Intent == m.SpaceAccessUnlinkContact {
		if anchors, err = s.readContactSuppressionAnchors(ctx, tx, ref, p, state, target.SpaceID, target.ContactID, current.UserID); err != nil {
			return nil, err
		}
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
	if _, err = applyDirectedRelationshipAndID(&proposed, s.now().UTC(), actor, ref.SpaceID, forward); err != nil {
		return nil, err
	}
	if _, err = applyDirectedRelationshipAndID(&reverse, s.now().UTC(), actor, contact.SpaceID, backward); err != nil {
		return nil, err
	}
	if len(req.Roles) > 0 {
		forward.Remove = nil
		backward.Remove = nil
		forward.Add = &contract4linkage.RolesCommand{RolesOfItem: req.Roles}
		backward.Add = &contract4linkage.RolesCommand{RolesToItem: req.Roles}
		if _, err = applyDirectedRelationshipAndID(&proposed, s.now().UTC(), actor, ref.SpaceID, forward); err != nil {
			return nil, err
		}
		if _, err = applyDirectedRelationshipAndID(&reverse, s.now().UTC(), actor, contact.SpaceID, backward); err != nil {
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
	body, _ := json.Marshal([]any{req, p, state, *cg, active, current, readmit, funding, sortedContactKeys(union), directOwners, rootProofs, anchors, m.SpaceAccessPolicyVersion})
	return &spaceAccessSnapshot{Request: req, Ref: ref, Project: p, StateRecord: sr, State: state, Admissions: active, Roles: req.Roles, Before: before, Funding: funding, Counts: counts, Digest: m.SpaceAccessIdentity(string(body)), ContactRecord: cr, ContactRecordExists: contactRecordExists, ContactGraph: cg, ContactRef: contact, ProposedProjectGraph: proposed, ProposedContactGraph: reverse, ReadmitAdmission: readmit, ReadmitMember: readmitMember, RootLifecycleProofs: rootProofs, ContactAnchors: anchors}, nil
}

// spaceContactAnchor is the CURRENT native proof a suppression decision is
// bound to. It is deliberately independent of any older admitted payload: a
// native rejoin may have happened after the row was admitted but before an
// Owner unlink, and the refusal must compare against the tuple that existed at
// refusal time. Reliable=false means the current proof was missing/legacy, so
// the refusal survives replayed events and only explicit Owner readmission may
// restore access.
type spaceContactAnchor struct {
	GranteeSpaceID        string `json:"granteeSpaceID"`
	GrantGeneration       int64  `json:"grantGeneration"`
	RootLifecycleEpoch    string `json:"rootLifecycleEpoch,omitempty"`
	ProjectLifecycleEpoch string `json:"projectLifecycleEpoch,omitempty"`
	MembershipGeneration  string `json:"membershipGeneration,omitempty"`
	BindingGeneration     string `json:"bindingGeneration,omitempty"`
	ContactSpaceID        string `json:"contactSpaceID"`
	ContactID             string `json:"contactID"`
	State                 string `json:"state"`
	Reliable              bool   `json:"reliable"`
}

// readContactSuppressionAnchors reads, for each bounded CURRENT grant slot, the
// current native member/binding/root/project proof of the target contact plus
// the current admission row in that slot. It includes existing blocked and
// suppressed rows (not admitted-only) through deterministic current-row point
// reads, and never scans historical admissions.
func (s *SharedProjectService) readContactSuppressionAnchors(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject, state *spaceGrantState, targetSpaceID, targetContactID, targetUserID string) ([]spaceContactAnchor, error) {
	ids := make([]string, 0, len(state.Slots))
	for id := range state.Slots {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	anchors := make([]spaceContactAnchor, 0, len(ids))
	for _, id := range ids {
		slot := state.Slots[id]
		if slot.Revoked || slot.Generation < 1 {
			continue
		}
		probe := m.SpaceGrantAdmission{OwningSpaceID: string(ref.SpaceID), ProjectID: ref.ItemRef.ItemID, GranteeSpaceID: id, GrantGeneration: slot.Generation, ContactSpaceID: targetSpaceID, ContactID: targetContactID}
		key := probe.Key()
		stored := new(m.SpaceGrantAdmission)
		hasRow := true
		if err := tx.Get(ctx, m.NewSpaceAccessRecordRaw(string(ref.SpaceID), ref.ItemRef.ItemID, "spaceGrantAdmissions", key, stored)); err != nil {
			if !record.IsNotFound(err) {
				return nil, err
			}
			hasRow = false
		}
		if hasRow {
			if stored.AdmissionIdentity != stored.Identity() || stored.GenerationIndex != m.SpaceAdmissionGenerationIndex(stored.OwningSpaceID, stored.ProjectID, stored.GranteeSpaceID, stored.GrantGeneration, stored.State) {
				return nil, spaceAccessError("conflict")
			}
			storedProbe := *stored
			if storedProbe.Key() != key {
				return nil, spaceAccessError("conflict")
			}
		}
		var member *spaceAccessMember
		var rootProof spaceRootLifecycleProof
		if targetUserID != "" {
			if current, err := nativeSpaceMember(ctx, tx, id, targetUserID); err == nil && current.SpaceID == targetSpaceID && current.ContactID == targetContactID {
				member = &current
				if proof, err := s.readRootLifecycleProof(ctx, tx, id); err == nil {
					rootProof = proof
				}
			}
		}
		anchor := spaceContactAnchor{GranteeSpaceID: id, GrantGeneration: slot.Generation, ContactSpaceID: targetSpaceID, ContactID: targetContactID}
		reliable := false
		if member != nil && rootProof.SpaceID != "" {
			anchor.MembershipGeneration = member.MembershipGeneration
			anchor.BindingGeneration = member.BindingGeneration
			anchor.RootLifecycleEpoch = rootProof.LifecycleEpoch
			anchor.ProjectLifecycleEpoch = p.ProjectLifecycleEpoch
			reliable = !member.NeedsEnrollment && !rootProof.NeedsEnrollment && rootProof.LifecycleEpoch != "" && validProjectLifecycleEpoch(p.ProjectLifecycleEpoch)
		}
		if hasRow {
			anchor.State = stored.State
			if member == nil || rootProof.SpaceID == "" {
				// Current proof is missing. Preserve the stored current-native
				// tuple but explicitly mark the refusal anchor unreliable.
				anchor.MembershipGeneration = stored.MembershipGeneration
				anchor.BindingGeneration = stored.BindingGeneration
				anchor.RootLifecycleEpoch = stored.RootLifecycleEpoch
				anchor.ProjectLifecycleEpoch = stored.ProjectLifecycleEpoch
				reliable = false
			}
		} else {
			if member == nil || rootProof.SpaceID == "" {
				continue
			}
			anchor.State = "admitted"
		}
		anchor.Reliable = reliable
		anchors = append(anchors, anchor)
	}
	return anchors, nil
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
	if a := snap.ReadmitAdmission; a != nil {
		if snap.Enrollment == nil || snap.ReadmitMember == nil {
			return out, spaceAccessError("conflict")
		}
		contactSnapshot, ok := snap.Enrollment.contacts.contactSnapshot(a.ContactSpaceID, a.ContactID)
		if !ok {
			return out, spaceAccessError("conflict")
		}
		rootSnapshot, ok := snap.Enrollment.roots.snapshot(a.GranteeSpaceID)
		if !ok {
			return out, spaceAccessError("conflict")
		}
		a.RootLifecycleEpoch = rootSnapshot.LifecycleEpoch
		a.ProjectLifecycleEpoch = snap.Project.ProjectLifecycleEpoch
		a.MembershipGeneration = contactSnapshot.MembershipGeneration
		a.BindingGeneration = contactSnapshot.BindingGeneration
		a.Seal()
	}
	snap.State.Policy = m.SpaceAccessPolicyVersion
	snap.State.Revision++
	r, _ := m.NewSharedLinkedProjectRecord(string(snap.Ref.SpaceID), snap.Ref.ItemRef.ItemID)
	if err := tx.Update(ctx, r.Key(), []update.Update{update.ByFieldName("related", snap.ProposedProjectGraph.Related), update.ByFieldName("relatedIDs", snap.ProposedProjectGraph.RelatedIDs), update.ByFieldName("linkageRevision", snap.Project.LinkageRevision+1)}); err != nil {
		return out, err
	}
	if snap.ContactRecordExists {
		if err := tx.Update(ctx, snap.ContactRecord.Key(), []update.Update{update.ByFieldName("related", snap.ProposedContactGraph.Related), update.ByFieldName("relatedIDs", snap.ProposedContactGraph.RelatedIDs)}); err != nil {
			return out, err
		}
	} else if err := tx.Set(ctx, record.NewRecordWithData(snap.ContactRecord.Key(), &snap.ProposedContactGraph)); err != nil {
		return out, err
	}
	if snap.Request.Intent == m.SpaceAccessUnlinkContact {
		// Suppression is committed at the CURRENT native tuple captured by the
		// preview confirmation, never at a stale admitted payload. Rows that did
		// not exist yet are created so an event delivered after the Owner unlink
		// (but describing a native rejoin from before it) remains suppressed.
		for _, anchor := range snap.ContactAnchors {
			a := &m.SpaceGrantAdmission{OwningSpaceID: string(snap.Ref.SpaceID), ProjectID: snap.Ref.ItemRef.ItemID, GranteeSpaceID: anchor.GranteeSpaceID, GrantGeneration: anchor.GrantGeneration, RootLifecycleEpoch: anchor.RootLifecycleEpoch, ProjectLifecycleEpoch: anchor.ProjectLifecycleEpoch, MembershipGeneration: anchor.MembershipGeneration, BindingGeneration: anchor.BindingGeneration, ContactSpaceID: anchor.ContactSpaceID, ContactID: anchor.ContactID, State: "suppressed", RefusalAnchorReliable: anchor.Reliable}
			a.Seal()
			if err := tx.Set(ctx, m.NewSpaceAccessRecord(a.OwningSpaceID, a.ProjectID, "spaceGrantAdmissions", a.Key(), a)); err != nil {
				return out, err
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
	rootEpoch := ""
	if a := snap.ReadmitAdmission; a != nil {
		rootEpoch = a.RootLifecycleEpoch
	}
	audit := &spaceAccessAudit{Actor: actor, Intent: string(snap.Request.Intent), SpaceID: string(snap.ContactRef.SpaceID), Policy: m.SpaceAccessPolicyVersion, Reason: "confirmed", Before: snap.Before, After: snap.Roles, Revision: snap.State.Revision, RootLifecycleEpoch: rootEpoch, At: s.now().UTC()}
	if err := tx.Set(ctx, m.NewSpaceAccessRecord(string(snap.Ref.SpaceID), snap.Ref.ItemRef.ItemID, "spaceGrantAudit", key, audit)); err != nil {
		return out, err
	}
	out = m.SpaceAccessCommit{GranteeSpaceID: string(snap.ContactRef.SpaceID), Revision: snap.State.Revision, AdmissionCounts: snap.Counts, AuditReceipt: key}
	return out, nil
}
