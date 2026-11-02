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
	for _, state := range []string{"suppressed", "blocked"} {
		rows, e := readSpaceAdmissionsByState(ctx, tx, ref, state)
		if e != nil {
			return nil, e
		}
		for _, a := range rows {
			if _, e = nativeSpaceMember(ctx, tx, a.ContactSpaceID, actor); e != nil {
				continue
			}
			contact := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(a.ContactSpaceID), ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: a.ContactID}}
			current, e := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, tx, contact)
			if e != nil || !current.Exists || !current.Active || current.UserID == "" {
				continue
			}
			member, e := nativeSpaceMember(ctx, tx, a.GranteeSpaceID, current.UserID)
			slot := authority.Slots[a.GranteeSpaceID]
			roles, associated, e2 := nativeReciprocalSpaceRoles(ctx, tx, ref, p, a.GranteeSpaceID)
			if e != nil || e2 != nil || !associated || len(roles) == 0 || slot.Revoked || slot.Generation != a.GrantGeneration || member.ContactID != a.ContactID || member.MembershipGeneration != a.MembershipGeneration || member.BindingGeneration != a.BindingGeneration {
				continue
			}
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
		if _, e := nativeSpaceMember(ctx, tx, string(contact.SpaceID), actor); e != nil {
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
