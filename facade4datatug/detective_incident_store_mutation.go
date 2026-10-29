package facade4datatug

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/incidents"
)

// Append delegates all authority, bounded stream reads and Core folding to the
// same transaction-local staging seam used by native criterion admission.
func (s *HostedIncidentStore) Append(ctx context.Context, mutation incidents.Mutation) (incidents.AppendResult, error) {
	scope, err := s.scope(ctx)
	if err != nil {
		return incidents.AppendResult{}, err
	}
	if mutation.Validate() != nil || mutation.Incident.StoreID != s.scopedStoreID(scope) || mutation.Event.Actor.ID != scope.actor {
		return incidents.AppendResult{}, ErrDetectiveUnauthorized
	}
	var stage *hostedIncidentAppendStage
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		item, e := authorizeLegacyWorkMutation(ctx, tx, s.project, scope.actor, scope.space, scope.project, "incident", mutation.Incident.IncidentID, false)
		if e != nil {
			return e
		}
		if item != nil {
			switch mutation.Event.Type {
			case incidents.EventIncidentCreated, incidents.EventIncidentStatus, incidents.EventIncidentOutcome, incidents.EventIncidentReopened, incidents.EventIncidentResolved, incidents.EventIncidentMerged:
				// Shared lifecycle is only writable through Work or the native
				// evidence-checked resolve bridge, never generic Append.
				return ErrDetectiveConflict
			}
		}
		stage, e = s.stageAppend(ctx, tx, scope, mutation)
		if e != nil {
			return e
		}
		return stage.write(ctx, tx)
	})
	if err != nil {
		return incidents.AppendResult{}, err
	}
	return stage.result, nil
}

type stagedIncidentWrite struct {
	record   record.Record
	existing bool
}
type hostedIncidentAppendStage struct {
	result            incidents.AppendResult
	writes            []stagedIncidentWrite
	preparedTx        dal.ReadwriteTransaction
	persistReferences func() error
}

