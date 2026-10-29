package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type lifecycleReadFaultDB struct{ dal.DB }

func (db lifecycleReadFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, hostedInventoryFaultTx{ReadTransaction: tx, collection: projectLifecycleCollection, get: true})
	}, options...)
}
func TestOrdinaryDefinitionListsRejectFailedArchiveReadWithoutPartialContent(t *testing.T) {
	for _, kind := range []string{"query", "board", "card"} {
		t.Run(kind, func(t *testing.T) {
			f := hostedAuditPaidDetective(t, newHostedLifecycleFixture(t), nil)
			if kind != "query" {
				hostedLifecycleBootstrap(t, f, kind)
			}
			f.services.Project.db = lifecycleReadFaultDB{f.db}
			ctx := context.Background()
			switch kind {
			case "query":
				rows, err := f.services.Project.ListSharedProjectQueries(ctx, "actor", f.scope.SpaceID, f.scope.Project)
				if err == nil || rows != nil {
					t.Fatal("query list ignored failed archive proof", rows, err)
				}
			case "board":
				rows, err := f.services.Detective.ListProjectBoards(ctx, "actor", f.scope.SpaceID, f.scope.Project, "demo")
				if err == nil || rows != nil {
					t.Fatal("board list ignored failed archive proof", rows, err)
				}
			case "card":
				rows, err := f.services.Detective.ListProjectCards(ctx, "actor", f.scope.SpaceID, f.scope.Project, "demo")
				if err == nil || rows != nil {
					t.Fatal("card list ignored failed archive proof", rows, err)
				}
			}
		})
	}
}
func TestDeleteBucketPreservesOtherArchivedIdentitiesInSharedShard(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ref := hostedLifecycleBootstrap(t, f, "query")
	hostedLifecycleWrite(t, f, ref, "archive", "shared-shard-archive")
	state, _ := hostedLifecycleControlAndHistory(t, f)
	shard := projectLifecycleShard(ref)
	other := datatug.ProjectObjectRef{Kind: "card"}
	for i := 0; ; i++ {
		other.ID = fmt.Sprintf("other-%d", i)
		if projectLifecycleShard(other) == shard {
			break
		}
	}
	bucket := state.buckets[shard]
	var value projectLifecycleBucket
	if err := json.Unmarshal(bucket.stored.Payload, &value); err != nil {
		t.Fatal(err)
	}
	value.Archived = append(value.Archived, other)
	value.History = append(value.History, projectLifecycleHistoryIndex{Object: other, Digest: projectLifecycleHash("other audit")})
	bucket.stored.Payload, _ = json.Marshal(value)
	state.buckets[shard] = bucket
	_, next, err := state.deleteBucket(ref)
	if err != nil || len(next.Archived) != 1 || next.Archived[0] != other || len(next.History) != 2 {
		t.Fatal("typed deletion changed another archive/history identity", next, err)
	}
}
