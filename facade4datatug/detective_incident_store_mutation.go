package facade4datatug

import (
	"context"
	"encoding/json"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-core/pkg/incidents"
)

// Append folds the entire bounded event stream with Core before committing the
// new event, projection, and immutable mutation receipt in one transaction.
func (s *HostedIncidentStore) Append(ctx context.Context, mutation incidents.Mutation) (incidents.AppendResult, error) {
	var result incidents.AppendResult
	scope, err := s.scope(ctx)
	if err != nil {
		return result, err
	}
	if mutation.Validate() != nil || mutation.Incident.StoreID != s.scopedStoreID(scope) || mutation.Event.Actor.ID != scope.actor {
		return result, ErrDetectiveUnauthorized
	}
	digest := s.mutationDigest(scope, "append", mutation.MutationID, mutation)
	err = s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := s.authorize(txCtx, tx, scope, true); err != nil {
			return err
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
		if err := s.writeEventAndProjection(txCtx, tx, scope, event, projection, at); err != nil {
			return err
		}
		if err := s.writeReceipt(txCtx, tx, scope, hostedIncidentMutationReceipt{Kind: "append", MutationID: mutation.MutationID, Actor: scope.actor, Digest: digest, IncidentID: mutation.Incident.IncidentID, EventSeq: event.Seq, At: at}); err != nil {
			return err
		}
		result = incidents.AppendResult{Event: event, Projection: projection}
		return nil
	})
	return result, err
}

// Merge is outside the project-scoped hosted Detective admission: importing an
// entire second incident requires a dedicated cross-resource visibility and
// receipt protocol. A caller gets an explicit capability error.
func (*HostedIncidentStore) Merge(context.Context, incidents.MergeMutation) (incidents.MergeResult, error) {
	return incidents.MergeResult{}, ErrDetectiveUnavailable
}
