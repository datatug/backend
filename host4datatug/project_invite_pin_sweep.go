// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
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

// The plan a cloud project's owner quota is kept under; the host binds the same.
const (
	projectQuotaMode    = "live"
	projectQuotaProduct = "datatug"
)

// What the sweep did, or in a dry run would do, with one invite.
const (
	InvitePinSweepWouldRevoke     = "would_revoke"
	InvitePinSweepRevoked         = "revoked"
	InvitePinSweepNoLongerPending = "no_longer_pending"
	// InvitePinSweepNoSpaceOwner: nobody can revoke it; the invite stays pending.
	InvitePinSweepNoSpaceOwner = "no_space_owner"
	// InvitePinSweepForeignGate: another product's invite; the sweep leaves it.
	InvitePinSweepForeignGate = "foreign_gate"
	// InvitePinSweepQuotaSlotHeld: a revoked invite still holds the owner's quota
	// slot, because the project owner's plan account could not be resolved.
	InvitePinSweepQuotaSlotHeld = "quota_slot_held"
)

// ProjectInvitePinSweep is the operator's report. It carries IDs and PIN
// lengths, never a PIN. The ToRemove and ToRelease counts are what a dry run
// found and apply would do; the others are what apply did.
type ProjectInvitePinSweep struct {
	Applied                bool                          `json:"applied"`
	ProjectSpaces          int                           `json:"projectSpaces"`
	UngatedSpaces          []string                      `json:"ungatedSpaces"`
	Invites                []ProjectInvitePinSweepInvite `json:"invites"`
	PendingRecordsToRemove int                           `json:"pendingRecordsToRemove"`
	ReservationsToRelease  int                           `json:"reservationsToRelease"`
	PendingRecordsRemoved  int                           `json:"pendingRecordsRemoved"`
	ReservationsReleased   int                           `json:"reservationsReleased"`
	QuotaReturned          int                           `json:"quotaReturned"`
}

// ProjectInvitePinSweepInvite is one invite the sweep has something to say about.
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
	readSpaceOwner        = dal4spaceus.ReadSpaceOwnerInSession
	revokeSpaceInvite     = facade4invitus.RevokeSpaceInvites
	resolveQuotaPayer     = personalQuotaPayer
	releaseRevokedInvites = facade4datatug.ReleaseRevokedCloudInvites
	readQuotaPayerAccount = ReadPersonalAccountInTransaction
	previewHeldSlot       = facade4datatug.PreviewHeldCloudInviteSlot
	sweepNow              = time.Now
)

// SweepProjectInvitePins finds the pending invites with a short PIN in
// dedicated project Spaces. Without apply it only reads. With apply it stamps
// the gate on ungated Spaces, so a member cannot mint another short-PIN invite
// through Sneat's public routes, revokes those invites through invitus'
// revoke_space_invites as the Space's owner, and clears what DataTug holds for
// every revoked invite: the pending record, so project_access stops listing it
// and an operation replay mints a new invite, and an abandoned quota
// reservation, so the owner's slot does not stay allocated. An invite or Space
// another product gates is reported and left alone. A Space with no current
// owner is still stamped, but its invites stay pending and are reported. A
// rerun finishes what a failed run left.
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

func foreignInviteGate(gate string) bool {
	return gate != "" && gate != ProjectJoinInviteGate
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
	var revoked []string // Invites DataTug's records of which are dead.
	for _, invite := range invites {
		foreign := foreignInviteGate(space.Data.InviteGate) || foreignInviteGate(invite.Data.Gate)
		if invite.Data.Status == dbo4invitus.InviteStatusRevoked {
			if !foreign {
				revoked = append(revoked, invite.ID)
			}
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
		case foreign:
			found.Outcome = InvitePinSweepForeignGate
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
		default:
			revoked = append(revoked, invite.ID) // Counted below as what apply would clear.
		}
		sweep.Invites = append(sweep.Invites, found)
	}
	if len(revoked) == 0 {
		return nil
	}
	for _, project := range projects {
		if err := sweep.clearRevoked(ctx, db, apply, project, revoked); err != nil {
			return err
		}
	}
	return nil
}

// clearRevoked counts, or with apply clears, what the project holds for revoked
// invites. A dry run reports the same quota_slot_held rows apply would.
func (sweep *ProjectInvitePinSweep) clearRevoked(ctx context.Context, db dal.DB, apply bool, ref facade4datatug.CloudProjectRef, inviteIDs []string) error {
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err := db.Get(ctx, projectRecord); err != nil {
		return err
	}
	payer := ""
	if project.QuotaSlot != nil && slices.Contains(inviteIDs, project.QuotaSlot.InviteID) {
		// The quota is the project owner's, who need not be the Space owner.
		var err error
		if payer, err = resolveQuotaPayer(ctx, db, ref.SpaceID, facade4datatug.CloudProjectOwnerContact(ref.SpaceID, project)); err != nil {
			return err
		}
	}
	held := ""
	if apply {
		released, err := releaseRevokedInvites(ctx, db, ref, inviteIDs, projectQuotaMode, projectQuotaProduct, payer, sweepNow().UTC())
		if err != nil {
			return err
		}
		sweep.PendingRecordsRemoved += released.PendingRemoved
		sweep.ReservationsReleased += released.ReservationsReleased
		sweep.QuotaReturned += released.QuotaReturned
		held = released.HeldInviteID
	} else {
		var err error
		if held, err = previewHeldSlot(ctx, db, ref, inviteIDs, payer, sweepNow().UTC()); err != nil {
			return err
		}
		for _, inviteID := range inviteIDs {
			if project.Invites[inviteID] != nil {
				sweep.PendingRecordsToRemove++
			}
			if project.QuotaReservations[inviteID] != nil && inviteID != held {
				sweep.ReservationsToRelease++
			}
		}
	}
	if held != "" {
		sweep.Invites = append(sweep.Invites, ProjectInvitePinSweepInvite{
			SpaceID: ref.SpaceID, InviteID: held,
			Status: string(dbo4invitus.InviteStatusRevoked), Outcome: InvitePinSweepQuotaSlotHeld,
		})
	}
	return nil
}

// personalQuotaPayer is the plan account of the project owner's contact, or ""
// when the contact has no user or the user no personal account.
func personalQuotaPayer(ctx context.Context, db dal.DB, spaceID, contactID string) (string, error) {
	if contactID == "" {
		return "", nil
	}
	contact, err := getInviteContact(ctx, db, coretypes.SpaceID(spaceID), contactID)
	if err != nil {
		if record.IsNotFound(err) {
			return "", nil
		}
		return "", err
	}
	// Read only: the checkout directory would create a missing personal Space.
	payer := ""
	err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		account, err := readQuotaPayerAccount(ctx, tx, contact.Data.UserID)
		if errors.Is(err, facade4datatug.ErrPersonalAccountUnavailable) {
			return nil // Reported as quota_slot_held; not a fault that stops the sweep.
		}
		payer = account.ID
		return err
	})
	return payer, err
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
