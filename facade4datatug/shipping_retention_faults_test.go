package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"testing"
)

func TestShippingRetainedOpenFailsClosedOnCurrentStorageFailures(t *testing.T) {
	for _, collection := range []string{models4datatug.DetectivePinnedQuerySnapshotsCollection, models4datatug.DetectiveQueryAcceptancesCollection, models4datatug.DetectiveReceiptsCollection, "shippingSources", "shippingPublications", "shippingRevisions", models4datatug.ShippingBlobCollection} {
		t.Run(collection, func(t *testing.T) {
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			first, err := s.RunSavedQuery(context.Background(), "actor", request)
			assetAssert.NoError(t, err)
			seen := 0
			s.project.db = shippingReadFaultDB{DB: s.project.db, collection: collection, nth: 1, seen: &seen}
			_, err = s.ReadShippingExecution(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
			assetAssert.Error(t, err)
			if seen == 0 {
				t.Fatal("expected current authority/proof storage was not read")
			}
		})
	}
}

func TestShippingRetainedSnapshotCorruptionNeverSubstitutesCurrentData(t *testing.T) {
	for _, mode := range []string{"payload", "expired", "actor", "definition", "acceptance", "receipt", "result", "inputs"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			first, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.NoError(t, err)
			err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, first.Result.Execution.ExecutionID)
				if e != nil {
					return e
				}
				var snapshot models4datatug.DetectiveQuerySnapshot
				if e = strictAssetDecode(doc.Payload, &snapshot); e != nil {
					return e
				}
				switch mode {
				case "payload":
					doc.Payload = []byte(`{`)
				case "expired":
					snapshot.ExpiresAt = s.now()
				case "inputs":
					value := apicontract.NewIntegerValue("11062")
					snapshot.Inputs["order_id"] = detective.InputValue{Scalar: &value}
				case "actor":
					snapshot.Pinned.Manifest.ActorID = "other"
				case "definition":
					snapshot.Pinned.SavedQuery = []byte(`{}`)
				case "acceptance":
					ar, _ := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
					return tx.Delete(ctx, ar.Key())
				case "receipt":
					rr, _ := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
					return tx.Delete(ctx, rr.Key())
				case "result":
					snapshot.Result = []byte(`{}`)
					snapshot.Fingerprint = shippingHash(snapshot.Result)
				}
				if mode != "payload" {
					doc.Payload, e = detectiveJSON(snapshot)
					if e != nil {
						return e
					}
				}
				return tx.Set(ctx, r)
			})
			assetAssert.NoError(t, err)
			_, err = s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
			assetAssert.Error(t, err)
		})
	}
}

func TestShippingAttachmentWriteRejectsInvalidSequenceBeforeAnyWrite(t *testing.T) {
	for _, seq := range []uint64{1, ^uint64(0)} {
		staged := &shippingIncidentAttachment{projection: incidents.Incident{LastSeq: seq}, event: incidents.Event{Seq: 2}}
		assetAssert.ErrorIs(t, staged.write(context.Background(), nil), ErrDetectiveSnapshot)
	}
}

func TestShippingCheckColdOpenRequiresExactOriginalRunAndDefinitionIdentity(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	ctx := context.Background()
	check := shippingSaveTestCheck(t, s, a, "cold-receipt-check", "shipping/receipt")
	produced, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "cold-check-produced", Evidence: request.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: check.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: request.Inputs["order_id"].Scalar}}}})
	assetAssert.NoError(t, err)
	ref, err := shippingCheckRunRef(a.ProjectID, *produced.Run)
	assetAssert.NoError(t, err)
	for _, mutate := range []func(*incidents.CheckRunRef){
		func(r *incidents.CheckRunRef) { r.CheckID = "another-check" },
		func(r *incidents.CheckRunRef) { r.CheckVersion++ },
		func(r *incidents.CheckRunRef) { r.Environment = "other" },
		func(r *incidents.CheckRunRef) { r.ProjectID = "other" },
		func(r *incidents.CheckRunRef) { r.RunID = "missing-run" },
		func(r *incidents.CheckRunRef) { r.StoreID = "github" },
	} {
		changed := ref
		mutate(&changed)
		_, err = s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", changed)
		assetAssert.Error(t, err)
	}
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, ref.RunID+"-node-1")
		return tx.Delete(ctx, r.Key())
	})
	assetAssert.NoError(t, err)
	_, err = s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.Error(t, err)
}
