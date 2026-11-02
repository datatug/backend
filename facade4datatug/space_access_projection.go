package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"sort"
)

// Only genuine direct edges are editable. Inherited roles remain a separate
// read-only projection; never serialize them as contact assignments.
func (s *SharedProjectService) spaceAccessContactProjection(ctx context.Context, tx dal.ReadTransaction, actor string, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject) ([]m.SpaceAccessContact, error) {
	direct, err := readProjectContactRoles(ref.SpaceID, p.WithRelatedAndIDs, s.ownerLinks.catalog)
	if err != nil {
		return nil, err
	}
	admissionState := map[contract4linkage.RelationshipEntityRef]string{}
	_, authority, err := readSpaceAccessState(ctx, tx, ref)
	if err != nil {
		return nil, err
	}
	// Read only current directory members' deterministic current rows. A
	// long suppressed/blocked history must not exhaust the active envelope or
	// turn an Owner view into an unbounded history query.
	for id, slot := range authority.Slots {
		if slot.Revoked || slot.Generation < 1 {
			continue
		}
		if _, e := nativeDirectoryMember(ctx, tx, id, actor); e != nil {
			continue
		}
		cohort, e := nativeSpaceCohort(ctx, tx, id)
		if e != nil {
			continue
		}
		roles, associated, e := nativeReciprocalSpaceRoles(ctx, tx, ref, p, id)
		if e != nil || !associated || len(roles) == 0 {
			continue
		}
		rootProof, e := s.readRootLifecycleProof(ctx, tx, id)
		if e != nil || rootProof.NeedsEnrollment {
			continue
		}
		for _, member := range cohort {
			a := m.SpaceGrantAdmission{OwningSpaceID: string(ref.SpaceID), ProjectID: ref.ItemRef.ItemID, GranteeSpaceID: id, GrantGeneration: slot.Generation, RootLifecycleEpoch: rootProof.LifecycleEpoch, ProjectLifecycleEpoch: p.ProjectLifecycleEpoch, MembershipGeneration: member.MembershipGeneration, BindingGeneration: member.BindingGeneration, ContactSpaceID: id, ContactID: member.ContactID}
			a.Seal()
			key := a.Key()
			stored := new(m.SpaceGrantAdmission)
			if tx.Get(ctx, m.NewSpaceAccessRecordRaw(string(ref.SpaceID), ref.ItemRef.ItemID, "spaceGrantAdmissions", key, stored)) != nil {
				continue
			}
			if stored.AdmissionIdentity != stored.Identity() || stored.GenerationIndex != m.SpaceAdmissionGenerationIndex(stored.OwningSpaceID, stored.ProjectID, stored.GranteeSpaceID, stored.GrantGeneration, stored.State) {
				continue
			}
			storedProbe := *stored
			if storedProbe.Key() != key || stored.AdmissionIdentity != a.AdmissionIdentity || stored.State != "suppressed" && stored.State != "blocked" {
				continue
			}
			contact := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(id), ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: member.ContactID}}
			if _, ok := direct[contact]; !ok {
				direct[contact] = []string{}
			}
			admissionState[contact] = "readmission_required"
		}
	}
	out := make([]m.SpaceAccessContact, 0, len(direct))
	for contact, roles := range direct {
		row := m.SpaceAccessContact{ContactRef: m.SpaceAccessContactRef{SpaceID: string(contact.SpaceID), ContactID: contact.ItemRef.ItemID}, Roles: roles, EffectiveRoles: []string{}, State: "unavailable"}
		// Project ownership alone is no authority to disclose a foreign directory.
		if _, e := nativeDirectoryMember(ctx, tx, string(contact.SpaceID), actor); e != nil {
			continue
		}
		current, e := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, tx, contact)
		if e != nil {
			return nil, e
		}
		if current.Exists {
			row.Title = current.Title
			if current.Active && current.UserID != "" {
				effective, _, _, e := s.spaceAccessRoles(ctx, tx, current.UserID, ref, p)
				if e != nil {
					return nil, e
				}
				row.EffectiveRoles = effective
				row.State = "active"
				if len(effective) == 0 {
					row.State = "inactive"
				}
			}
		}
		if state := admissionState[contact]; state != "" {
			row.State = state
			row.BlockedReason = "readmission_required"
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].ContactRef, out[j].ContactRef
		if a.SpaceID != b.SpaceID {
			return a.SpaceID < b.SpaceID
		}
		return a.ContactID < b.ContactID
	})
	return out, nil
}
