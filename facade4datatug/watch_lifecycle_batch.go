package facade4datatug

import (
	"context"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// Every retained Watch write still reads control and all sixteen archive shards
// in its final transaction. One SDK batch avoids seventeen sequential round
// trips while the shared project fence is contended. No snapshot survives an
// SDK retry, and the same control record is advanced by the final write closure.
func prepareWatchProjectReferenceWrite(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, at time.Time) (func() error, error) {
	if !validHostedLifecycleScope(scope) || at.IsZero() || at.Location() != time.UTC {
		return nil, datatug.ErrProjectLifecycleInvalid
	}
	documents := make(map[string]projectLifecycleDocument, 17)
	rows := make([]record.Record, 0, 17)
	for _, id := range append([]string{"control"}, lifecycleArchiveIDs()...) {
		r, doc := models4datatug.NewDetectiveDocumentRecord(scope.SpaceID, scope.Project, projectLifecycleCollection, id)
		documents[id] = projectLifecycleDocument{r, doc}
		rows = append(rows, r)
	}
	if err := tx.GetMulti(ctx, rows); err != nil {
		return nil, err
	}
	state, err := readProjectLifecycleStateWith(scope, nil, func(id string) (record.Record, *models4datatug.DetectiveDocument, error) {
		loaded := documents[id]
		if err := loaded.record.Error(); err != nil {
			return nil, nil, err
		}
		if loaded.record.Exists() {
			if loaded.stored.Validate(scope.SpaceID, scope.Project, projectLifecycleCollection, id) != nil {
				return nil, nil, ErrDetectiveUnavailable
			}
			if err := hydrateWorkDocument(ctx, tx, loaded.stored); err != nil {
				return nil, nil, err
			}
		}
		return loaded.record, loaded.stored, nil
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return prepareUnprojectedProjectStateWrite(ctx, tx, scope, at, state)
}

func lifecycleArchiveIDs() []string {
	ids := make([]string, 0, 16)
	for _, shard := range []byte("0123456789abcdef") {
		ids = append(ids, "archive-"+string(shard))
	}
	return ids
}
