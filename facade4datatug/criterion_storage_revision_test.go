package facade4datatug

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
)

func TestCriterionStorageRevisionRefusesOverflowBeforeProviderRead(t *testing.T) {
	ctx := context.Background()
	s, a, _, draft := criterionFixture(t)
	appended, err := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	store := s.incidentStore.(*HostedIncidentStore)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		projection, e := store.readProjection(ctx, tx, scope, appended.Event.Incident)
		if e != nil {
			return e
		}
		reads := 0
		observed := criterionResidualReadTx{tx, func(record.Record) error { reads++; return errors.New("overflow reached provider") }}
		// Negative private storage-boundary inputs derived from a real admitted
		// event; neither large sequence is claimed to be a valid Core stream.
		for _, seq := range []uint64{math.MaxInt64 + 1, math.MaxUint64} {
			event := *appended.Event
			event.Seq = seq
			writes, e := store.prepareAppendWrites(ctx, observed, scope, event, projection, "negative-overflow")
			if !errors.Is(e, ErrDetectiveCapacity) || writes != nil || reads != 0 {
				t.Fatal("overflow acquired revision/staged writes/provider read", seq, e, reads)
			}
		}
		after, e := store.readProjection(ctx, tx, scope, appended.Event.Incident)
		if e != nil {
			return e
		}
		if after.LastSeq != projection.LastSeq {
			t.Fatal("overflow changed current stream")
		}
		return nil
	}))
}
