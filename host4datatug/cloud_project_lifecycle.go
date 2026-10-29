// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"

	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/contactus/backend/facade4contactus"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

// CloudProjectLifecycle binds delete_project's ports for Space-backed cloud
// projects to Core: invitus revokes the dedicated Space's pending invites
// (facade4invitus.NewSpaceInvites), contactus' remove_space_member removes its
// other members (facade4contactus.RemoveSpaceMember), and Core's delete_space removes the
// emptied Space (facade4spaceus.DeleteSpace). The host passes it to
// SharedProjectService.ConfigureCloudProjectLifecycle.
func CloudProjectLifecycle() facade4datatug.CloudProjectLifecycleOptions {
	return facade4datatug.CloudProjectLifecycleOptions{Invites: facade4invitus.NewSpaceInvites(), Members: cloudProjectSpaceMembers{}, Spaces: cloudProjectSpaceDeleter{}}
}

type cloudProjectSpaceMembers struct{}

var removeContactusSpaceMember = facade4contactus.RemoveSpaceMember

// RemoveSpaceMember removes the member's contact from the Space through
// contactus' remove_space_member, acting as the owner in ctx.
func (cloudProjectSpaceMembers) RemoveSpaceMember(ctx facade.ContextWithUser, spaceID, contactID string) error {
	return removeContactusSpaceMember(ctx, dto4contactus.ContactRequest{SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(spaceID)}, ContactID: contactID})
}

type cloudProjectSpaceDeleter struct{}

var (
	deleteCoreSpace = facade4spaceus.DeleteSpace
	coreSpaceExists = func(ctx context.Context, spaceID string) (bool, error) {
		db, err := facade.GetSneatDB(ctx)
		if err != nil {
			return false, err
		}
		err = db.Get(ctx, record.NewRecordWithData(record.NewKeyWithID("spaces", spaceID), &map[string]any{}))
		if record.IsNotFound(err) {
			return false, nil
		}
		return err == nil, err
	}
)

// DeleteCloudProjectSpace deletes the Space through Core, which refuses
// unless the caller is its owner and only user and no module holds data in it.
// Core answers not_owner for a missing Space too: a Space that is already
// gone, because an earlier call deleted it, is done.
func (cloudProjectSpaceDeleter) DeleteCloudProjectSpace(ctx facade.ContextWithUser, spaceID string) error {
	err := deleteCoreSpace(ctx, dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(spaceID)})
	var refusal *facade4spaceus.DeleteSpaceRefusal
	if errors.As(err, &refusal) && refusal.Code == facade4spaceus.DeleteSpaceCodeNotOwner {
		if exists, readErr := coreSpaceExists(ctx, spaceID); readErr == nil && !exists {
			return nil
		}
	}
	return err
}
