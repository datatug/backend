package facade4datatug

import (
	"context"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contract4contactus"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/facade"
)

// AdmitSpaceAccess is the separate first-use/event admission transaction. It
// creates no native role edge, changes no direct assignment and never retries a
// blocked/suppressed same-generation member into capacity without Owner consent.
func (s *SharedProjectService) AdmitSpaceAccess(ctx facade.ContextWithUser, actor string, project m.TeamProjectRef, space string) (string, error) {
	return s.admitSpaceAccessEvent(ctx, actor, project, space, nil, 0)
}
func (s *SharedProjectService) admitSpaceAccessEvent(ctx facade.ContextWithUser, actor string, project m.TeamProjectRef, space string, event *contract4contactus.ContactAuthorityEvent, grantGeneration int64) (string, error) {
	if ctx == nil || ctx.User() == nil || ctx.User().GetUserID() != actor || project.Validate() != nil || project.SpaceID == "" || project.StoreID != m.FirestoreStoreID || m.ValidateSharedProjectIdentifier(space) != nil {
		return "", spaceAccessError("denied")
	}
	if s == nil || s.db == nil {
		return "", spaceAccessError("unavailable")
	}
	stateResult := "blocked"
	err := s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		member, err := nativeSpaceMember(ctx, tx, space, actor)
		if err != nil {
			return spaceAccessError("denied")
		}
		ref := nativeProjectSpaceRef(project)
		r, p := m.NewSharedLinkedProjectRecord(project.SpaceID, project.ProjectID)
		if err = tx.Get(ctx, r); err != nil {
			return spaceAccessError("denied")
		}
		if !managedSpaceProject(p) || p.Archived != nil || p.Status == "archived" || p.Status == "deleted" {
			return spaceAccessError("denied")
		}
		roles, associated, err := nativeReciprocalSpaceRoles(ctx, tx, ref, p, space)
		if err != nil || !associated || len(roles) == 0 {
			return spaceAccessError("denied")
		}
		sr, state, err := readSpaceAccessState(ctx, tx, ref)
		if err != nil {
			return err
		}
		slot := state.Slots[space]
		if event != nil && (event.SpaceID != member.SpaceID || event.ContactID != member.ContactID || event.UserID != actor || event.MembershipGeneration != member.MembershipGeneration || event.BindingGeneration != member.BindingGeneration || !event.Member || event.Status != "active" || slot.Generation != grantGeneration) {
			return spaceAccessError("conflict")
		}
		if slot.Revoked || slot.Generation < 1 {
			return spaceAccessError("denied")
		}
		admission := &m.SpaceGrantAdmission{OwningSpaceID: project.SpaceID, ProjectID: project.ProjectID, GranteeSpaceID: space, GrantGeneration: slot.Generation, MembershipGeneration: member.MembershipGeneration, BindingGeneration: member.BindingGeneration, ContactSpaceID: space, ContactID: member.ContactID, State: "admitted"}
		stored := new(m.SpaceGrantAdmission)
		ar := m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantAdmissions", admission.Key(), stored)
		err = tx.Get(ctx, ar)
		if err == nil {
			if stored.AdmissionIdentity != stored.Identity() || stored.GenerationIndex != m.SpaceAdmissionGenerationIndex(stored.OwningSpaceID, stored.ProjectID, stored.GranteeSpaceID, stored.GrantGeneration, stored.State) {
				return spaceAccessError("conflict")
			}
			if stored.Key() != admission.Key() {
				return spaceAccessError("conflict")
			}
			if stored.AdmissionIdentity != stored.Identity() {
				return spaceAccessError("conflict")
			}
			if stored.State != "admitted" && stored.State != "blocked" && stored.State != "suppressed" {
				return spaceAccessError("conflict")
			}
			if stored.AdmissionIdentity == admission.AdmissionIdentity {
				stateResult = stored.State
				return nil
			}
		}
		if err != nil && !record.IsNotFound(err) {
			return err
		}
		funding, err := s.spaceAccessFunding(ctx, tx, ref, p)
		if err != nil {
			return err
		}
		active, err := readActiveSpaceAdmissions(ctx, tx, ref)
		if err != nil {
			return err
		}
		direct, err := readProjectContactRoles(ref.SpaceID, p.WithRelatedAndIDs, s.ownerLinks.catalog)
		if err != nil {
			return err
		}
		union := admissionContactUnion(direct, active, "")
		union[qualifiedContactKey(space, member.ContactID)] = true
		if funding.ContactLimit >= 0 && int64(len(union)) > funding.ContactLimit || len(active) >= maxSpaceGrantAdmissions && active[admission.Key()] == nil {
			admission.State = "blocked"
		}
		// Mutating the shared revision serializes admissions, Owner edits and
		// capacity changes without ordering by event arrival or a client list.
		state.Revision++
		stateResult = admission.State
		if err = tx.Set(ctx, m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantAdmissions", admission.Key(), admission)); err != nil {
			return err
		}
		if err = tx.Set(ctx, sr); err != nil {
			return err
		}
		event := m.SpaceAccessIdentity("admit", admission.AdmissionIdentity)
		audit := &spaceAccessAudit{Actor: actor, Intent: "admit", SpaceID: space, Policy: m.SpaceAccessPolicyVersion, Reason: stateResult, AdmissionTuples: []m.SpaceGrantAdmission{*admission}, AdmissionIdentities: []string{admission.AdmissionIdentity}, Revision: state.Revision, Generation: slot.Generation, At: s.now().UTC()}
		return tx.Set(ctx, m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantAudit", event, audit))
	})
	return stateResult, err
}

// FinalSpaceAccessFence is read-only and bound to one operation's current
// actor/project/role decision. Existing execution authorities must call their
// own source/plan fence immediately before dispatch; this is not a token that
// can be reused by a client or substituted for source permission.
func (s *SharedProjectService) FinalSpaceAccessFence(ctx context.Context, actor string, project m.TeamProjectRef, write bool) error {
	return s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		ref := nativeProjectSpaceRef(project)
		r, p := m.NewSharedLinkedProjectRecord(project.SpaceID, project.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		access, roles, err := s.nativeSpaceProjectAccess(ctx, tx, actor, ref, p, write)
		if err != nil {
			return err
		}
		if write && !slices.Contains(roles, "owner") && !slices.Contains(roles, "contributor") {
			return spaceAccessError("denied")
		}
		if write {
			return s.verifyQueryProjectWriteService(ctx, tx, access, s.now().UTC())
		}
		return nil
	})
}
