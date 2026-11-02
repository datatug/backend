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
		if p.ProjectLifecycleEpoch != "" && !validProjectLifecycleEpoch(p.ProjectLifecycleEpoch) {
			return spaceAccessError("conflict")
		}
		roles, associated, err := nativeReciprocalSpaceRoles(ctx, tx, ref, p, space)
		if err != nil || !associated || len(roles) == 0 {
			return spaceAccessError("denied")
		}
		rootProof, err := s.readRootLifecycleProof(ctx, tx, space)
		if err != nil {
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
		admission := &m.SpaceGrantAdmission{OwningSpaceID: project.SpaceID, ProjectID: project.ProjectID, GranteeSpaceID: space, GrantGeneration: slot.Generation, RootLifecycleEpoch: rootProof.LifecycleEpoch, ProjectLifecycleEpoch: p.ProjectLifecycleEpoch, MembershipGeneration: member.MembershipGeneration, BindingGeneration: member.BindingGeneration, ContactSpaceID: space, ContactID: member.ContactID, State: "admitted"}
		// The EXPECTED admission must be fully sealed before it is compared with
		// the stored row; an unsealed expected identity is permanently empty.
		admission.Seal()
		stored := new(m.SpaceGrantAdmission)
		// Read RAW: a record constructor that calls Seal() would overwrite the
		// persisted AdmissionIdentity/GenerationIndex before they are validated.
		ar := m.NewSpaceAccessRecordRaw(project.SpaceID, project.ProjectID, "spaceGrantAdmissions", admission.Key(), stored)
		storedExists := false
		err = tx.Get(ctx, ar)
		if err == nil {
			storedExists = true
			// Validate the raw persisted identity/index BEFORE deriving a key
			// from the stored value (Key() seals and would mask corruption).
			if stored.AdmissionIdentity != stored.Identity() || stored.GenerationIndex != m.SpaceAdmissionGenerationIndex(stored.OwningSpaceID, stored.ProjectID, stored.GranteeSpaceID, stored.GrantGeneration, stored.State) {
				return spaceAccessError("conflict")
			}
			if stored.State != "admitted" && stored.State != "blocked" && stored.State != "suppressed" {
				return spaceAccessError("conflict")
			}
			storedProbe := *stored
			if storedProbe.Key() != admission.Key() {
				return spaceAccessError("conflict")
			}
			if stored.AdmissionIdentity == admission.AdmissionIdentity {
				if (stored.State == "suppressed" || stored.State == "blocked") && (rootProof.NeedsEnrollment || member.NeedsEnrollment || p.ProjectLifecycleEpoch == "") {
					return spaceAccessError("readmission_required")
				}
				// An exact same-tuple replay is idempotent. A refusal state is
				// returned unchanged (never promoted to access); the delivery
				// boundary acknowledges it as a refusal rather than as success.
				stateResult = stored.State
				return nil
			}
			// Same current row, different identity. A refused row may only
			// request fresh admission when it has a RELIABLE current-native anchor
			// and the delivered event is an exact native authority transition with
			// a genuinely different MEMBERSHIP generation. Binding-only,
			// root/project-lifecycle-only, metadata-repair, creation and legacy
			// unknown events cannot revive a refusal.
			if stored.State == "suppressed" || stored.State == "blocked" {
				if !stored.RefusalAnchorReliable || stored.MembershipGeneration == "" {
					return spaceAccessError("readmission_required")
				}
				if event == nil || event.TransitionKind != contract4contactus.ContactAuthorityTransitionNative || event.MembershipGeneration == stored.MembershipGeneration {
					return spaceAccessError("readmission_required")
				}
			} else if event == nil && (p.ProjectLifecycleEpoch == "" || rootProof.NeedsEnrollment || member.NeedsEnrollment) {
				return spaceAccessError("readmission_required")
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
		// Metadata enrollment reads finish before any Apply/write.
		enrollment := newSpaceAccessEnrollment(s, tx)
		rootSnapshot, err := enrollment.roots.prepare(ctx, space)
		if err != nil {
			return err
		}
		contactSnapshot, err := enrollment.contacts.prepare(ctx, space, member.ContactID, actor)
		if err != nil {
			return err
		}
		projectEpochPending := false
		if p.ProjectLifecycleEpoch == "" {
			if err = p.InitializeProjectLifecycleEpoch(); err != nil {
				return err
			}
			projectEpochPending = true
		}
		admission.RootLifecycleEpoch = rootSnapshot.LifecycleEpoch
		admission.ProjectLifecycleEpoch = p.ProjectLifecycleEpoch
		admission.MembershipGeneration = contactSnapshot.MembershipGeneration
		admission.BindingGeneration = contactSnapshot.BindingGeneration
		// Metadata repair of the same real member preserves its decision; a
		// genuine root/project lifecycle change must run fresh current checks.
		preserveState := storedExists && event == nil && (rootProof.NeedsEnrollment || member.NeedsEnrollment)
		reliableAnchor := !rootProof.NeedsEnrollment && !member.NeedsEnrollment && rootProof.LifecycleEpoch != "" && validProjectLifecycleEpoch(admission.ProjectLifecycleEpoch)
		if preserveState {
			admission.State = stored.State
			admission.RefusalAnchorReliable = stored.RefusalAnchorReliable
		}
		union := admissionContactUnion(direct, active, "")
		union[qualifiedContactKey(space, member.ContactID)] = true
		if !preserveState && (funding.ContactLimit >= 0 && int64(len(union)) > funding.ContactLimit || len(active) >= maxSpaceGrantAdmissions && active[admission.Key()] == nil) {
			// A new blocked decision is anchored to this current native tuple.
			// A legacy blank/malformed proof is explicitly marked unreliable so
			// a later event cannot be mistaken for a newer genuine join.
			admission.State = "blocked"
			admission.RefusalAnchorReliable = reliableAnchor
		}
		if admission.State == "admitted" {
			admission.RefusalAnchorReliable = false
		}
		// Set the FINAL state before sealing the identity/index that are stored.
		admission.Seal()
		if err = enrollment.apply(ctx); err != nil {
			return err
		}
		if projectEpochPending {
			if err = s.writeProjectLifecycleEpoch(ctx, tx, ref, p); err != nil {
				return err
			}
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
		eventKey := m.SpaceAccessIdentity("admit", admission.AdmissionIdentity)
		audit := &spaceAccessAudit{Actor: actor, Intent: "admit", SpaceID: space, Policy: m.SpaceAccessPolicyVersion, Reason: stateResult, AdmissionTuples: []m.SpaceGrantAdmission{*admission}, AdmissionIdentities: []string{admission.AdmissionIdentity}, Revision: state.Revision, Generation: slot.Generation, RootLifecycleEpoch: admission.RootLifecycleEpoch, At: s.now().UTC()}
		return tx.Set(ctx, m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantAudit", eventKey, audit))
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
