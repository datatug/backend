package facade4datatug

import (
	"context"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

func (s *SharedProjectService) readManagedCloudAccess(ctx context.Context, actor, space, project string) (CloudProjectAccess, bool, error) {
	var out CloudProjectAccess
	found := false
	if s == nil || s.db == nil || actor == "" || m.ValidateSharedProjectIdentifier(space) != nil || m.ValidateSharedProjectIdentifier(project) != nil {
		return out, false, nil
	}
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(space, project)
		if err := tx.Get(ctx, r); err != nil {
			if record.IsNotFound(err) {
				return nil
			}
			return err
		}
		if !p.IsCloudProject() || !managedSpaceProject(p) {
			return nil
		}
		found = true
		access, roles, err := s.nativeSpaceProjectAccess(ctx, tx, actor, cloudProjectRef(space, project), p, false)
		if err != nil {
			return err
		}
		out.You = "viewer"
		if slices.Contains(roles, "contributor") {
			out.You = "contributor"
		}
		if access.CanManageAssignments {
			out.You = "owner"
		}
		_, bases, _, err := s.spaceAccessRoles(ctx, tx, actor, cloudProjectRef(space, project), p)
		if err != nil {
			return err
		}
		out.Bases = bases
		// Private contact directories/payer identities are not projected through a
		// role-summary endpoint, even for a cross-Space inherited Owner.
		out.Spaces = map[string]m.SpaceAccessGrant{}
		_, state, err := readSpaceAccessState(ctx, tx, cloudProjectRef(space, project))
		if err != nil {
			return err
		}
		ids, err := projectSpaceIDs(p)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, e := nativeSpaceMember(ctx, tx, id, actor); e != nil {
				continue
			}
			roles, associated, e := nativeReciprocalSpaceRoles(ctx, tx, cloudProjectRef(space, project), p, id)
			if e != nil || !associated {
				continue
			}
			slot := state.Slots[id]
			out.Spaces[id] = m.SpaceAccessGrant{Roles: roles, Generation: slot.Generation, Revision: state.Revision, State: "active"}
		}
		return nil
	})
	return out, found, err
}

func (s *SharedProjectService) readManagedCloudAI(ctx context.Context, actor, space, project string) (ProjectAIEligibility, bool, error) {
	var out ProjectAIEligibility
	found := false
	if s == nil || s.db == nil || s.now == nil {
		return out, false, nil
	}
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(space, project)
		if err := tx.Get(ctx, r); err != nil {
			if record.IsNotFound(err) {
				return nil
			}
			return err
		}
		if !p.IsCloudProject() || !managedSpaceProject(p) {
			return nil
		}
		found = true
		ref := cloudProjectRef(space, project)
		if _, _, err := s.nativeSpaceProjectAccess(ctx, tx, actor, ref, p, false); err != nil {
			return err
		}
		admission, err := readCloudOwnerAdmission(ctx, tx, ref)
		if err != nil {
			return err
		}
		if admission == nil || s.paid == nil {
			return ErrProjectAIEligibilityUnavailable
		}
		// Permission Owner status never changes the immutable funding sponsor or
		// creates a new Business AI entitlement.
		out, err = s.projectAIEligibilityForAdmission(ctx, tx, *s.paid, admission, s.now().UTC())
		return err
	})
	return out, found, err
}
