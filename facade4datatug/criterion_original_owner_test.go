package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

func TestCriterionOriginalOwnerRetainedCoordinatesAndInvalidIdentity(t *testing.T) {
	for _, folder := range []string{"~", "nested/evidence"} {
		t.Run(folder, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			bundle, e := loadShippingComponent()
			assetAssert.NoError(t, e)
			saved := false
			for _, q := range bundle.queries {
				if q.ID == "events" {
					q.ID = "owned-events"
					q.FolderPath = folder
					save := sharedQuerySaveRequest(a.ProjectID, "save-owned-event-coordinates")
					save.Query = q
					_, e = s.project.SaveSharedProjectQuery(ctx, "actor", a.SpaceID, save)
					assetAssert.NoError(t, e)
					saved = true
				}
			}
			if !saved {
				t.Fatal("actual event query absent")
			}
			request.QueryID = "owned-events"
			if folder != "~" {
				request.QueryID = folder + "/" + request.QueryID
			}
			request.OperationID = "run-owned-event-coordinates"
			result, e := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.NoError(t, e)
			sidecar := result.Result.RowEvidence
			if sidecar == nil || len(sidecar.Rows) == 0 {
				t.Fatal("actual retained event absent")
			}
			selector := apicontract.RowEvidenceSelector{Execution: sidecar.Execution, RecordsetFingerprint: sidecar.RecordsetFingerprint, Scope: sidecar.Scope, Source: sidecar.Source, RowKeyColumn: sidecar.RowKeyColumn, RowKey: sidecar.Rows[0].RowKey, SlotColumn: "evidence_ref"}
			open := ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector}
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				held, blob, e := s.captureShippingOriginalFence(ctx, tx, "actor", open)
				if e != nil {
					return e
				}
				if held.Snapshot.queryFolder != folder || held.Snapshot.queryLeaf != "owned-events" || held.Query.FolderPath != folder || len(blob) == 0 {
					t.Fatal("admitted owner coordinates changed", held.Snapshot.queryFolder, held.Snapshot.queryLeaf)
				}
				wire, e := json.Marshal(held.Snapshot)
				if e != nil {
					return e
				}
				if bytes.Contains(wire, []byte(`"queryFolder"`)) || bytes.Contains(wire, []byte(`"queryLeaf"`)) {
					t.Fatal("private owner coordinates escaped wire")
				}
				return nil
			}))
			opened, e := s.OpenShippingEvidence(ctx, "actor", open)
			assetAssert.NoError(t, e)
			if opened.OriginalEvidence == nil || opened.OriginalEvidence.Status != "available" {
				t.Fatal("real root/nested original open unavailable")
			}
			// A negative provider representation does not get admitted coordinates.
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				changed := false
				wrapped := criterionResidualReadTx{tx, func(r record.Record) error {
					doc, ok := r.Data().(*models4datatug.DetectiveDocument)
					if !ok || doc.Kind != models4datatug.DetectivePinnedQuerySnapshotsCollection || doc.ID != selector.Execution.ExecutionID {
						return nil
					}
					var snapshot models4datatug.DetectiveQuerySnapshot
					if e := strictAssetDecode(doc.Payload, &snapshot); e != nil {
						return e
					}
					snapshot.QueryID = "../invalid"
					raw, e := json.Marshal(snapshot)
					if e != nil {
						return e
					}
					doc.Payload = raw
					changed = true
					return nil
				}}
				held, blob, e := s.captureShippingOriginalFence(ctx, wrapped, "actor", open)
				if !changed || !errors.Is(e, ErrDetectiveSnapshot) || blob != nil || held.Snapshot.queryFolder != "" || held.Snapshot.queryLeaf != "" {
					t.Fatal("invalid held query acquired coordinates", changed, e)
				}
				return nil
			}))
		})
	}
}

