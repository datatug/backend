// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/invitus/dbo4invitus"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dal4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

// projectInviteMinPinDigits is the PIN length invitus gives a gated invite
// since sneat-core-modules v0.107.2 (its gatedInvitePinDigits, unexported; a
// test pins the two together). A pending invite with a shorter PIN predates it.
const projectInviteMinPinDigits = 18

// What the sweep did, or in a dry run would do, with one invite.
const (
	InvitePinSweepWouldRevoke     = "would_revoke"
	InvitePinSweepRevoked         = "revoked"
	InvitePinSweepNoLongerPending = "no_longer_pending"
	InvitePinSweepNoSpaceOwner    = "no_space_owner"
)

// ProjectInvitePinSweep is the operator's report. It carries IDs and PIN
// lengths, never a PIN.
type ProjectInvitePinSweep struct {
	Applied               bool                          `json:"applied"`
	ProjectSpaces         int                           `json:"projectSpaces"`
	UngatedSpaces         []string                      `json:"ungatedSpaces"`
	Invites               []ProjectInvitePinSweepInvite `json:"invites"`
	PendingRecordsRemoved int                           `json:"pendingRecordsRemoved"`
}

// ProjectInvitePinSweepInvite is one short-PIN invite the sweep found.
type ProjectInvitePinSweepInvite struct {
	SpaceID   string `json:"spaceID"`
	InviteID  string `json:"inviteID"`
	Status    string `json:"status"`
	PinDigits int    `json:"pinDigits"`
	Gated     bool   `json:"gated"`
	Outcome   string `json:"outcome"`
}

// Seams for tests.
var (
	readSpaceOwner    = dal4spaceus.ReadSpaceOwnerInSession
	revokeSpaceInvite = facade4invitus.RevokeSpaceInvites
)

// SweepProjectInvitePins finds the pending invites with a short PIN in
// dedicated project Spaces. Without apply it only reads. With apply it stamps
// the gate on ungated Spaces, so a member cannot mint another short-PIN invite
// through Sneat's public routes, revokes those invites through invitus'
// revoke_space_invites as the Space's owner, and removes the DataTug pending
// record of every revoked invite, so project_access stops listing it and an
// operation replay mints a new invite. A rerun finishes what a failed run left.
func SweepProjectInvitePins(ctx context.Context, db dal.DB, apply bool) (ProjectInvitePinSweep, error) {
	sweep := ProjectInvitePinSweep{Applied: apply, UngatedSpaces: []string{}, Invites: []ProjectInvitePinSweepInvite{}}
	inventory, err := facade4datatug.NewDALProtectedProjectInventory(db)
	if err != nil {
		return sweep, err
	}
	projects, err := inventory.DedicatedCloudProjects(ctx)
	if err != nil {
		return sweep, err
	}
	for start := 0; start < len(projects); {
		end := start + 1
		for end < len(projects) && projects[end].SpaceID == projects[start].SpaceID {
			end++
		}
		if err := sweep.sweepSpace(ctx, db, apply, projects[start:end]); err != nil {
			return sweep, fmt.Errorf("space %s: %w", projects[start].SpaceID, err)
		}
		start = end
	}
	return sweep, nil
}

