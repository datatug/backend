package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"math"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"reflect"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestNativeGateOrdinaryMappingCannotAddSecondColumnInSameCollection(t *testing.T) {
	ctx := context.Background()
	s, a, request := nativeSemanticMappingFixture(t)
	current, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.EntityID)
	assetAssert.NoError(t, err)
	for _, field := range current.Entity.Fields {
		if field.ID == request.FieldID {
			field.Mappings = append(field.Mappings, datatug.PhysicalRef{Source: a.SourceID, Collection: "current_routes", Column: "route_id"})
		}
	}
	saved, err := s.SaveProjectEntity(ctx, "actor", a.SpaceID, dto.SaveEntityRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, Environment: "demo", OperationID: "save-existing-other-column", IfMatch: current.Revision}, Entity: current.Entity})
	assetAssert.NoError(t, err)
	request.IfMatch = saved.Revision
	// The ordinary saved mapping is legitimate. Native Add must respect its
	// one-column-per-source/collection invariant instead of replacing it or
	// appending a second mapping that invalidates the canonical field.
	out, err := s.AddNativeSemanticMapping(ctx, "actor", request)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	if !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
		t.Fatal("conflicting same-collection mapping acknowledged")
	}
	after, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.EntityID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, saved.Entity, after.Entity)
	assetAssert.Equal(t, saved.Revision, after.Revision)
}

func TestNativeGatePreflightRefusesCanonicalQueryFromDifferentSource(t *testing.T) {
	q := shippingSQLDefinition("SELECT @order_id AS n")
	q.ID = "probe"
	q.ConnectionID = "another-source"
	raw, err := json.Marshal(q)
	assetAssert.NoError(t, err)
	root := detective.Check{ID: "root", Title: "Root", Version: 1, Steps: []detective.Step{{ID: "probe", Kind: "query", QueryID: "shipping/probe"}}}
	catalog, err := detective.LoadCatalog(context.Background(), "root", "", semanticPreflightCatalog{checks: map[string]detective.Check{"root": root}})
	assetAssert.NoError(t, err)
	out, err := semanticCheckSuggestion(context.Background(), "root", catalog, map[string]models4datatug.DetectiveAcceptedQuery{"shipping/probe": {Revision: models4datatug.SharedProjectQueryRevision(q), JSON: raw}}, nil)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	if !reflect.DeepEqual(out, models4datatug.NativeSemanticCheckSuggestion{}) {
		t.Fatal("different-source query acquired native applicability")
	}
}

func TestNativeGateMissingPhysicalCollectionHasNoCertifiedSchema(t *testing.T) {
	conn := nativeCoverageSQLiteConnection(t, "never", "none")
	collection := models4datatug.NativeSemanticCollection{Name: "missing_collection"}
	err := inspectSemanticCollection(context.Background(), conn, &collection)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	if len(collection.Columns) != 0 {
		t.Fatal("unknown physical table acquired columns")
	}
}

// A damaged typed DAL value can carry a non-finite numeric default even though
// the owning JSON save path cannot produce it. Delegate every real read and
// change only that one persisted query value; never grant a fabricated result.
type nativeGateInvalidNumberDB struct {
	dal.DB
	changed *bool
}

func (db nativeGateInvalidNumberDB) RunReadonlyTransaction(ctx context.Context, w dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return w(ctx, nativeGateInvalidNumberTx{ReadTransaction: tx, changed: db.changed})
	}, options...)
}

type nativeGateInvalidNumberTx struct {
	dal.ReadTransaction
	changed *bool
}

func (tx nativeGateInvalidNumberTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	r, e := tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
	if e != nil {
		return nil, e
	}
	return nativeGateInvalidNumberReader{RecordsReader: r, changed: tx.changed}, nil
}

type nativeGateInvalidNumberReader struct {
	dal.RecordsReader
	changed *bool
}

func (r nativeGateInvalidNumberReader) Next() (record.Record, error) {
	v, e := r.RecordsReader.Next()
	if e != nil {
		return v, e
	}
	if q, ok := v.Data().(*models4datatug.SharedProjectQuery); ok && q.Query.ID == "events" {
		q.Query.Parameters[0].Type = "number"
		q.Query.Parameters[0].DefaultValue = math.NaN()
		q.Revision = models4datatug.SharedProjectQueryRevision(q.Query)
		*r.changed = true
	}
	return v, nil
}
func TestNativeGateApplicableRejectsNonFiniteStoredQueryWithoutPartialCatalogue(t *testing.T) {
	s, _, r := nativeSemanticMappingFixture(t)
	changed := false
	s.project.db = nativeGateInvalidNumberDB{DB: s.project.db, changed: &changed}
	out, e := s.ApplicableNativeSemantic(context.Background(), "actor", r.NativeSemanticSelectionRequest)
	var unsupported *json.UnsupportedValueError
	if !changed || !errors.As(e, &unsupported) || !reflect.DeepEqual(out, models4datatug.NativeSemanticApplicable{}) {
		t.Fatalf("non-finite persisted query did not fail closed: changed=%v error=%v result=%+v", changed, e, out)
	}
}

func TestNativeGateBrowseRejectsUnknownCollectionWithinAuthorizedScope(t *testing.T) {
	s, _, r := nativeSemanticMappingFixture(t)
	out, e := s.BrowseNativeSemantic(context.Background(), "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: r.NativeSemanticScope, SchemaToken: r.Selection.SchemaToken, Collection: "not_a_physical_table"})
	assetAssert.ErrorIs(t, e, ErrDetectiveInvalid)
	if !reflect.DeepEqual(out, models4datatug.NativeSemanticRows{}) {
		t.Fatal("unknown collection exposed rows")
	}
}