func TestCriterionOriginalOwnerCompletedEvidenceSealing(t *testing.T) {
	ctx := context.Background()
	_, _, request, fence, blob := shippingOriginalFixture(t)
	actual, e := shippingReadOriginalEvidence(ctx, testOriginalLogOpener, fence.Snapshot, blob, request.Selector)
	assetAssert.NoError(t, e)
	if actual == nil || actual.Status != "available" {
		t.Fatal("actual completed evidence unavailable")
	}
	original, e := json.Marshal(actual)
	assetAssert.NoError(t, e)
	sealed, e := sealShippingOriginalEvidence(ctx, actual)
	assetAssert.NoError(t, e)
	wire, e := json.Marshal(sealed)
	assetAssert.NoError(t, e)
	if sealed != actual || !bytes.Equal(wire, original) {
		t.Fatal("completed original wire/pointer changed")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	rejected, e := sealShippingOriginalEvidence(canceled, actual)
	if rejected != nil || e != context.Canceled {
		t.Fatal("completed cancellation exposed payload", e)
	}
	deadline, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	limited, e := sealShippingOriginalEvidence(deadline, actual)
	assetAssert.NoError(t, e)
	if limited.Status != "unavailable" || limited.Reason != "limit" || limited.Records != nil || limited.Log != nil {
		t.Fatal("completion deadline identity changed")
	}
	// This is a negative internal-metadata size boundary, NOT a successful source
	// admission. All records/log bytes come from the real completed read above.
	oversized := *actual
	selection := *actual.Selection
	oversized.Selection = &selection
	selection.Scope.Environment = ""
	base, e := json.Marshal(&oversized)
	assetAssert.NoError(t, e)
	padding := (64 << 10) - len(base)
	if padding < 1 {
		t.Fatal("actual evidence already too large")
	}
	selection.Scope.Environment = strings.Repeat("x", padding)
	atLimit, e := json.Marshal(&oversized)
	assetAssert.NoError(t, e)
	if len(atLimit) != 64<<10 {
		t.Fatal("metadata boundary not exact", len(atLimit))
	}
	bounded, e := sealShippingOriginalEvidence(ctx, &oversized)
	assetAssert.NoError(t, e)
	if bounded != &oversized {
		t.Fatal("exact64KiB boundary rejected")
	}
	selection.Scope.Environment += "x"
	limited, e = sealShippingOriginalEvidence(canceled, &oversized)
	assetAssert.NoError(t, e)
	if limited.Status != "unavailable" || limited.Reason != "limit" || limited.Selection != nil {
		t.Fatal("capacity must precede cancellation and expose no selected payload")
	}
	// The generic completion owner retains real Marshal error precedence and type;
	// it does not inject a serializer or pretend an invalid value is source proof.
	_, e = boundedJSONValueAtCompletion(canceled, make(chan int), 64<<10, errOriginalLimit)
	var marshalError *json.UnsupportedTypeError
	if !errors.As(e, &marshalError) || errors.Is(e, context.Canceled) {
		t.Fatal("Marshal failure replaced by cancellation", e)
	}
}

// A malformed mount descriptor delegates actual reads but reports no adapter
// name. Core's repository constructor accepts it; its transaction reader must
// independently refuse it. This is never used to establish account authority.
type criterionOriginalEmptyAdapterDB struct{ dal.DB }

func (db criterionOriginalEmptyAdapterDB) Adapter() dal.Adapter {
	return dal.NewAdapter("", "negative-mount-description")
}

func TestCriterionOriginalOwnerLateEmptyAdapterCannotCreateReader(t *testing.T) {
	ctx := context.Background()
	s, _, request, _, _ := shippingOriginalFixture(t)
	mount := s.shippingSessions.options.Mounted
	defer func() { s.shippingSessions.options.Mounted = mount }()
	total := 0
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, e := s.captureShippingOriginalFence(ctx, criterionResidualReadTx{tx, func(r record.Record) error {
			if _, ok := r.Data().(*models4datatug.SharedProjectQuery); ok {
				total++
			}
			return nil
		}}, "actor", request)
		return e
	}))
	if total < 2 {
		t.Fatal("fixture omitted independent current query read")
	}
	seen, changed := 0, false
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		wrapped := criterionResidualReadTx{tx, func(r record.Record) error {
			if _, ok := r.Data().(*models4datatug.SharedProjectQuery); !ok {
				return nil
			}
			seen++
			if seen != total {
				return nil
			}
			s.shippingSessions.options.Mounted = hostedSessionTestMount{criterionOriginalEmptyAdapterDB{s.project.db}}
			changed = true
			return nil
		}}
		held, blob, e := s.captureShippingOriginalFence(ctx, wrapped, "actor", request)
		if !changed || e == nil || blob != nil || held.Snapshot.Pinned != nil {
			t.Fatal("empty adapter produced native reader/fence", changed, e)
		}
		return nil
	}))
}
