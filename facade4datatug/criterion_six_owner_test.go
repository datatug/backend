package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestCriterionSixOwnerDocumentPreparationPreservesWireAndFailureContract(t *testing.T) {
	at := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	payload := map[string]string{"actual": "detached"}
	var doc models4datatug.DetectiveDocument
	e := prepareDetectiveDocument(&doc, "space", "project", models4datatug.DetectiveIncidentRecordsCollection, "incident", 3, payload, at, time.Time{})
	assetAssert.NoError(t, e)
	expected := models4datatug.DetectiveDocument{Version: 1, SpaceID: "space", ProjectID: "project", Kind: models4datatug.DetectiveIncidentRecordsCollection, ID: "incident", Revision: 3, Payload: []byte(`{"actual":"detached"}`), UpdatedAt: at}
	if !reflect.DeepEqual(doc, expected) {
		t.Fatal("prepared document wire changed", doc)
	}
	payload["actual"] = "changed"
	if string(doc.Payload) != `{"actual":"detached"}` {
		t.Fatal("prepared payload aliases caller map")
	}
	for _, tc := range []struct {
		name       string
		revision   int64
		at, expiry time.Time
		payload    any
	}{
		{"revision", 0, at, time.Time{}, payload},
		{"zero-time", 1, time.Time{}, time.Time{}, payload},
		{"non-utc", 1, at.In(time.FixedZone("other", 3600)), time.Time{}, payload},
		{"unexpected-expiry", 1, at, at.Add(time.Hour), payload},
		{"unencodable", 1, at, time.Time{}, make(chan int)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := doc
			e := prepareDetectiveDocument(&doc, "space", "project", models4datatug.DetectiveIncidentRecordsCollection, "incident", tc.revision, tc.payload, tc.at, tc.expiry)
			if !errors.Is(e, ErrDetectiveInvalid) {
				t.Fatal("invalid document prepared", e)
			}
			if tc.name == "unencodable" && !reflect.DeepEqual(before, doc) {
				t.Fatal("encoding failure changed existing document")
			}
		})
	}
	expiry := at.Add(time.Hour)
	assetAssert.NoError(t, prepareDetectiveDocument(&doc, "space", "project", models4datatug.DetectiveQuerySnapshotsCollection, "execution", 1, payload, at, expiry))
	if doc.ExpiresAt != expiry || doc.Validate("space", "project", models4datatug.DetectiveQuerySnapshotsCollection, "execution") != nil {
		t.Fatal("snapshot expiry contract lost")
	}
}

func TestResolveSixOwnerActualRecoveryFactsCancellationReturnsZeroProof(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	var capture resolveCapture
	var before, after []byte
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		capture, before, after, e = s.captureResolve(ctx, tx, scope, request)
		return e
	}))
	// Both rows come from the actual admitted N-1/N source bytes. No row, run,
	// receipt or source association is manufactured for the pure proof boundary.
	const selectedOrder int64 = 11045
	prior, e := readResolveRecovery(ctx, before, capture.Predecessor, selectedOrder, false)
	assetAssert.NoError(t, e)
	current, e := readResolveRecovery(ctx, after, capture.Recovery.Receipt.Revision, selectedOrder, true)
	assetAssert.NoError(t, e)
	expected, e := prepareResolveProof(ctx, capture, before, after, request)
	assetAssert.NoError(t, e)
	actual, e := resolveProofFromRecovery(ctx, capture, prior, current, request, selectedOrder)
	assetAssert.NoError(t, e)
	// Compare actual normal JSON as well as values, preserving all public proof
	// fields and the source-owned observation/recovery reference order.
	expectedJSON, e := json.Marshal(expected)
	assetAssert.NoError(t, e)
	actualJSON, e := json.Marshal(actual)
	assetAssert.NoError(t, e)
	if !reflect.DeepEqual(actual, expected) || string(actualJSON) != string(expectedJSON) {
		t.Fatal("proof changed across recovery owner")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	rejected, e := resolveProofFromRecovery(canceled, capture, prior, current, request, selectedOrder)
	if !errors.Is(e, context.Canceled) || !reflect.DeepEqual(rejected, incidents.ResolutionProof{}) {
		t.Fatal("canceled construction exposed proof", e)
	}
	untouched, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.IncidentRef)
	assetAssert.NoError(t, e)
	if untouched.Incident.Resolution != nil || untouched.Incident.LastSeq != *request.ExpectedSeq {
		t.Fatal("read-only proof construction wrote incident")
	}
}
