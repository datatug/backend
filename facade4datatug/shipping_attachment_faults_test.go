package facade4datatug

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
)

// These tests exercise staging, not the already covered per-collection write
// rollback. The seed is a real SQL execution with native applied context and an
// actual Incident attachment; staging a new operation must not mutate that seed.
func TestShippingAttachmentRejectsMalformedPendingEvidence(t *testing.T) {
	for _, mode := range []string{"missing-pinned", "manifest", "actor", "space", "project", "environment", "empty-result", "fingerprint", "malformed-result", "invalid-result", "missing-execution", "foreign-execution", "wrong-store", "no-snapshots", "too-many-snapshots", "duplicate-operation", "multiple-runs", "invalid-run", "oversized-document"} {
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
			manifest := pending.Pinned.Manifest
			operation := request.OperationID + "-stage-only"
			snapshots := []models4datatug.DetectiveQuerySnapshot{pending}
			var runs []detective.CheckRun
			switch mode {
			case "oversized-document":
				snapshots[0].Revision = strings.Repeat("x", models4datatug.MaxDetectiveRecordBytes+1)
			case "missing-pinned":
				snapshots[0].Pinned = nil
			case "manifest":
				snapshots[0].Pinned.Manifest.Ref += "-foreign"
			case "actor":
				snapshots[0].ActorID = "foreign"
			case "space":
				snapshots[0].SpaceID = "foreign"
			case "project":
				snapshots[0].ProjectID = "foreign"
			case "environment":
				snapshots[0].Environment = "foreign"
			case "empty-result":
				snapshots[0].Result = nil
			case "fingerprint":
				snapshots[0].Fingerprint = "wrong"
			case "malformed-result":
				snapshots[0].Result = []byte(`{`)
				snapshots[0].Fingerprint = shippingHash(snapshots[0].Result)
			case "invalid-result":
				snapshots[0].Result = []byte(`{}`)
				snapshots[0].Fingerprint = shippingHash(snapshots[0].Result)
			case "missing-execution", "foreign-execution", "wrong-store":
				var result apicontract.Result
				assetAssert.NoError(t, json.Unmarshal(pending.Result, &result))
				switch mode {
				case "missing-execution":
					result.Execution = nil
				case "foreign-execution":
					result.Execution.ProjectID = "foreign"
				case "wrong-store":
					result.Execution.StoreID = "github"
				}
				snapshots[0].Result, err = json.Marshal(result)
				assetAssert.NoError(t, err)
				snapshots[0].Fingerprint = shippingHash(snapshots[0].Result)
			case "no-snapshots":
				snapshots = nil
			case "too-many-snapshots":
				snapshots = make([]models4datatug.DetectiveQuerySnapshot, 101)
			case "duplicate-operation":
				operation = request.OperationID
			case "multiple-runs":
				runs = make([]detective.CheckRun, 2)
			case "invalid-run":
				runs = []detective.CheckRun{{}}
			}
			before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			var staged *shippingIncidentAttachment
			err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				var e error
				staged, e = s.stageShippingAttachment(ctx, tx, "actor", a.SpaceID, a.ProjectID, request.Environment, operation, &manifest, snapshots, s.now(), runs...)
				return e
			})
			assetAssert.Error(t, err)
			if staged != nil {
				t.Fatal("invalid pending evidence exposed staged availability")
			}
			after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
			next, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(before.Incident.Ref.IncidentID, before.Incident.LastSeq+1))
			_ = s.project.db.Get(ctx, next)
			if next.Exists() {
				t.Fatal("rejected staging left an orphan Incident note")
			}

			if mode != "duplicate-operation" {
				r, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentReceiptsCollection, hostedIncidentReceiptID("evidence-"+detectiveRunID("actor", operation)))
				_ = s.project.db.Get(ctx, r)
				if r.Exists() {
					t.Fatal("rejected staging left a success receipt")
				}
			}
		})
	}
}

func TestShippingAttachmentStageReadFailuresDoNotPublish(t *testing.T) {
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
	operation := request.OperationID + "-read-fault"
	stage := func(tx dal.ReadTransaction) (*shippingIncidentAttachment, error) {
		return s.stageShippingAttachment(ctx, tx, "actor", a.SpaceID, a.ProjectID, request.Environment, operation, &pending.Pinned.Manifest, []models4datatug.DetectiveQuerySnapshot{pending}, s.now())
	}
	// A successful control proves every injected read below is reachable with the
	// exact same valid pending execution, principal and native Incident stream.
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(_ context.Context, tx dal.ReadTransaction) error {
		staged, e := stage(tx)
		if e == nil && staged == nil {
			t.Fatal("valid staging returned no attachment")
		}
		return e
	}))
	for _, tc := range []struct {
		name, collection string
		nth              int
	}{
		{"projection", models4datatug.DetectiveIncidentRecordsCollection, 1},
		{"receipt", models4datatug.DetectiveIncidentReceiptsCollection, 1},
		{"stream", models4datatug.DetectiveIncidentEventsCollection, 1},
		{"projection-record", models4datatug.DetectiveIncidentRecordsCollection, 2},
		{"prospective-event", models4datatug.DetectiveIncidentEventsCollection, int(before.Incident.LastSeq) + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := 0
			err := s.project.db.RunReadonlyTransaction(ctx, func(_ context.Context, tx dal.ReadTransaction) error {
				staged, e := stage(shippingReadFaultTx{ReadTransaction: tx, fault: shippingReadFaultDB{collection: tc.collection, nth: tc.nth, seen: &seen}})
				if staged != nil {
					t.Fatal("read failure exposed a staged attachment")
				}
				return e
			})
			assetAssert.Error(t, err)
			assetAssert.Equal(t, tc.nth, seen)
			after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
			next, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(before.Incident.Ref.IncidentID, before.Incident.LastSeq+1))
			_ = s.project.db.Get(ctx, next)
			if next.Exists() {
				t.Fatal("rejected staging left an orphan Incident note")
			}

			r, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentReceiptsCollection, hostedIncidentReceiptID("evidence-"+detectiveRunID("actor", operation)))
			_ = s.project.db.Get(ctx, r)
			if r.Exists() {
				t.Fatal("failed read left attachment success receipt")
			}
		})
	}
}
