package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

// ensureCloudSpaceQuota reuses the existing complete-inventory initialization
// authority. A missing quota is never guessed to be zero and a preview creates
// no access edge or project allocation. Confirmation reserves its allocation.
func (s *SharedProjectService) ensureCloudSpaceQuota(ctx context.Context, actor string, req m.SpaceAccessRequest) error {
	if len(req.Roles) == 0 || s == nil || s.db == nil || s.paid == nil || s.sharing == nil {
		return nil
	}
	var ownerID, payerID string
	needSeed := false
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(req.ProjectRef.SpaceID, req.ProjectRef.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return spaceAccessError("denied")
		}
		if !p.IsCloudProject() {
			return nil
		}
		if p.Access != m.AccessProtected || p.Archived != nil {
			return spaceAccessError("unsupported_ref")
		}
		ref := nativeProjectSpaceRef(req.ProjectRef)
		roles, _, _, err := s.spaceAccessRoles(ctx, tx, actor, ref, p)
		if err != nil || !slices.Contains(roles, "owner") {
			return spaceAccessError("denied")
		}
		admission, err := readCloudOwnerAdmission(ctx, tx, ref)
		if err != nil {
			return err
		}
		if admission != nil {
			return nil
		}
		owner, _, err := s.readCloudProjectParties(ctx, tx, ref, p)
		if err != nil {
			return spaceAccessError("entitlement_unavailable")
		}
		ownerID = owner.state.UserID
		payerID, err = s.resolvePayerInTransaction(ctx, tx, ownerID)
		if err != nil {
			return err
		}
		quota, err := s.readCloudOwnerQuota(ctx, tx, ownerID, payerID, s.now().UTC())
		if err != nil || quota.access == nil {
			return spaceAccessError("entitlement_unavailable")
		}
		needSeed = quota.quota == nil
		return nil
	})
	if err != nil || !needSeed {
		return err
	}
	basis, err := s.seedCloudOwnerBasis(ctx, payerID)
	if err != nil {
		return spaceAccessError("entitlement_unavailable")
	}
	err = InitializeProtectedProjectQuota(ctx, s.db, *s.paid, ownerID, payerID, basis, cloudOwnerBasisAuthority{service: s, ownerID: ownerID, payerID: payerID, at: s.now().UTC()})
	if errors.Is(err, ErrSharedProjectConflict) {
		return nil
	}
	if err != nil {
		return spaceAccessError("entitlement_unavailable")
	}
	return nil
}

// pendingCloudSpaceFunding resolves the fresh project's sponsor through the
// same Cloud owner/Pro/quota ports used by owner-quota joins. Permission Owner
// selection never invents a cheaper payer or waives either protected limit.
func (s *SharedProjectService) pendingCloudSpaceFunding(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject) (spaceAccessFunding, error) {
	var out spaceAccessFunding
	if s.paid == nil || s.sharing == nil {
		return out, spaceAccessError("entitlement_unavailable")
	}
	ownerParty, _, err := s.readCloudProjectParties(ctx, tx, ref, p)
	if err != nil {
		return out, spaceAccessError("entitlement_unavailable")
	}
	payer, err := s.resolvePayerInTransaction(ctx, tx, ownerParty.state.UserID)
	if err != nil {
		return out, spaceAccessError("entitlement_unavailable")
	}
	owner, err := s.readCloudOwnerQuota(ctx, tx, ownerParty.state.UserID, payer, s.now().UTC())
	if err != nil || owner.access == nil || owner.quota == nil || owner.access.contactLimit != 5 {
		return out, spaceAccessError("entitlement_unavailable")
	}
	charge := p.QuotaSlot == nil
	if charge && owner.quota.Allocated >= owner.access.projectLimit {
		return out, spaceAccessError("capacity_exceeded")
	}
	revision := owner.quota.Revision
	if charge {
		revision++
	}
	admission := s.cloudOwnerAdmission(owner, ownerParty, CloudProjectJoinCommand{SpaceID: string(ref.SpaceID), ProjectID: ref.ItemRef.ItemID, InviteID: "space_access"}, s.now().UTC(), revision)
	b, _ := json.Marshal([]any{owner.access.fence, owner.access.limitsVersion, owner.quota, p.QuotaSlot})
	out = spaceAccessFunding{Kind: "pro", Fence: m.SpaceAccessIdentity(string(b)), ContactLimit: owner.access.contactLimit, PendingAdmission: admission, QuotaRecord: owner.quotaRecord, Quota: owner.quota, ChargeQuota: charge, ClearSlot: p.QuotaSlot != nil}
	return out, nil
}

func applyPendingSpaceFunding(ctx context.Context, tx dal.ReadwriteTransaction, ref contract4linkage.RelationshipEntityRef, funding spaceAccessFunding) error {
	if funding.PendingAdmission == nil {
		return nil
	}
	r, value := m.NewProjectAdmissionRecord(string(ref.SpaceID), ref.ItemRef.ItemID)
	*value = *funding.PendingAdmission
	if err := tx.Insert(ctx, r); err != nil {
		return err
	}
	if funding.ChargeQuota {
		if funding.Quota == nil || funding.QuotaRecord == nil {
			return spaceAccessError("entitlement_unavailable")
		}
		if err := tx.Update(ctx, funding.QuotaRecord.Key(), []update.Update{update.ByFieldName("Allocated", funding.Quota.Allocated+1), update.ByFieldName("Revision", funding.Quota.Revision+1)}); err != nil {
			return err
		}
	}
	if funding.ClearSlot {
		r, _ := m.NewSharedLinkedProjectRecord(string(ref.SpaceID), ref.ItemRef.ItemID)
		if err := tx.Update(ctx, r.Key(), []update.Update{update.DeleteByFieldPath("quotaSlot")}); err != nil {
			return err
		}
	}
	return nil
}
