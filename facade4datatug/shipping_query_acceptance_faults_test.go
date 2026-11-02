package facade4datatug

import (
	"context"
	"math"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func shippingAssertNoQueryPublication(t *testing.T, s *DetectiveService, request HostedQueryRunRequest, seq uint64) {
	t.Helper()
	ctx := context.Background()
	after, err := s.ProjectIncident(ctx, "actor", request.SpaceID, request.Project, request.Environment, request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, seq, after.Incident.LastSeq)
	for _, collection := range []string{models4datatug.DetectivePinnedQuerySnapshotsCollection, models4datatug.DetectiveQuerySnapshotsCollection} {
		r, _ := models4datatug.NewDetectiveDocumentRecord(request.SpaceID, request.Project, collection, hostedQueryExecutionID("actor", request.OperationID))
		err = s.project.db.Get(ctx, r)
		if err != nil && !record.IsNotFound(err) {
			t.Fatal(err)
		}
		if r.Exists() {
			t.Fatalf("failed operation published snapshot in %s", collection)
		}
	}
	r, _ := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, "actor", request.OperationID)
	err = s.project.db.Get(ctx, r)
	if err != nil && !record.IsNotFound(err) {
		t.Fatal(err)
	}
	if r.Exists() {
		t.Fatal("failed operation published a success receipt")
	}
}

func TestShippingQueryCapacityRefusesBeforeAcceptance(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		var counter shippingPinnedCounter
		r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingEvidenceCapacity", "pinned"), &counter)
		if e != nil {
			return e
		}
		counter.Count = shippingPinnedMax
		return tx.Set(ctx, r)
	}))
	result, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	if result.Result.Execution != nil {
		t.Fatal("full capacity advertised execution")
	}
	accepted, _ := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
	err = s.project.db.Get(ctx, accepted)
	if err != nil && !record.IsNotFound(err) {
		t.Fatal(err)
	}
	if accepted.Exists() {
		t.Fatal("full capacity accepted work it cannot retain")
	}
	shippingAssertNoQueryPublication(t, s, request, before.Incident.LastSeq)
}

func TestShippingQueryReplayRequiresItsCompletedAcceptance(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	accepted, _ := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, accepted.Key()) }))
	replay, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	if len(replay.Result.Recordset.Rows) != 0 {
		t.Fatal("unproven replay exposed retained rows")
	}
	_, _, _, _, err = s.readAuthorizedSnapshot(ctx, "actor", a.SpaceID, a.ProjectID, request.QueryID, request.Environment, *first.Result.Execution)
	assetAssert.Error(t, err)
	after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
}

func TestShippingQueryFinalizationRefusesChangedAcceptedState(t *testing.T) {
	for _, mode := range []string{"manifest", "capacity", "incident-read"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			base := s.project.db
			reads := -1000
			acceptRecord, _ := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
			fault := &shippingFinalizationFaultDB{DB: base, acceptanceKey: acceptRecord.Key()}
			if mode == "incident-read" {
				fault.readFaultCollection = models4datatug.DetectiveIncidentRecordsCollection
				fault.readFaultNth = 2
				fault.reads = &reads
			}
			fault.before = func() {
				if mode == "manifest" {
					assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						r, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
						if e := tx.Get(ctx, r); e != nil {
							return e
						}
						if accepted.Manifest == nil {
							t.Fatal("real acceptance lacks native manifest")
						}
						accepted.Manifest.Ref += "-substituted"
						return tx.Set(ctx, r)
					}))
				}
				if mode == "capacity" {
					assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						var counter shippingPinnedCounter
						r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingEvidenceCapacity", "pinned"), &counter)
						if e != nil {
							return e
						}
						counter.Count = shippingPinnedMax
						return tx.Set(ctx, r)
					}))
				}
			}
			s.project.db = fault
			result, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.Error(t, err)
			if !fault.finalizationSelected || !fault.finalizationEntered {
				t.Fatal("did not enter the actual query finalization transaction")
			}
			if result.Result.Execution != nil {
				t.Fatal("refused finalization exposed available execution")
			}
			if mode == "incident-read" && (!fault.injected || reads != 2) {
				t.Fatalf("did not fail actual attachment-stage read: injected=%t reads=%d", fault.injected, reads)
			}
			s.project.db = base
			shippingAssertNoQueryPublication(t, s, request, before.Incident.LastSeq)
			r, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
			assetAssert.NoError(t, base.Get(ctx, r))
			if accepted.Completed {
				t.Fatal("refused finalization completed acceptance")
			}
		})
	}
}

