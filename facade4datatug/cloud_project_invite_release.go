// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

// CloudProjectOwnerContact is the contact the project's graph names as its one
// owner, or "" when it names none, several, or a malformed one.
func CloudProjectOwnerContact(spaceID string, project *models4datatug.SharedLinkedProject) string {
	owner := ""
	for key, item := range project.Related["contactus"]["contacts"] {
		if item == nil || item.RolesOfItem[string(models4datatug.ProjectRoleOwner)] == nil {
			continue
		}
		ref, err := contactRefFromGraphKey(coretypes.SpaceID(spaceID), key)
		if err != nil || owner != "" {
			return ""
		}
		owner = ref.ItemRef.ItemID
	}
	return owner
}

// RevokedCloudInviteRelease is what ReleaseRevokedCloudInvites cleared.
type RevokedCloudInviteRelease struct {
	PendingRemoved, ReservationsReleased, QuotaReturned int
	// HeldInviteID is a revoked invite whose reservation and quota slot stay,
	// because returning the slot needs the owner's plan account (payer) and none
	// was given. The next join on the project clears the slot once it is stale.
	HeldInviteID string
}

// revokedSlotRelease decides what happens to a project slot a revoked invite
// holds: the writes that release it, and -1 when its count goes back to the
// owner's quota.
func revokedSlotRelease(ctx context.Context, tx dal.ReadTransaction, ref CloudProjectRef, project *models4datatug.SharedLinkedProject, inviteIDs []string, at time.Time) ([]update.Update, int64, error) {
	admitted, err := cloudProjectAdmitted(ctx, tx, ref.SpaceID, ref.ProjectID)
	if err != nil {
		return nil, 0, err
	}
	live := project.CloudProjectSharing
	live.QuotaReservations = maps.Clone(project.QuotaReservations)
	maps.DeleteFunc(live.QuotaReservations, func(id string, _ *models4datatug.CloudProjectQuotaReservation) bool {
		return slices.Contains(inviteIDs, id)
	})
	released, refund := cloudSlotReleaseUpdates(live, admitted || project.OwnerQuotaMembers() > 0, project.QuotaSlot.InviteID, at, true, defaultCloudReservationTTL)
	return released, refund, nil
}

// PreviewHeldCloudInviteSlot reads, and never writes, which revoked invite
// ReleaseRevokedCloudInvites would leave holding the project's quota slot with
// this payer, or "" when it would leave none.
func PreviewHeldCloudInviteSlot(ctx context.Context, db dal.DB, ref CloudProjectRef, inviteIDs []string, payer string, at time.Time) (string, error) {
	held := ""
	err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		held = ""
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, projectRecord); err != nil {
			return err
		}
		slot := project.QuotaSlot
		if payer != "" || slot == nil || !slices.Contains(inviteIDs, slot.InviteID) {
			return nil
		}
		_, refund, err := revokedSlotRelease(ctx, tx, ref, project, inviteIDs, at)
		if refund != 0 {
			held = slot.InviteID
		}
		return err
	})
	return held, err
}

// ReleaseRevokedCloudInvites clears, in one transaction that rereads the
// project, what the project holds for invites invitus has revoked: their
// pending records and quota reservations. No join can finish on a revoked
// invite: its claim fails, and a finalize needs the pending record. A project
// slot one of them held passes to the earliest other live reservation, or goes
// back to the owner's quota unless an admission or owner-quota member consumed
// it. Running it again writes nothing and returns nothing twice.
func ReleaseRevokedCloudInvites(ctx context.Context, db dal.DB, ref CloudProjectRef, inviteIDs []string, mode, product, payer string, at time.Time) (RevokedCloudInviteRelease, error) {
	var out RevokedCloudInviteRelease
	err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		out = RevokedCloudInviteRelease{}
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, projectRecord); err != nil {
			return err
		}
		var updates, quotaUpdates []update.Update
		var quotaKey *record.Key
		if slot := project.QuotaSlot; slot != nil && slices.Contains(inviteIDs, slot.InviteID) {
			released, refund, err := revokedSlotRelease(ctx, tx, ref, project, inviteIDs, at)
			if err != nil {
				return err
			}
			if refund != 0 && payer == "" {
				out.HeldInviteID = slot.InviteID
			} else {
				updates = released
			}
			if refund != 0 && payer != "" {
				quotaRecord, quota := models4datatug.NewProtectedProjectQuotaRecord(mode, product, payer)
				err := tx.Get(ctx, quotaRecord)
				if err != nil && !record.IsNotFound(err) {
					return err
				}
				if err == nil && quota.Allocated > 0 {
					quotaKey = quotaRecord.Key()
					quotaUpdates = []update.Update{update.ByFieldPath([]string{"Allocated"}, quota.Allocated+refund), update.ByFieldPath([]string{"Revision"}, quota.Revision+1)}
					out.QuotaReturned = 1
				}
			}
		}
		for _, inviteID := range inviteIDs {
			if project.Invites[inviteID] != nil {
				updates = append(updates, update.DeleteByFieldPath("invites", inviteID))
				out.PendingRemoved++
			}
			if project.QuotaReservations[inviteID] != nil && inviteID != out.HeldInviteID {
				updates = append(updates, update.DeleteByFieldPath("quotaReservations", inviteID))
				out.ReservationsReleased++
			}
		}
		if quotaKey != nil {
			if err := tx.Update(ctx, quotaKey, quotaUpdates); err != nil {
				return err
			}
		}
		if len(updates) == 0 {
			return nil
		}
		return tx.Update(ctx, projectRecord.Key(), updates)
	})
	return out, err
}
