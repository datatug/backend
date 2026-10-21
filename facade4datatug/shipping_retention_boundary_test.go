package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

type shippingChangingMount struct {
	db    dal.DB
	calls int
}

func (m *shippingChangingMount) ID() string {
	m.calls++
	if m.calls > 2 {
		return "invalid/database"
	}
	return "datatug-sessions"
}
func (m *shippingChangingMount) DB() dal.DB { return m.db }

func TestShippingRetainedManifestRequiresNativeHistoricalAuthority(t *testing.T) {
	for _, mode := range []string{"mount-unavailable", "mount-changed", "nil-reader", "session-read", "revision-read", "incident-store", "incident-reference"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			first, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.NoError(t, err)
			opened, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
			assetAssert.NoError(t, err)
			manifest := opened.Manifest
			if mode == "mount-unavailable" {
				s.shippingSessions.options.Mounted = hostedSessionTestMount{}
			}
			if mode == "mount-changed" {
				s.shippingSessions.options.Mounted = &shippingChangingMount{db: s.project.db}
			}
			if mode == "incident-store" {
				s.incidentStore = nil
			}
			if mode == "incident-reference" {
				manifest.IncidentRef = "not-an-incident"
				_, err = sealShippingManifest(&manifest)
				assetAssert.NoError(t, err)
			}
			err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				reader := tx
				seen := 0
				if mode == "session-read" || mode == "revision-read" {
					collection := sessioncontext.Sessions
					if mode == "revision-read" {
						collection = sessioncontext.Revisions
					}
					reader = shippingReadFaultTx{ReadTransaction: tx, fault: shippingReadFaultDB{collection: collection, nth: 1, seen: &seen}}
				}
				if mode == "nil-reader" {
					reader = nil
				}
				return s.authorizeShippingManifestOpen(ctx, reader, a.SpaceID, a.ProjectID, "demo", manifest)
			})
			assetAssert.Error(t, err)
		})
	}
}

func TestShippingRetainedCapacityAndWriterRefuseMalformedInputs(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		seen := 0
		_, _, e := s.shippingPinnedCapacity(ctx, shippingReadFaultTx{ReadTransaction: tx, fault: shippingReadFaultDB{collection: "shippingEvidenceCapacity", nth: 1, seen: &seen}}, a.SpaceID, a.ProjectID, 1)
		assetAssert.Error(t, e)
		assetAssert.Equal(t, 1, seen)
		return nil
	})
	assetAssert.NoError(t, err)
	for _, snapshot := range []models4datatug.DetectiveQuerySnapshot{{}, {Pinned: &models4datatug.ShippingRetainedExecution{}, ExpiresAt: time.Now()}} {
		assetAssert.ErrorIs(t, s.writeShippingPinnedSnapshot(ctx, nil, nil, nil, a.SpaceID, a.ProjectID, "invalid", snapshot, time.Time{}), ErrDetectiveInvalid)
	}
	_, err = s.ReadShippingExecution(ctx, "", a.SpaceID, a.ProjectID, "demo", apicontract.ExecutionRef{})
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	noSlots := first.Result
	noSlots.RowEvidence = nil
	noSlots.Recordset.Columns = append([]apicontract.Column(nil), first.Result.Recordset.Columns...)
	for i := range noSlots.Recordset.Columns {
		if noSlots.Recordset.Columns[i].Name == "evidence_ref" {
			noSlots.Recordset.Columns[i].Name = "ordinary_nullable_cell"
		}
	}
	assetAssert.NoError(t, attachShippingRowEvidence(&noSlots, a.SpaceID, a.ProjectID, "demo", *first.SourcePin))
	assetAssert.Nil(t, noSlots.RowEvidence)
	result := first.Result
	result.RowEvidence = nil
	result.Recordset.Rows[0] = nil
	assetAssert.Error(t, attachShippingRowEvidence(&result, a.SpaceID, a.ProjectID, "demo", *first.SourcePin))
	assetAssert.Nil(t, result.RowEvidence)
}

func TestShippingRetainedInternalReaderRechecksEnvironment(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, e := s.detectiveExecutionAccess(ctx, tx, "actor", a.SpaceID, a.ProjectID)
		if e != nil {
			return e
		}
		access.Environments = nil
		_, _, e = s.readShippingPinnedSnapshot(ctx, tx, "actor", a.SpaceID, a.ProjectID, request.QueryID, "demo", *first.Result.Execution, access)
		assetAssert.ErrorIs(t, e, ErrDetectiveUnauthorized)
		_, e = s.openShippingPinnedSnapshot(ctx, tx, "actor", a.SpaceID, a.ProjectID, "other", *first.Result.Execution)
		assetAssert.ErrorIs(t, e, ErrDetectiveUnauthorized)
		return nil
	}))
}

func TestShippingIncidentExecutionRefRefusesPinnedStorageFailure(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	execution := incidents.ExecutionRef(*first.Result.Execution)
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		seen := 0
		reader := shippingReadFaultTx{ReadTransaction: tx, fault: shippingReadFaultDB{collection: models4datatug.DetectivePinnedQuerySnapshotsCollection, nth: 1, seen: &seen}}
		assetAssert.Error(t, s.authorizeIncidentRefs(ctx, reader, "actor", a.SpaceID, a.ProjectID, "demo", []incidents.ArtifactRef{{Kind: incidents.RefExecution, Execution: &execution}}))
		assetAssert.Equal(t, 1, seen)
		return nil
	}))
}

func TestShippingRetainedResultStillRequiresActualExecutionEnvelope(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		nr, nd, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, first.Result.Execution.ExecutionID)
		if e != nil {
			return e
		}
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
		if e = tx.Get(ctx, rr); e != nil {
			return e
		}
		var snapshot models4datatug.DetectiveQuerySnapshot
		if e = json.Unmarshal(nd.Payload, &snapshot); e != nil {
			return e
		}
		var result apicontract.Result
		if e = apicontract.DecodeStrict(snapshot.Result, &result); e != nil {
			return e
		}
		result.Execution = nil
		snapshot.Result, e = json.Marshal(result)
		if e != nil {
			return e
		}
		snapshot.Fingerprint = shippingHash(snapshot.Result)
		var response HostedQueryRunResponse
		if e = strictAssetDecode(receipt.Response, &response); e != nil {
			return e
		}
		response.ResultFingerprint = snapshot.Fingerprint
		receipt.Response, e = detectiveJSON(response)
		if e != nil {
			return e
		}
		nd.Payload, e = detectiveJSON(snapshot)
		if e != nil {
			return e
		}
		if e = tx.Set(ctx, nr); e != nil {
			return e
		}
		return tx.Set(ctx, rr)
	}))
	denied, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
	assetAssert.ErrorIs(t, err, ErrDetectiveSnapshot)
	assetAssert.Empty(t, denied.Result.Recordset.Rows)
	assetAssert.Equal(t, "", denied.QueryRevision)
}
