package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"math"
	"sort"
	"time"
)

func hostedLifecycleDeleteKind(kind string) bool {
	return kind == "query" || kind == "board" || kind == "card"
}
func (s *SharedProjectLifecycleStore) supportsHostedDelete(object datatug.ProjectObjectRef) bool {
	p, ok := s.inventory.(*hostedProjectLifecycleInventory)
	return ok && p != nil && p == s.project.hostedLifecycle && p.project == s.project && hostedLifecycleDeleteKind(object.Kind)
}

// Reads the exact owning definition before returning a single-key deletion.
// No folder, child, execution, receipt, or dependency is deleted by this adapter.
func prepareHostedDefinitionDelete(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, object datatug.ProjectObjectRef) (func() error, error) {
	var key *record.Key
	switch object.Kind {
	case "query":
		folder, id, err := splitDetectiveQueryID(object.ID)
		if err != nil {
			return nil, err
		}
		r, q := m.NewSharedProjectQueryRecord(scope.SpaceID, scope.Project, folder, id)
		if err = tx.Get(ctx, r); err != nil {
			return nil, err
		}
		if q.Validate() != nil || q.SpaceID != scope.SpaceID || q.ProjectID != scope.Project || q.FolderPath != folder || q.QueryID != id {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		key = r.Key()
	case "board", "card":
		store, err := assetItemsStore(tx, scope.SpaceID, scope.Project)
		if err != nil {
			return nil, err
		}
		if _, err = loadProjectAsset(ctx, store, object.Kind, object.ID); err != nil {
			return nil, err
		}
		parent, _ := m.NewSharedProjectRecord(scope.SpaceID, scope.Project)
		key = record.NewKeyWithParentAndID(parent.Key(), object.Kind+"s", object.ID)
	default:
		return nil, datatug.ErrProjectLifecycleInvalid
	}
	return func() error { return tx.Delete(ctx, key) }, nil
}

// Tombstones retain only the deleted identity, never object content or an edge
// to a missing graph vertex. They reserve the ID permanently against recreation
// and serialize with every source/target writer through the same generation.
func (state projectLifecycleState) prepareDelete(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, object datatug.ProjectObjectRef, at time.Time) (func() error, error) {
	shard := projectLifecycleShard(object)
	bucket, value, err := state.deleteBucket(object)
	if err != nil {
		return nil, err
	}
	if err := prepareDetectiveDocument(bucket.stored, scope.SpaceID, scope.Project, projectLifecycleCollection, "archive-"+string(shard), bucket.stored.Revision+1, value, at, time.Time{}); err != nil {
		return nil, err
	}
	generation, err := state.prepareGeneration(ctx, tx, scope, at)
	if err != nil {
		return nil, err
	}
	return func() error {
		if err := generation(); err != nil {
			return err
		}
		return tx.Set(ctx, bucket.record)
	}, nil
}

func (state projectLifecycleState) deleteBucket(object datatug.ProjectObjectRef) (projectLifecycleDocument, projectLifecycleBucket, error) {
	shard := projectLifecycleShard(object)
	bucket, ok := state.buckets[shard]
	if !ok || state.deleted[object] || len(state.deleted) >= 10000 || state.generation == math.MaxInt64 || bucket.stored.Revision == math.MaxInt64 {
		return bucket, projectLifecycleBucket{}, datatug.ErrProjectUsageIncomplete
	}
	value := projectLifecycleBucket{Version: 1, Archived: []datatug.ProjectObjectRef{}, History: []projectLifecycleHistoryIndex{}}
	if bucket.record.Exists() && strictAssetDecode(bucket.stored.Payload, &value) != nil {
		return bucket, value, datatug.ErrProjectUsageIncomplete
	}
	// Archive state is removed with the definition, while identity-only history
	// remains immutable and valid beside the permanent deletion reservation.
	archived := make([]datatug.ProjectObjectRef, 0, len(value.Archived))
	for _, current := range value.Archived {
		if current != object {
			archived = append(archived, current)
		}
	}
	value.Archived = archived
	value.Deleted = append(append([]datatug.ProjectObjectRef(nil), value.Deleted...), object)
	sort.Slice(value.Deleted, func(i, j int) bool {
		return value.Deleted[i].Kind < value.Deleted[j].Kind || value.Deleted[i].Kind == value.Deleted[j].Kind && value.Deleted[i].ID < value.Deleted[j].ID
	})
	_, err := boundedJSONValue(value, m.MaxDetectiveRecordBytes, datatug.ErrProjectUsageIncomplete)
	return bucket, value, err
}
func (state projectLifecycleState) canDelete(object datatug.ProjectObjectRef) bool {
	_, _, err := state.deleteBucket(object)
	return err == nil
}

func (s *SharedProjectLifecycleStore) changeHostedDeleteInTransaction(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, request datatug.ProjectLifecycleWrite, state projectLifecycleState, view ProjectLifecycleInventoryView, receiptRecord record.Record, doc *m.DetectiveDocument, digest string) (datatug.ProjectLifecycleAck, error) {
	empty := datatug.ProjectLifecycleAck{}
	remove, err := prepareHostedDefinitionDelete(ctx, tx, scope, request.Change.Object)
	if err != nil {
		return empty, err
	}
	at := s.project.now().UTC()
	if at.IsZero() {
		return empty, datatug.ErrProjectUsageIncomplete
	}
	persist, err := state.prepareDelete(ctx, tx, scope, request.Change.Object, at)
	if err != nil {
		return empty, err
	}
	objects := make([]datatug.ProjectObjectUsage, 0, len(view.Snapshot.Objects))
	for _, object := range view.Snapshot.Objects {
		if object.Ref != request.Change.Object {
			objects = append(objects, object)
		}
	}
	revision, err := lifecycleRevision(objects, state.generation+1)
	if err != nil {
		return empty, err
	}
	ack := datatug.ProjectLifecycleAck{OperationID: request.OperationID, Revision: revision, Change: request.Change}
	receipt := projectLifecycleOperation{Version: 1, Scope: scope, Request: request, Digest: digest, Result: ack, At: at}
	id := lifecycleReceiptID(scope.ActorID, request.OperationID)
	if err = prepareDetectiveDocument(doc, scope.SpaceID, scope.Project, projectLifecycleReceipts, id, 1, receipt, at, time.Time{}); err != nil {
		return empty, err
	}
	// The tombstone, generation, single definition delete and receipt commit or
	// roll back together. All reads, graph validation and encoding precede writes.
	if err = persist(); err != nil {
		return empty, err
	}
	if err = remove(); err != nil {
		return empty, err
	}
	if err = tx.Insert(ctx, receiptRecord); err != nil {
		return empty, err
	}
	return ack, nil
}