func (a *hostedIncidentAppendStage) write(ctx context.Context, tx dal.ReadwriteTransaction) error {
	if a == nil {
		return ErrDetectiveUnavailable
	}
	if len(a.writes) == 0 {
		return nil
	}
	if a.persistReferences == nil || !sameNativePort(a.preparedTx, tx) {
		return ErrDetectiveUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, w := range a.writes {
		// prepareAppendWrites always uses the owning Append Set contract.
		if err := tx.Set(ctx, w.record); err != nil {
			return err
		}
	}
	return a.persistReferences()
}

// stageAppendPayload owns fresh server payload encoding before the same Core
// Fold and read-before-write staging used by ordinary and historical Append.
// The mutation is server-owned; receipt replay retains its original raw payload.
func (s *HostedIncidentStore) stageAppendPayload(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, mutation *incidents.Mutation, payload any) (*hostedIncidentAppendStage, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	mutation.Event.Payload = raw
	return s.stageAppend(ctx, tx, scope, *mutation)
}

// stageAppend performs no writes, including on replay. It preserves generic
// append's reference/presentation authorization BEFORE immutable receipt replay.
func (s *HostedIncidentStore) stageAppend(txCtx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, mutation incidents.Mutation) (*hostedIncidentAppendStage, error) {
	if mutation.Validate() != nil || mutation.Incident.StoreID != s.scopedStoreID(scope) || mutation.Event.Actor.ID != scope.actor {
		return nil, ErrDetectiveUnauthorized
	}
	digest := s.mutationDigest(scope, "append", mutation.MutationID, mutation)
	stage := new(hostedIncidentAppendStage)
	var result incidents.AppendResult
	var workItem *models4datatug.WorkItem
	err := func() error {
		if err := s.authorize(txCtx, tx, scope, true); err != nil {
			return err
		}
		var workErr error
		workItem, workErr = authorizeLegacyWorkMutation(txCtx, tx, s.project, scope.actor, scope.space, scope.project, "incident", mutation.Incident.IncidentID, mutation.Event.Type == incidents.EventIncidentResolved)
		if workErr != nil {
			return workErr
		}
		if mutation.Event.Type == incidents.EventNoteAdded && len(mutation.Event.Refs) > 0 && s.service != nil {
			if err := s.service.authorizeIncidentRefs(txCtx, tx, scope.actor, scope.space, scope.project, scope.environment, mutation.Event.Refs); err != nil {
				return err
			}
		}
		if mutation.Event.Type == incidents.EventNoteAdded {
			var note incidents.NoteAddedPayload
			// mutation.Validate above already strictly validates this immutable
			// Core NoteAddedPayload; this decode only extracts presentation.
			_ = json.Unmarshal(mutation.Event.Payload, &note)
			if note.Presentation != nil {
				if s.service == nil {
					return ErrDetectiveUnauthorized
				}
				if err := s.service.authorizeIncidentPresentation(txCtx, tx, scope.actor, scope.space, scope.project, scope.environment, note.Presentation); err != nil {
					return err
				}
			}
		}
		if prior, found, err := s.readReceipt(txCtx, tx, scope, mutation.MutationID); err != nil {
			return err
		} else if found {
			if err := s.verifyReceipt(scope, prior, "append", mutation.MutationID, digest); err != nil {
				return err
			}
			if prior.IncidentID != mutation.Incident.IncidentID {
				return incidents.ErrMutationConflict
			}
			result.Event, err = s.readEvent(txCtx, tx, scope, mutation.Incident, prior.EventSeq)
			if err != nil {
				return err
			}
			result.Projection, err = s.foldThrough(txCtx, tx, scope, mutation.Incident, prior.EventSeq, nil)
			result.Replayed = err == nil
			return err
		}
		current, err := s.readProjection(txCtx, tx, scope, mutation.Incident)
		if err != nil {
			return err
		}
		if current.LastSeq >= hostedIncidentMaxEvents {
			return ErrDetectiveCapacity
		}
		if mutation.ExpectedSeq != nil && *mutation.ExpectedSeq != current.LastSeq {
			return incidents.ErrSequenceConflict
		}
		events := make([]incidents.Event, 0, current.LastSeq+1)
		for seq := uint64(1); seq <= current.LastSeq; seq++ {
			event, err := s.readEvent(txCtx, tx, scope, mutation.Incident, seq)
			if err != nil {
				return err
			}
			events = append(events, event)
		}
		at := s.now().UTC()
		if at.IsZero() {
			return ErrDetectiveUnavailable
		}
		if at.Before(events[len(events)-1].VisibleAt) {
			at = events[len(events)-1].VisibleAt
		}
		event := incidents.Event{ID: mutation.MutationID, Seq: current.LastSeq + 1, At: mutation.Event.At.UTC(), VisibleAt: at, Incident: mutation.Incident, Actor: mutation.Event.Actor, Type: mutation.Event.Type, Assertion: mutation.Event.Assertion, Refs: mutation.Event.Refs, Payload: mutation.Event.Payload}
		projection, err := incidents.Fold(append(events, event), nil)
		if err != nil {
			return err
		}
		stage.writes, err = s.prepareAppendWrites(txCtx, tx, scope, event, projection, digest)
		if err != nil {
			return err
		}
		// Read-only staging is useful for replay verification, but a fresh write
		// must bind admission to the exact transaction later passed to write.
		if rw, ok := tx.(dal.ReadwriteTransaction); ok && !sharedProjectPortAbsent(rw) {
			stage.persistReferences, err = prepareUnprojectedProjectWrite(txCtx, rw, datatug.ProjectLifecycleScope{ActorID: scope.actor, Storage: models4datatug.FirestoreStoreID, SpaceID: scope.space, Project: scope.project}, at)
			if err != nil {
				return err
			}
			stage.preparedTx = rw
		}
		result = incidents.AppendResult{Event: event, Projection: projection}
		return nil
	}()
	if err != nil {
		return nil, err
	}
	if workItem != nil {
		result.Projection.WorkItemID = workItem.ID
	}
	stage.result = result
	return stage, nil
}
func (s *HostedIncidentStore) prepareAppendWrites(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, event incidents.Event, projection incidents.Incident, digest string) ([]stagedIncidentWrite, error) {
	// Bound the document revision before conversion or any staged provider read.
	if event.Seq > math.MaxInt64 {
		return nil, ErrDetectiveCapacity
	}
	receipt := hostedIncidentMutationReceipt{Kind: "append", MutationID: event.ID, Actor: scope.actor, Digest: digest, IncidentID: event.Incident.IncidentID, EventSeq: event.Seq, At: event.VisibleAt}
	out := []stagedIncidentWrite{}
	for _, item := range []struct {
		collection, id string
		revision       int64
		payload        any
	}{
		{models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(event.Incident.IncidentID, event.Seq), 1, event},
		{models4datatug.DetectiveIncidentRecordsCollection, event.Incident.IncidentID, int64(event.Seq), projection},
		{models4datatug.DetectiveIncidentReceiptsCollection, hostedIncidentReceiptID(event.ID), 1, receipt},
	} {
		r, doc, err := readDetectiveDocument(ctx, tx, scope.space, scope.project, item.collection, item.id)
		if err != nil {
			return nil, err
		}
		if r.Exists() && item.collection != models4datatug.DetectiveIncidentRecordsCollection {
			return nil, incidents.ErrMutationConflict
		}
		// Preserve the owning Append provider write contract: all three staged
		// records use Set after their collision/currentness reads.
		existing := true
		if err := prepareDetectiveDocument(doc, scope.space, scope.project, item.collection, item.id, item.revision, item.payload, event.VisibleAt, time.Time{}); err != nil {
			return nil, err
		}
		out = append(out, stagedIncidentWrite{r, existing})
	}
	return out, nil
}

// Merge is outside the project-scoped hosted Detective admission: importing an
// entire second incident requires a dedicated cross-resource visibility and
// receipt protocol. A caller gets an explicit capability error.
func (*HostedIncidentStore) Merge(context.Context, incidents.MergeMutation) (incidents.MergeResult, error) {
	return incidents.MergeResult{}, ErrDetectiveUnavailable
}
