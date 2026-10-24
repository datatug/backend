//go:build integration

package facade4datatug

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-cli/pkg/watch"
)

func TestWatchTelegramIssuerFirestoreConcurrentReservation(t *testing.T) {
	s, ctx, _, _, _, scope := watchQueueFixture(t)
	botID := strconv.FormatInt(time.Now().UnixNano(), 10)
	key := record.NewKeyWithParentAndID(record.NewKeyWithID("datatugWatchControl", "telegram"), "botIssuers", watchHash(botID))
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.db.RunReadwriteTransaction(cleanup, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, key) }); err != nil {
			t.Error(err)
		}
	})
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, owner := range []string{"alice", "bob"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				row, err := s.telegramIssuer(ctx, tx, scope, botID, owner, true)
				if err != nil {
					return err
				}
				if row != nil {
					return tx.Insert(ctx, row)
				}
				return nil
			})
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	accepted, denied := 0, 0
	for err := range results {
		switch {
		case err == nil:
			accepted++
		case errors.Is(err, watch.ErrForbidden):
			denied++
		default:
			t.Fatal(err)
		}
	}
	if accepted != 1 || denied != 1 {
		t.Fatalf("simultaneous issuer reservation accepted=%d denied=%d", accepted, denied)
	}
	var issuer watchTelegramIssuer
	if err := s.db.Get(ctx, record.NewRecordWithData(key, &issuer)); err != nil {
		t.Fatal(err)
	}
	otherScope := scope
	otherScope.Environment = "another-environment"
	if err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := s.telegramIssuer(ctx, tx, otherScope, botID, issuer.OwnerID, false)
		return err
	}); !errors.Is(err, watch.ErrForbidden) {
		t.Fatalf("same issuer reused bot in another scope: %v", err)
	}
	if err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		row, err := s.telegramIssuer(ctx, tx, scope, botID, issuer.OwnerID, true)
		if row != nil {
			t.Error("idempotent reservation attempted to replace authority")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
