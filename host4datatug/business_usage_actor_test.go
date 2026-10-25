// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestBusinessUsageActorUsesVerifiedContextThroughTransaction(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	actor := BusinessUsageActors()
	ctx := facade.NewContextWithUserID(context.Background(), "verified-actor")
	err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if err := actor.VerifyBusinessActivityActor(txCtx, tx, "verified-actor"); err != nil {
			t.Fatalf("verified transaction actor rejected: %v", err)
		}
		if err := actor.VerifyBusinessActivityActor(txCtx, tx, "request-body-actor"); !errors.Is(err, facade4datatug.ErrQueryActivityUnauthorized) {
			t.Fatalf("foreign actor admitted: %v", err)
		}
		if err := actor.VerifyBusinessActivityActor(context.Background(), tx, "verified-actor"); !errors.Is(err, facade4datatug.ErrQueryActivityUnauthorized) {
			t.Fatalf("missing verified context admitted: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
