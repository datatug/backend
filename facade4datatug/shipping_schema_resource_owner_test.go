package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/datatug/backend/models4datatug"
)

func TestShippingSchemaResourceOwnerPreservesMissingAndCorruptResourcePolicies(t *testing.T) {
	ctx := context.Background()
	for _, policy := range []struct {
		name string
		err  error
	}{{"unavailable", ErrDetectiveUnavailable}, {"snapshot", ErrDetectiveSnapshot}, {"original", errOriginalInvalid}} {
		for _, mode := range []string{"missing", "corrupt"} {
			t.Run(policy.name+"-"+mode, func(t *testing.T) {
				files := shippingPackage(t)
				path := shippingFixturePath + "schema.sql"
				if mode == "missing" {
					delete(files, path)
				} else {
					files[path].Data = []byte("not the compiled schema")
				}
				body, err := readShippingSchemaResource(files, policy.err)
				if body != nil || err != policy.err {
					t.Fatalf("invalid resource changed policy or exposed bytes: %v", err)
				}
				conn := nativeCoverageSQLiteConnection(t, "never", "none")
				if err = validateShippingSchemaResource(ctx, conn, files, policy.err); err != policy.err {
					t.Fatalf("invalid resource acquired SQL schema authority: %v", err)
				}
			})
		}
	}
	body, err := readShippingSchemaResource(shippingFixture, ErrDetectiveUnavailable)
	assetAssert.NoError(t, err)
	actual, err := shippingFixture.ReadFile(shippingFixturePath + "schema.sql")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, actual, body)
	assetAssert.Equal(t, shippingSchemaHash, shippingHash(body))
	conn := nativeCoverageSQLiteConnection(t, "never", "none")
	assetAssert.NoError(t, validateShippingSchemaResource(ctx, conn, shippingFixture, ErrDetectiveSnapshot))
}

func TestShippingSchemaResourceOwnerDoesNotReclassifyActualSQLiteFailure(t *testing.T) {
	ctx := context.Background()
	conn := nativeCoverageSQLiteConnection(t, "sqlite_master", "query")
	err := validateShippingSchemaResource(ctx, conn, shippingFixture, ErrDetectiveSnapshot)
	if err == nil || errors.Is(err, ErrDetectiveSnapshot) || errors.Is(err, ErrDetectiveUnavailable) || errors.Is(err, errOriginalInvalid) {
		t.Fatalf("actual SQLite error replaced by resource classification: %v", err)
	}
}

func TestShippingSchemaResourceConsumersRefuseActualDifferentSQLiteSchema(t *testing.T) {
	ctx := context.Background()
	db := openShippingSQLite(":memory:")
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	assetAssert.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, _, request, fence, _ := shippingOriginalFixture(t)
	selected, reason, err := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, "", reason)
	records, lookup, err := readShippingOriginalRecords(ctx, conn, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
	if !errors.Is(err, errOriginalInvalid) || records != nil || !reflect.DeepEqual(lookup, shippingOriginalLookup{}) {
		t.Fatalf("different SQLite schema exposed original records: %v", err)
	}
	recovery, err := readResolveRecoveryConnection(ctx, conn, fence.Snapshot.Pinned.SourcePin.Revision, 11045, false)
	if !errors.Is(err, ErrDetectiveUnavailable) || !reflect.DeepEqual(recovery, resolveRecoveryRow{}) {
		t.Fatalf("actual schema mismatch became a resource failure or recovery proof: %v", err)
	}
	s, a, pair, query := comparisonFixture(t)
	run, err := s.RunSavedQuery(ctx, "actor", pair)
	assetAssert.NoError(t, err)
	r, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", pair.OperationID)
	assetAssert.NoError(t, s.project.db.Get(ctx, r))
	execution := HostedSavedQueryExecution{QueryID: pair.QueryID, Revision: run.QueryRevision, comparison: run.Comparison, shippingManifest: accepted.Manifest}
	err = verifyShippingComparisonRows(ctx, conn, query, execution, run.Result)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
}