func (sweep *ProjectInvitePinSweep) sweepSpace(ctx context.Context, db dal.DB, apply bool, projects []facade4datatug.CloudProjectRef) error {
	spaceID := projects[0].SpaceID
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(spaceID))
	if err := db.Get(ctx, space.Record); err != nil {
		if record.IsNotFound(err) {
			return nil // An orphaned project; invitus claims need the Space.
		}
		return err
	}
	sweep.ProjectSpaces++
	if space.Data.InviteGate == "" {
		sweep.UngatedSpaces = append(sweep.UngatedSpaces, spaceID)
		if apply {
			if err := gateProjectSpace(ctx, db, spaceID, projects[0].ProjectID); err != nil {
				return err
			}
		}
	}
	invites, err := readSpaceInvites(ctx, db, spaceID)
	if err != nil {
		return err
	}
	owner, err := currentSpaceOwner(ctx, db, space)
	if err != nil {
		return err
	}
	var revoked []string
	for _, invite := range invites {
		if invite.Data.Status == dbo4invitus.InviteStatusRevoked {
			revoked = append(revoked, invite.ID)
			continue
		}
		if !dbo4invitus.IsPendingLikeInviteStatus(invite.Data.Status) || len(invite.Data.Pin) >= projectInviteMinPinDigits {
			continue
		}
		found := ProjectInvitePinSweepInvite{
			SpaceID: spaceID, InviteID: invite.ID, Status: string(invite.Data.Status),
			PinDigits: len(invite.Data.Pin), Gated: invite.Data.Gate != "", Outcome: InvitePinSweepWouldRevoke,
		}
		switch {
		case owner == "":
			found.Outcome = InvitePinSweepNoSpaceOwner
		case apply:
			ownerCtx := facade.NewContextWithUserID(facade.WithSneatDB(ctx, db), owner)
			response, err := revokeSpaceInvite(ownerCtx, facade4invitus.RevokeSpaceInvitesRequest{
				SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: space.ID}, InviteID: invite.ID,
			})
			if err != nil {
				return fmt.Errorf("revoke invite %s: %w", invite.ID, err)
			}
			if found.Outcome = InvitePinSweepNoLongerPending; response.RevokedCount == 1 {
				found.Outcome = InvitePinSweepRevoked
				revoked = append(revoked, invite.ID)
			}
		}
		sweep.Invites = append(sweep.Invites, found)
	}
	if !apply {
		return nil
	}
	for _, project := range projects {
		removed, err := removePendingInviteRecords(ctx, db, project, revoked)
		if err != nil {
			return err
		}
		sweep.PendingRecordsRemoved += removed
	}
	return nil
}

// readSpaceInvites reads every invite of a Space. It filters on spaceID alone,
// as invitus' own revoke does: old invites may have no status field to match.
func readSpaceInvites(ctx context.Context, db dal.DB, spaceID string) ([]facade4invitus.InviteEntry, error) {
	query := dal.From(dal.NewCollectionRef(facade4invitus.InvitesCollection, "i", facade4invitus.NewInviteKeyWithoutID().Parent())).NewQuery().
		WhereField("spaceID", dal.Equal, spaceID).
		SelectIntoRecord(func() record.Record {
			return record.NewRecordWithData(facade4invitus.NewInviteKeyWithoutID(), new(dbo4invitus.InviteDbo))
		})
	reader, err := db.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("query invites: %w", err)
	}
	defer func() { _ = reader.Close() }()
	var invites []facade4invitus.InviteEntry
	for {
		row, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			return invites, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read invites: %w", err)
		}
		invites = append(invites, facade4invitus.NewInviteEntryWithDbo(row.Key().ID.(string), row.Data().(*dbo4invitus.InviteDbo)))
	}
}

// currentSpaceOwner is the first Space user revoke_space_invites accepts as
// the owner, or "" when none is.
func currentSpaceOwner(ctx context.Context, db dal.DB, space dbo4spaceus.SpaceEntry) (string, error) {
	userIDs := slices.Sorted(slices.Values(space.Data.UserIDs))
	for _, userID := range userIDs {
		_, _, err := readSpaceOwner(ctx, db, space.ID, userID)
		if err == nil {
			return userID, nil
		}
		if !dal4spaceus.IsNotSpaceOwner(err) {
			return "", err
		}
	}
	return "", nil
}

// removePendingInviteRecords removes the project's pending records of invites
// that were revoked, and reports how many it removed.
func removePendingInviteRecords(ctx context.Context, db dal.DB, ref facade4datatug.CloudProjectRef, inviteIDs []string) (removed int, err error) {
	if len(inviteIDs) == 0 {
		return 0, nil
	}
	err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, projectRecord); err != nil {
			return err
		}
		var updates []update.Update
		for _, inviteID := range inviteIDs {
			if project.Invites[inviteID] != nil {
				updates = append(updates, update.DeleteByFieldPath("invites", inviteID))
			}
		}
		removed = len(updates)
		if removed == 0 {
			return nil
		}
		return tx.Update(ctx, projectRecord.Key(), updates)
	})
	return removed, err
}
