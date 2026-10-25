package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

// This read adapter presents individually valid stored events whose visibility
// order is corrupt, or an already occupied next-event slot. It never writes the
// fixture database, so post-failure checks inspect the original durable state.
type shippingAttachmentBoundaryTx struct {
	dal.ReadTransaction
	t              *testing.T
	mode           string
	incident       incidents.IncidentView
	space, project string
	now            time.Time
}

func (tx shippingAttachmentBoundaryTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == models4datatug.DetectiveIncidentEventsCollection {
		nextID := hostedIncidentEventID(tx.incident.Ref.IncidentID, tx.incident.LastSeq+1)
		if tx.mode == "occupied-next-event" && r.Key().ID == nextID {
			r.SetError(nil)
			body, err := json.Marshal(incidents.NoteAddedPayload{Body: "occupied slot"})
			if err != nil {
				tx.t.Fatal(err)
			}
			*r.Data().(*models4datatug.DetectiveDocument) = models4datatug.DetectiveDocument{Version: 1, SpaceID: tx.space, ProjectID: tx.project, Kind: models4datatug.DetectiveIncidentEventsCollection, ID: nextID, Revision: 1, Payload: body, UpdatedAt: tx.now}
			return nil
		}
	}
	err := tx.ReadTransaction.Get(ctx, r)
	if err != nil {
		return err
	}
	if tx.mode == "nonmonotonic-stream" && r.Key().Collection() == models4datatug.DetectiveIncidentEventsCollection && r.Key().ID == hostedIncidentEventID(tx.incident.Ref.IncidentID, tx.incident.LastSeq) {
		doc := r.Data().(*models4datatug.DetectiveDocument)
		var event incidents.Event
		if err := json.Unmarshal(doc.Payload, &event); err != nil {
			tx.t.Fatal(err)
		}
		firstRecord, firstDoc := models4datatug.NewDetectiveDocumentRecord(tx.space, tx.project, models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(tx.incident.Ref.IncidentID, 1))
		if e := tx.ReadTransaction.Get(ctx, firstRecord); e != nil {
			tx.t.Fatal(e)
		}
		var first incidents.Event
		if e := json.Unmarshal(firstDoc.Payload, &first); e != nil {
			tx.t.Fatal(e)
		}
		event.VisibleAt = first.VisibleAt.Add(-time.Second)
		if err := event.Validate(); err != nil {
			tx.t.Fatalf("fault must remain a valid individual event: %v", err)
		}
		doc.Payload, err = json.Marshal(event)
		if err != nil {
			tx.t.Fatal(err)
		}
	}
	return nil
}

func TestShippingAttachmentRemainingStageBoundaries(t *testing.T) {
	for _, mode := range []string{"nil-manifest", "unavailable-store", "unauthorized-actor", "malformed-incident", "missing-run-binding", "past-visible-time", "invalid-event-time", "nonmonotonic-stream", "occupied-next-event"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			first, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.NoError(t, err)
			if first.Result.Execution == nil {
				t.Fatal("seed lacks retained execution")
			}
			var pending models4datatug.DetectiveQuerySnapshot
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				_, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, first.Result.Execution.ExecutionID)
				if e != nil {
					return e
				}
				return strictAssetDecode(doc.Payload, &pending)
			}))
			before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			var lastVisible time.Time
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				_, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(before.Incident.Ref.IncidentID, before.Incident.LastSeq))
				if e != nil {
					return e
				}
				var event incidents.Event
				if e = json.Unmarshal(doc.Payload, &event); e != nil {
					return e
				}
				lastVisible = event.VisibleAt
				return nil
			}))
			manifest := &pending.Pinned.Manifest
			actor, at := "actor", s.now()
			var runs []detective.CheckRun
			originalStore := s.incidentStore
			switch mode {
			case "nil-manifest":
				manifest = nil
			case "unavailable-store":
				s.incidentStore = nil
			case "unauthorized-actor":
				actor = "foreign"
			case "malformed-incident":
				manifest.IncidentRef = ""
			case "missing-run-binding":
				runs = []detective.CheckRun{{ID: "different-run", Kind: "check", CheckID: "receipt", Environment: request.Environment, ExecutionStatus: "completed", Definition: detective.Check{ID: "receipt", Version: 1}}}
				_, err := shippingCheckRunRef(a.ProjectID, runs[0])
				assetAssert.NoError(t, err)
				pending.Pinned.CheckRun = nil
			case "past-visible-time":
				at = at.Add(-24 * time.Hour)
			case "invalid-event-time":
				at = time.Time{}
			}
			operation := request.OperationID + "-boundary"
			var staged *shippingIncidentAttachment
			err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				selected := shippingAttachmentBoundaryTx{ReadTransaction: tx, t: t, mode: mode, incident: before.Incident, space: a.SpaceID, project: a.ProjectID, now: s.now()}
				var e error
				staged, e = s.stageShippingAttachment(ctx, selected, actor, a.SpaceID, a.ProjectID, request.Environment, operation, manifest, []models4datatug.DetectiveQuerySnapshot{pending}, at, runs...)
				return e
			})
			s.incidentStore = originalStore
			switch mode {
			case "nil-manifest":
				assetAssert.NoError(t, err)
				if staged != nil {
					t.Fatal("nil manifest staged an attachment")
				}
			case "past-visible-time":
				assetAssert.NoError(t, err)
				if staged == nil {
					t.Fatal("valid old execution time did not stage")
				}
				assetAssert.Equal(t, at, staged.event.At)
				if staged.event.VisibleAt.Before(lastVisible) {
					t.Fatal("attachment regressed visible time")
				}
			default:
				assetAssert.Error(t, err)
				if staged != nil {
					t.Fatal("invalid boundary exposed staged attachment")
				}
			}
			after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
			for _, item := range []struct{ collection, id string }{
				{models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(before.Incident.Ref.IncidentID, before.Incident.LastSeq+1)},
				{models4datatug.DetectiveIncidentReceiptsCollection, hostedIncidentReceiptID("evidence-" + detectiveRunID("actor", operation))},
			} {
				r, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, item.collection, item.id)
				_ = s.project.db.Get(ctx, r)
				if r.Exists() {
					t.Fatal("staging modified durable event/receipt state")
				}
			}
		})
	}
}
