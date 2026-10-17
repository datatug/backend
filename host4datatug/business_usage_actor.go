// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
)

// BusinessUsageActors binds activity attribution to the verified request
// context preserved by DAL transaction callbacks.
func BusinessUsageActors() businessUsageActors { return businessUsageActors{} }

type businessUsageActors struct{}

func (businessUsageActors) VerifyBusinessActivityActor(ctx context.Context, tx dal.ReadTransaction, actorID string) error {
	if tx == nil || actorID == "" || currentProjectActorID(ctx) != actorID {
		return facade4datatug.ErrQueryActivityUnauthorized
	}
	return nil
}
