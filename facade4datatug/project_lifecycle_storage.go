package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"sort"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// These server-private records reuse the existing Space/project-owned Detective
// envelope. There is no new root, client write path, TTL or history purge.
const projectLifecycleCollection = "projectLifecycle"
const projectLifecycleReceipts = "projectLifecycleReceipts"

type projectLifecycleControl struct {
	Version    int                      `json:"version"`
	Generation int64                    `json:"generation"`
	Coverage   *hostedLifecycleCoverage `json:"coverage,omitempty"`
}
type projectLifecycleBucket struct {
	Version  int                            `json:"version"`
	Archived []datatug.ProjectObjectRef     `json:"archived"`
	History  []projectLifecycleHistoryIndex `json:"history"`
	Deleted  []datatug.ProjectObjectRef     `json:"deleted,omitempty"`
}

// Every immutable receipt records one object identity and transition digest.
// Its permanent audit index carries no content/use reference, including after
// deletion. Receipt and index commit atomically and have no purge path here.
type projectLifecycleHistoryIndex struct {
	Object datatug.ProjectObjectRef `json:"object"`
	Digest string                   `json:"digest"`
}
type projectLifecycleDocument struct {
	record record.Record
	stored *models4datatug.DetectiveDocument
}
type projectLifecycleState struct {
	control    projectLifecycleDocument
	generation int64
	buckets    map[byte]projectLifecycleDocument
	archived   map[datatug.ProjectObjectRef]bool
	history    map[datatug.ProjectObjectRef]string
	coverage   *hostedLifecycleCoverage
	deleted    map[datatug.ProjectObjectRef]bool
}

