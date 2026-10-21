package facade4datatug

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

type shippingIncidentAttachment struct {
	store                         *HostedIncidentStore
	scope                         hostedIncidentScope
	event                         incidents.Event
	projection                    incidents.Incident
	projectionRecord, eventRecord record.Record
	projectionDoc, eventDoc       *models4datatug.DetectiveDocument
	receipt                       hostedIncidentMutationReceipt
}

// stageShippingAttachment performs all current-policy/stream/receipt reads
// before the caller writes retained rows. Refs are derived only from that same
// transaction's validated pending snapshots, never from transport assertions.
func (s *DetectiveService) stageShippingAttachment(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment, operation string, manifest *models4datatug.ShippingAppliedManifest, snapshots []models4datatug.DetectiveQuerySnapshot, at time.Time, runs ...detective.CheckRun) (*shippingIncidentAttachment, error) {
	if manifest == nil {
		return nil, nil
	}
	store, ok := s.incidentStore.(*HostedIncidentStore)
	if !ok {
		return nil, ErrDetectiveUnavailable
	}
	scope := hostedIncidentScope{actor: actor, space: space, project: project, environment: environment}
	if err := store.authorize(ctx, tx, scope, true); err != nil {
		return nil, err
	}
	ref, err := incidents.ParseIncidentRef(manifest.IncidentRef)
	if err != nil {
		return nil, err
	}
	current, err := store.readProjection(ctx, tx, scope, ref)
	if err != nil {
		return nil, err
	}
	if current.LastSeq < 1 || current.LastSeq >= hostedIncidentMaxEvents || len(snapshots) == 0 || len(snapshots) > 100 {
		return nil, ErrDetectiveCapacity
	}
	refs := []incidents.ArtifactRef{}
	for _, snapshot := range snapshots {
		body, err := detectiveJSON(snapshot)
		if err != nil || len(body) > models4datatug.MaxDetectiveRecordBytes {
			return nil, ErrDetectiveCapacity
		}
		if snapshot.Pinned == nil || snapshot.Pinned.Manifest.Ref != manifest.Ref || snapshot.ActorID != actor || snapshot.SpaceID != space || snapshot.ProjectID != project || snapshot.Environment != environment || len(snapshot.Result) == 0 || len(snapshot.Result) > maxHostedSnapshotBytes || shippingHash(snapshot.Result) != snapshot.Fingerprint {
			return nil, ErrDetectiveSnapshot
		}
		var result apicontract.Result
		if apicontract.DecodeStrict(snapshot.Result, &result) != nil || result.Validate() != nil || result.Execution == nil || result.Execution.ProjectID != project || result.Execution.StoreID != models4datatug.FirestoreStoreID {
			return nil, ErrDetectiveSnapshot
		}
		execution := incidents.ExecutionRef(*result.Execution)
		refs = append(refs, incidents.ArtifactRef{Kind: incidents.RefExecution, Execution: &execution})
	}
	if len(runs) > 0 {
		if len(runs) != 1 {
			return nil, ErrDetectiveInvalid
		}
		runRef, e := shippingCheckRunRef(project, runs[0])
		if e != nil {
			return nil, e
		}
		for _, snapshot := range snapshots {
			if snapshot.Pinned.CheckRun == nil || *snapshot.Pinned.CheckRun != runRef {
				return nil, ErrDetectiveSnapshot
			}
		}
		refs = append(refs, incidents.ArtifactRef{Kind: incidents.RefCheckRun, CheckRun: &runRef})
	}
	mutationID := "evidence-" + detectiveRunID(actor, operation)
	if _, found, err := store.readReceipt(ctx, tx, scope, mutationID); err != nil {
		return nil, err
	} else if found {
		return nil, ErrDetectiveConflict
	}
	events := make([]incidents.Event, 0, current.LastSeq+1)
	for seq := uint64(1); seq <= current.LastSeq; seq++ {
		event, err := store.readEvent(ctx, tx, scope, ref, seq)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	visible := at
	if visible.Before(events[len(events)-1].VisibleAt) {
		visible = events[len(events)-1].VisibleAt
	}
	body, _ := json.Marshal(incidents.NoteAddedPayload{Body: "Attached retained execution evidence."})
	draft := incidents.EventDraft{At: at, Actor: incidents.Actor{Kind: incidents.ActorHuman, ID: actor, Via: incidents.ActorViaWeb}, Type: incidents.EventNoteAdded, Assertion: incidents.Assertion{Kind: incidents.AssertionObservation}, Refs: refs, Payload: body}
	mutation := incidents.Mutation{MutationID: mutationID, Incident: ref, Event: draft}
	if mutation.Validate() != nil {
		return nil, ErrDetectiveInvalid
	}
	event := incidents.Event{ID: mutationID, Seq: current.LastSeq + 1, At: at, VisibleAt: visible, Incident: ref, Actor: draft.Actor, Type: draft.Type, Assertion: draft.Assertion, Refs: refs, Payload: body}
	projection, err := incidents.Fold(append(events, event), nil)
	if err != nil {
		return nil, err
	}
	p, pd, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID)
	if err != nil {
		return nil, err
	}
	e, ed, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(ref.IncidentID, event.Seq))
	if err != nil {
		return nil, err
	}
	if e.Exists() {
		return nil, ErrDetectiveConflict
	}
	receipt := hostedIncidentMutationReceipt{Kind: "append", MutationID: mutationID, Actor: actor, Digest: store.mutationDigest(scope, "append", mutationID, mutation), IncidentID: ref.IncidentID, EventSeq: event.Seq, At: visible}
	return &shippingIncidentAttachment{store: store, scope: scope, event: event, projection: projection, projectionRecord: p, eventRecord: e, projectionDoc: pd, eventDoc: ed, receipt: receipt}, nil
}
func (a *shippingIncidentAttachment) write(ctx context.Context, tx dal.ReadwriteTransaction) error {
	if a == nil {
		return nil
	}
	if a.projection.LastSeq > math.MaxInt64 || a.projection.LastSeq != a.event.Seq {
		return ErrDetectiveSnapshot
	}
	if err := writeDetectiveDocument(ctx, tx, a.eventRecord, a.eventDoc, a.scope.space, a.scope.project, models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(a.event.Incident.IncidentID, a.event.Seq), 1, a.event, a.event.VisibleAt); err != nil {
		return err
	}
	if err := writeDetectiveDocument(ctx, tx, a.projectionRecord, a.projectionDoc, a.scope.space, a.scope.project, models4datatug.DetectiveIncidentRecordsCollection, a.projection.Ref.IncidentID, int64(a.projection.LastSeq), a.projection, a.event.VisibleAt); err != nil {
		return err
	}
	return a.store.writeReceipt(ctx, tx, a.scope, a.receipt)
}
