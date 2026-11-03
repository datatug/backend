// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/const4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/contactus/backend/dbo4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dal4userus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/extension"
)

// CloudProjectSpaces binds create_cloud_project's Space port to Core's
// facade4spaceus.CreateSpaceTxWorker. RegisterSpace is resumable but not
// atomic, so the worker runs inside DataTug's own create transaction. The
// Space type comes from DataTug's Space registration profile.
func CloudProjectSpaces() cloudProjectSpaces { return cloudProjectSpaces{} }

type cloudProjectSpaces struct{}

var _ facade4datatug.CloudProjectSpacePort = cloudProjectSpaces{}

// CloudProjectSpaceID mirrors the Space id CreateSpaceTxWorker derives from
// (user, requestID); a test pins the two to the same value.
func (cloudProjectSpaces) CloudProjectSpaceID(actorID, commandID string) string {
	sum := sha256.Sum256([]byte(actorID + "\x00" + commandID))
	return "sp" + hex.EncodeToString(sum[:10])
}

var (
	createSpaceTxWorker = facade4spaceus.CreateSpaceTxWorker
	lookupSpaceProfile  = extension.LookupSpaceProfile
)

func (cloudProjectSpaces) PrepareCloudProjectSpace(ctx context.Context, tx dal.ReadwriteTransaction, request facade4datatug.CloudProjectSpaceRequest) (facade4datatug.PreparedCloudProjectSpace, error) {
	var zero facade4datatug.PreparedCloudProjectSpace
	if tx == nil || request.ActorID == "" || currentProjectActorID(ctx) != request.ActorID {
		return zero, facade4datatug.ErrSharedProjectUnauthorized
	}
	profile, ok := lookupSpaceProfile(const4datatug.ExtensionID)
	if !ok {
		return zero, facade4datatug.ErrSharedProjectUnavailable
	}
	user := dbo4userus.NewUserEntry(request.ActorID)
	if err := tx.Get(ctx, user.Record); err != nil {
		if record.IsNotFound(err) {
			return zero, facade4datatug.ErrSharedProjectUnauthorized
		}
		return zero, err
	}
	if err := user.Data.Validate(); err != nil {
		return zero, fmt.Errorf("%w: user record is not valid", facade4datatug.ErrSharedProjectUnavailable)
	}
	// The derived Space id is a command receipt. CreateSpaceTxWorker now checks
	// an existing Space's invite gate before it reports Created=false, so an
	// already-existing Space (whose gate may not match this command's gate)
	// must be refused here, before the worker runs, as the documented conflict.
	existing := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(cloudProjectSpaces{}.CloudProjectSpaceID(request.ActorID, request.CommandID)))
	if err := tx.Get(ctx, existing.Record); err == nil {
		return zero, facade4datatug.ErrSharedProjectConflict
	} else if !record.IsNotFound(err) {
		return zero, err
	}
	params := facade4spaceus.CreateSpaceParams{User: user, Changes: new(record.Changes)}
	err := createSpaceTxWorker(ctx, tx, request.CreatedAt, dto4spaceus.CreateSpaceRequest{Type: profile.SpaceType, Title: request.Title, RequestID: request.CommandID}, &params)
	if err != nil {
		return zero, err
	}
	if !params.Created {
		// The derived Space already exists without this command's receipt.
		return zero, facade4datatug.ErrSharedProjectConflict
	}
	if !slices.Contains(params.Space.Data.Modules, const4datatug.ExtensionID) {
		params.Space.Data.Modules = append(params.Space.Data.Modules, const4datatug.ExtensionID)
	}
	// Gate the Space in its creating transaction, so every invite into it can
	// be accepted only through join_project (see ProjectJoinInviteGate).
	params.Space.Data.InviteGate = ProjectJoinInviteGate
	brief := user.Data.GetUserSpaceInfoByID(params.Space.ID)
	if brief == nil || brief.UserContactID == "" {
		return zero, facade4datatug.ErrSharedProjectUnavailable
	}
	var contact *dbo4contactus.ContactDbo
	for _, queued := range params.RecordsToInsert() {
		key := queued.Key()
		if key.Collection() == dbo4contactus.SpaceContactsCollection && key.ID == brief.UserContactID {
			contact, _ = queued.Data().(*dbo4contactus.ContactDbo)
		}
	}
	if contact == nil {
		return zero, facade4datatug.ErrSharedProjectUnavailable
	}
	owner := contract4linkage.RelationshipEntityRef{
		SpaceID: params.Space.ID,
		ItemRef: coretypes.ItemRef{ExtID: const4contactus.ExtensionID, Collection: dbo4contactus.SpaceContactsCollection, ItemID: brief.UserContactID},
	}
	apply := func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := contact.Validate(); err != nil {
			return fmt.Errorf("owner contact is not valid: %w", err)
		}
		if err := dal.ApplyChanges(ctx, tx, params.Changes); err != nil {
			return fmt.Errorf("failed to apply new Space records: %w", err)
		}
		return dal4userus.TxUpdateUser(ctx, tx, request.CreatedAt, user.Key, params.UserUpdates)
	}
	return facade4datatug.PreparedCloudProjectSpace{SpaceID: string(params.Space.ID), OwnerContact: owner, OwnerGraph: &contact.WithRelatedAndIDs, Apply: apply}, nil
}