func projectLifecycleHash(value any) string {
	data, _ := json.Marshal(value) // all callers supply bounded JSON-only structs
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func projectLifecycleShard(object datatug.ProjectObjectRef) byte {
	return projectLifecycleHash(object)[0]
}
func validLifecycleDefinition(object datatug.ProjectObjectRef) bool {
	return (datatug.ProjectLifecycleWrite{OperationID: "validate", ExpectedRevision: "validate", Change: datatug.ProjectLifecycleChange{Object: object, Action: "archive"}}).Validate() == nil
}

// A missing control record is read too: its creation must conflict with any
// simultaneous lifecycle/reference transaction. Every participant advances it.
func readProjectLifecycleState(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, shards map[byte]bool) (projectLifecycleState, error) {
	return readProjectLifecycleStateWith(scope, shards, func(id string) (record.Record, *models4datatug.DetectiveDocument, error) {
		return readDetectiveDocument(ctx, tx, scope.SpaceID, scope.Project, projectLifecycleCollection, id)
	})
}

// The reader must resolve each record in the caller's current transaction.
// Both sequential and bounded batch reads use this identical state validation.
func readProjectLifecycleStateWith(scope datatug.ProjectLifecycleScope, shards map[byte]bool, read func(string) (record.Record, *models4datatug.DetectiveDocument, error)) (projectLifecycleState, error) {
	state := projectLifecycleState{buckets: map[byte]projectLifecycleDocument{}, archived: map[datatug.ProjectObjectRef]bool{}, history: map[datatug.ProjectObjectRef]string{}, deleted: map[datatug.ProjectObjectRef]bool{}}
	r, doc, err := read("control")
	if err != nil {
		return state, err
	}
	state.control = projectLifecycleDocument{r, doc}
	if r.Exists() {
		var control projectLifecycleControl
		if strictAssetDecode(doc.Payload, &control) != nil || control.Version != 1 || control.Generation < 1 || control.Generation != doc.Revision {
			return state, datatug.ErrProjectUsageIncomplete
		}
		state.generation = control.Generation
		if control.Coverage != nil && !control.Coverage.valid(scope.SpaceID, scope.Project) {
			return state, datatug.ErrProjectUsageIncomplete
		}
		state.coverage = control.Coverage
	}
	for _, shard := range []byte("0123456789abcdef") {
		if shards != nil && !shards[shard] {
			continue
		}
		r, doc, err = read("archive-" + string(shard))
		if err != nil {
			return state, err
		}
		state.buckets[shard] = projectLifecycleDocument{r, doc}
		if !r.Exists() {
			continue
		}
		var bucket projectLifecycleBucket
		if state.generation == 0 || strictAssetDecode(doc.Payload, &bucket) != nil || bucket.Version != 1 || bucket.History == nil || len(bucket.Archived) > 10000 || len(bucket.History) > 10000 {
			return state, datatug.ErrProjectUsageIncomplete
		}
		for _, history := range bucket.History {
			digest, err := hex.DecodeString(history.Digest)
			if !validLifecycleDefinition(history.Object) || projectLifecycleShard(history.Object) != shard || state.history[history.Object] != "" || len(state.history) >= 10000 || err != nil || len(digest) != 32 {
				return state, datatug.ErrProjectUsageIncomplete
			}
			state.history[history.Object] = history.Digest
		}
		for _, object := range bucket.Archived {
			if !validLifecycleDefinition(object) || projectLifecycleShard(object) != shard || state.archived[object] || state.history[object] == "" || len(state.archived) >= 10000 {
				return state, datatug.ErrProjectUsageIncomplete
			}
			state.archived[object] = true
		}
		for _, object := range bucket.Deleted {
			if !hostedLifecycleDeleteKind(object.Kind) || object.Validate() != nil || projectLifecycleShard(object) != shard || state.deleted[object] || state.archived[object] || len(state.deleted) >= 10000 {
				return state, datatug.ErrProjectUsageIncomplete
			}
			state.deleted[object] = true
		}
	}
	return state, nil
}

// PrepareProjectReferenceWrite is the shared admission boundary for a provider's
// definition/reference writes and execution reservations. The caller must first
// authorize the exact source/targets. It must call the returned closure once,
// after ALL transaction reads, in the SAME transaction as its reference write.
// A successful read alone is never a reservation. Every reference-bearing writer
// must participate before that provider may report complete lifecycle coverage.
// This helper establishes no completeness certificate for an existing project.
func PrepareProjectReferenceWrite(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, source datatug.ProjectObjectRef, targets []datatug.ProjectObjectRef, at time.Time) (func() error, error) {
	if !validHostedLifecycleScope(scope) || source.Validate() != nil || len(targets) > 10000 || at.IsZero() || at.Location() != time.UTC {
		return nil, datatug.ErrProjectLifecycleInvalid
	}
	shards := map[byte]bool{projectLifecycleShard(source): true}
	for _, target := range targets {
		if target.Validate() != nil {
			return nil, datatug.ErrProjectLifecycleInvalid
		}
		shards[projectLifecycleShard(target)] = true
	}
	state, err := readProjectLifecycleState(ctx, tx, scope, shards)
	if err != nil {
		return nil, err
	}
	if state.coverage != nil && source.Kind != "query" && source.Kind != "board" && source.Kind != "card" && source.Kind != "favorite" {
		return prepareUnprojectedProjectWrite(ctx, tx, scope, at)
	}
	if state.archived[source] || state.deleted[source] {
		return nil, datatug.ErrProjectObjectReferenced
	}
	for _, target := range targets {
		if state.archived[target] || state.deleted[target] {
			return nil, datatug.ErrProjectObjectReferenced
		}
	}
	return state.prepareGeneration(ctx, tx, scope, at)
}

func (state projectLifecycleState) prepareGeneration(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, at time.Time) (func() error, error) {
	if state.generation == math.MaxInt64 {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	value := projectLifecycleControl{Version: 1, Generation: state.generation + 1, Coverage: state.coverage}
	if err := prepareDetectiveDocument(state.control.stored, scope.SpaceID, scope.Project, projectLifecycleCollection, "control", value.Generation, value, at, time.Time{}); err != nil {
		return nil, err
	}
	used := false
	return func() error {
		if ctx == nil {
			return datatug.ErrProjectLifecycleInvalid
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if used {
			return datatug.ErrProjectLifecycleConflict
		}
		used = true
		// The point read (including absence) is the concurrency precondition.
		// Coupled source adapters can prepare this same generation before either
		// writes; Set lets both share one atomic fence without a second Insert.
		if err := tx.Set(ctx, state.control.record); err != nil {
			return err
		}
		return ctx.Err()
	}, nil
}

// Unprojected writers participate in serialization but cannot introduce unknown
// dependencies into an archived graph. This conservative fallback is replaced
// by typed source admission before a provider may advertise complete coverage.
// Preparation performs reads only; invoke its closure after all transaction reads.
func prepareUnprojectedProjectWrite(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, at time.Time) (func() error, error) {
	if !validHostedLifecycleScope(scope) || at.IsZero() || at.Location() != time.UTC {
		return nil, datatug.ErrProjectLifecycleInvalid
	}
	state, err := readProjectLifecycleState(ctx, tx, scope, nil)
	if err != nil {
		return nil, err
	}
	return prepareUnprojectedProjectStateWrite(ctx, tx, scope, at, state)
}

func prepareUnprojectedProjectStateWrite(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, at time.Time, state projectLifecycleState) (func() error, error) {
	if len(state.archived) != 0 || len(state.deleted) != 0 {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	if state.coverage != nil {
		copy := *state.coverage
		copy.Verified = false
		state.coverage = &copy
	}
	return state.prepareGeneration(ctx, tx, scope, at)
}

// Only source-owned transitions proved to preserve/remove references may use
// this path (for example credential revocation or private pin redaction). The
// owning command must validate unchanged identities before calling it. It never
// grants permission to introduce a new reference or certify retained coverage.
// Content loss still makes inventory unknown unless independent pins prove it.
func prepareReferencePreservingProjectWrite(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, at time.Time) (func() error, error) {
	if !validHostedLifecycleScope(scope) || at.IsZero() || at.Location() != time.UTC {
		return nil, datatug.ErrProjectLifecycleInvalid
	}
	state, err := readProjectLifecycleState(ctx, tx, scope, map[byte]bool{})
	if err != nil {
		return nil, err
	}
	return state.prepareGeneration(ctx, tx, scope, at)
}

func (state projectLifecycleState) prepareArchive(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, object datatug.ProjectObjectRef, archived bool, historyDigest string, at time.Time) (func() error, error) {
	shard := projectLifecycleShard(object)
	bucket, exists := state.buckets[shard]
	if !exists {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	items := []datatug.ProjectObjectRef{}
	for ref := range state.archived {
		if ref != object && projectLifecycleShard(ref) == shard {
			items = append(items, ref)
		}
	}
	if archived {
		items = append(items, object)
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].Kind < items[j].Kind || items[i].Kind == items[j].Kind && items[i].ID < items[j].ID
	})
	if bucket.stored.Revision == math.MaxInt64 {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	history := []projectLifecycleHistoryIndex{{Object: object, Digest: historyDigest}}
	for ref, digest := range state.history {
		if ref != object && projectLifecycleShard(ref) == shard {
			history = append(history, projectLifecycleHistoryIndex{Object: ref, Digest: digest})
		}
	}
	sort.Slice(history, func(i, j int) bool {
		return history[i].Object.Kind < history[j].Object.Kind || history[i].Object.Kind == history[j].Object.Kind && history[i].Object.ID < history[j].Object.ID
	})
	deleted := []datatug.ProjectObjectRef{}
	for ref := range state.deleted {
		if projectLifecycleShard(ref) == shard {
			deleted = append(deleted, ref)
		}
	}
	sort.Slice(deleted, func(i, j int) bool {
		return deleted[i].Kind < deleted[j].Kind || deleted[i].Kind == deleted[j].Kind && deleted[i].ID < deleted[j].ID
	})
	if err := prepareDetectiveDocument(bucket.stored, scope.SpaceID, scope.Project, projectLifecycleCollection, "archive-"+string(shard), bucket.stored.Revision+1, projectLifecycleBucket{Version: 1, Archived: items, History: history, Deleted: deleted}, at, time.Time{}); err != nil {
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
		if bucket.record.Exists() {
			return tx.Set(ctx, bucket.record)
		}
		return tx.Insert(ctx, bucket.record)
	}, nil
}
