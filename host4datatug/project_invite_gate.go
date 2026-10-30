// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

// gateProjectSpace stamps ProjectJoinInviteGate on a dedicated project's Space
// that does not carry it yet. Spaces created before create_cloud_project
// stamped the gate have none, and invitus gates an invite, and makes its PIN
// long, only from the Space's gate. A Space that holds a project not created
// for it stays as it is, and one gated by another product is refused, because
// join_project could not claim its invites.
func gateProjectSpace(ctx context.Context, db dal.DB, spaceID, projectID string) error {
	return db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(spaceID, projectID)
		if err := tx.Get(ctx, projectRecord); err != nil {
			return err
		}
		if !project.DedicatedSpace {
			return nil
		}
		space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(spaceID))
		if err := tx.Get(ctx, space.Record); err != nil {
			return err
		}
		switch space.Data.InviteGate {
		case ProjectJoinInviteGate:
			return nil
		case "":
			return tx.Update(ctx, space.Key, []update.Update{update.ByFieldName("inviteGate", ProjectJoinInviteGate)})
		default:
			return facade4datatug.ErrSharedProjectConflict
		}
	})
}