func TestShippingQueryInvalidRowEvidenceCannotBecomeAvailable(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	q := shippingSQLDefinition("SELECT 1 AS row_key,order_id AS n,w.generation AS source_generation,NULL AS evidence_ref FROM requests CROSS JOIN workspace_state w WHERE order_id=@order_id")
	q.Recordsets[0].Columns = datatug.RecordsetColumnDefs{{Name: "row_key", Type: "boolean"}, {Name: "n", Type: "integer"}, {Name: "source_generation", Type: "string"}, {Name: "evidence_ref", Type: "string"}}
	shippingSaveTestQuery(t, s, a, q)
	denied, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.Error(t, err)
	assetAssert.Equal(t, HostedQueryRunResponse{}, denied)
	shippingAssertNoQueryPublication(t, s, request, before.Incident.LastSeq)
}

func TestShippingUnpinnedQueryHistoryRechecksCurrentSourceAndGrantRevision(t *testing.T) {
	for _, mode := range []string{"current-query-source", "publication-revision"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			request.Evidence = nil
			first, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.NoError(t, err)
			if first.Result.Execution == nil {
				t.Fatal("actual SQL run lacks execution")
			}
			if mode == "current-query-source" {
				q := shippingSQLDefinition("SELECT order_id AS n FROM requests WHERE order_id=@order_id")
				q.ConnectionID = "unapproved-source"
				shippingSaveTestQuery(t, s, a, q)
			} else {
				_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: request.Environment, OperationID: "replace-grant", ExpectedRevision: 1, Enabled: true})
				assetAssert.NoError(t, err)
			}
			denied, revision, fingerprint, _, err := s.readAuthorizedSnapshot(ctx, "actor", a.SpaceID, a.ProjectID, request.QueryID, request.Environment, *first.Result.Execution)
			assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
			assetAssert.Equal(t, apicontract.Result{}, denied)
			if revision != "" || fingerprint != "" {
				t.Fatal("denied history advertised authorized revision/fingerprint")
			}
		})
	}
}

func TestShippingQueryFinalizeRechecksNativeAccountBeforeWriting(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	base := s.project.db
	s.project.db = shippingFaultDB{DB: base, fail: models4datatug.DetectivePinnedQuerySnapshotsCollection}
	_, err = s.RunSavedQuery(ctx, "actor", request)
	assetAssert.Error(t, err)
	s.project.db = base
	r, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
	assetAssert.NoError(t, base.Get(ctx, r))
	if accepted.Completed || accepted.Manifest == nil {
		t.Fatal("expected real pending accepted context")
	}
	original := s.shippingSessions.options.ActiveAccount
	s.shippingSessions.options.ActiveAccount = func(context.Context, string) error { return ErrDetectiveUnauthorized }
	err = s.finalizeSavedQuery(ctx, "actor", request, accepted.RequestDigest, accepted.Generation, HostedQueryRunResponse{}, nil)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	s.shippingSessions.options.ActiveAccount = original
	shippingAssertNoQueryPublication(t, s, request, before.Incident.LastSeq)
	assetAssert.NoError(t, base.Get(ctx, r))
	if accepted.Completed {
		t.Fatal("revoked native account finalized accepted work")
	}
}

func TestShippingUnpinnedHistoryRefusesUnencodableCurrentDefinition(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	request.Evidence = nil
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		result, revision, fingerprint, _, e := s.readAuthorizedSnapshotInTx(ctx, shippingUnencodableQueryTx{tx}, "actor", a.SpaceID, a.ProjectID, request.QueryID, request.Environment, *first.Result.Execution)
		assetAssert.Empty(t, result.Recordset.Rows)
		assetAssert.Equal(t, "", revision)
		assetAssert.Equal(t, "", fingerprint)
		return e
	})
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
}

// Firestore supports non-finite numbers; the in-memory test driver's JSON clone
// cannot persist them. Present that native read value at the existing tx seam.
type shippingUnencodableQueryTx struct{ dal.ReadTransaction }

func (tx shippingUnencodableQueryTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.ReadTransaction.Get(ctx, r); err != nil {
		return err
	}
	if r.Key().Collection() == models4datatug.SharedProjectQueriesCollection {
		q := r.Data().(*models4datatug.SharedProjectQuery)
		q.Query.Parameters[0].Type = "number"
		q.Query.Parameters[0].DefaultValue = math.NaN()
		q.Revision = models4datatug.SharedProjectQueryRevision(q.Query)
	}
	return nil
}
