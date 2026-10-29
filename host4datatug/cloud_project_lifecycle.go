// Copyright 2026 Sneat.co
package host4datatug

import (
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

// CloudProjectLifecycle binds delete_project's ports for Space-backed cloud
// projects to Core: invitus revokes the dedicated Space's pending invites
// (facade4invitus.NewSpaceInvites), and Core's delete_space removes the
// emptied Space (facade4spaceus.DeleteSpace). The host passes it to
// SharedProjectService.ConfigureCloudProjectLifecycle.
func CloudProjectLifecycle() facade4datatug.CloudProjectLifecycleOptions {
	return facade4datatug.CloudProjectLifecycleOptions{Invites: facade4invitus.NewSpaceInvites(), Spaces: cloudProjectSpaceDeleter{}}
}

type cloudProjectSpaceDeleter struct{}

var deleteCoreSpace = facade4spaceus.DeleteSpace

// DeleteCloudProjectSpace deletes the Space through Core, which refuses
// unless the caller is its owner and only user and no module holds data in it.
func (cloudProjectSpaceDeleter) DeleteCloudProjectSpace(ctx facade.ContextWithUser, spaceID string) error {
	return deleteCoreSpace(ctx, dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(spaceID)})
}
