package facade4datatug

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/semantic"
)

func TestNativeSemanticPureBoundaryHelpers(t *testing.T) {
	if _, err := semanticDigest(make(chan int)); err == nil {
		t.Fatal("unencodable digest value accepted")
	}
	if err := semanticResponseCapacity(make(chan int)); err == nil {
		t.Fatal("unencodable response accepted")
	}
	if semanticType("BLOB") != "" || semanticQuote(`a"b`) != `"a""b"` {
		t.Fatal("unsupported type or identifier quoting changed")
	}
	if semanticOwnedCollection(models4datatug.NativeSemanticCollection{Name: "other"}) {
		t.Fatal("unowned collection accepted")
	}
	if semanticOwnedCollection(models4datatug.NativeSemanticCollection{Name: "requests", Columns: []models4datatug.NativeSemanticColumn{{Name: "order_id", Type: "TEXT"}}}) {
		t.Fatal("wrong order type accepted")
	}
	if n, err := semanticInteger("42"); err != nil || n != 42 {
		t.Fatalf("integer rejected: %d %v", n, err)
	}
	if _, err := semanticInteger("not-an-integer"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("invalid integer accepted: %v", err)
	}
	for _, revision := range []string{"", "entity1-short", "entity1-" + strings.Repeat("G", 64), "ENTITY1-" + strings.Repeat("a", 64)} {
		if semanticEntityRevision(revision) {
			t.Fatalf("invalid entity revision accepted: %q", revision)
		}
	}
	if !semanticEntityRevision("entity1-" + strings.Repeat("a", 64)) {
		t.Fatal("valid entity revision rejected")
	}
}

func TestNativeSemanticEntityProjectionFiltersUnadmittedMappings(t *testing.T) {
	read := nativeSemanticRead{
		pin: models4datatug.ShippingSourcePin{SourceID: "source"},
		schema: models4datatug.NativeSemanticSchema{Collections: []models4datatug.NativeSemanticCollection{{
			Name: "requests", Columns: []models4datatug.NativeSemanticColumn{{Name: "request_id", Type: "TEXT"}, {Name: "order_id", Type: "INTEGER"}},
		}}},
		entities: datatug.Entities{nil, {ID: "Request", Fields: datatug.EntityFields{nil, {
			ID: "id", Type: "string", Mappings: datatug.PhysicalRefs{
				{Source: "other", Collection: "requests", Column: "request_id"},
				{Source: "source", Collection: "missing", Column: "request_id"},
				{Source: "source", Collection: "requests", Column: "order_id"},
				{Source: "source", Collection: "requests", Column: "request_id"},
			},
		}}}},
	}
	entities := semanticEntities(read)
	if len(entities) != 1 || len(entities[0].Fields) != 1 || len(entities[0].Fields[0].Mappings) != 1 {
		t.Fatalf("projection admitted invalid mappings: %+v", entities)
	}
}

func TestNativeSemanticSQLiteRejectsInvalidAndCancelledInputs(t *testing.T) {
	pin := models4datatug.ShippingSourcePin{}
	if err := withSemanticSQLite(context.Background(), nil, pin, func(_ *sql.Conn) error { return nil }); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("invalid source revision accepted: %v", err)
	}
	if _, err := inspectSemanticSchema(context.Background(), []byte("not sqlite"), pin); err == nil {
		t.Fatal("invalid physical source inspected")
	}
}

func TestNativeSemanticReadRowsRejectsSchemaAndInputsBeforeIO(t *testing.T) {
	read := nativeSemanticRead{schema: models4datatug.NativeSemanticSchema{Collections: []models4datatug.NativeSemanticCollection{
		{Name: "unowned", Columns: []models4datatug.NativeSemanticColumn{{Name: "order_id", Type: "INTEGER"}}},
		{Name: "requests", Columns: []models4datatug.NativeSemanticColumn{{Name: "order_id", Type: "BLOB"}}},
		{Name: "current_routes", Columns: []models4datatug.NativeSemanticColumn{{Name: "order_id", Type: "INTEGER"}, {Name: "request_id", Type: "TEXT"}}},
	}}}
	scope := models4datatug.NativeSemanticScope{}
	for _, name := range []string{"missing", "unowned", "requests"} {
		if _, err := semanticReadRows(context.Background(), "actor", scope, read, name, "", nil); err == nil {
			t.Fatalf("invalid collection %s reached IO", name)
		}
	}
	read.inputs = map[string]apicontract.TypedValueOrSet{}
	if _, err := semanticReadRows(context.Background(), "actor", scope, read, "current_routes", "", nil); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("missing order input accepted: %v", err)
	}
	read.inputs["order_id"] = apicontract.ScalarValue(apicontract.TypedValue{Type: "integer", Str: "1"})
	bad := apicontract.TypedValue{Type: "integer", Str: "1"}
	if _, err := semanticReadRows(context.Background(), "actor", scope, read, "current_routes", "request_id", &bad); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("mismatched selected type accepted: %v", err)
	}
}

func TestNativeSemanticRelatedFiltersCompositeMissingAndIncompatibleSchema(t *testing.T) {
	read := nativeSemanticRead{
		pin: models4datatug.ShippingSourcePin{SourceID: "source"},
		schema: models4datatug.NativeSemanticSchema{Collections: []models4datatug.NativeSemanticCollection{
			{Name: "requests", PrimaryKey: &models4datatug.NativeSemanticKey{Columns: []string{"request_id"}}, Columns: []models4datatug.NativeSemanticColumn{{Name: "request_id", Type: "TEXT"}, {Name: "order_id", Type: "INTEGER"}}, ForeignKeys: []models4datatug.NativeSemanticForeignKey{
				{Columns: []string{"request_id", "order_id"}, Collection: "current_routes", ReferencedColumns: []string{"request_id", "order_id"}},
				{Columns: []string{"request_id"}, Collection: "missing", ReferencedColumns: []string{"request_id"}},
				{Columns: []string{"request_id"}, Collection: "current_routes", ReferencedColumns: []string{"missing"}},
				{Columns: []string{"order_id"}, Collection: "current_routes", ReferencedColumns: []string{"request_id"}},
				{Columns: []string{"request_id"}, Collection: "current_routes", ReferencedColumns: []string{"request_id"}},
			}},
			{Name: "current_routes", PrimaryKey: &models4datatug.NativeSemanticKey{Columns: []string{"request_id"}}, Columns: []models4datatug.NativeSemanticColumn{{Name: "request_id", Type: "TEXT"}, {Name: "order_id", Type: "INTEGER"}}},
			{Name: "unowned", Columns: []models4datatug.NativeSemanticColumn{{Name: "request_id", Type: "TEXT"}}},
		}},
		entities: datatug.Entities{{ID: "Request", Fields: datatug.EntityFields{{ID: "id", Type: "string", Mappings: datatug.PhysicalRefs{
			{Source: "source", Collection: "requests", Column: "request_id"},
			{Source: "source", Collection: "current_routes", Column: "request_id"},
			{Source: "source", Collection: "unowned", Column: "request_id"},
		}}}}},
	}
	selected := semantic.SemanticValue{Entity: "Request", Field: "id", Source: "source", Collection: "requests", Column: "request_id", Value: apicontract.TypedValue{Type: "string", Str: "request-1"}}
	out := semanticRelated(read, models4datatug.NativeSemanticSelection{}, selected)
	if len(out.Lookups) == 0 || len(out.Unsupported) == 0 {
		t.Fatalf("schema filters were not exercised: %+v", out)
	}
}

func TestNativeSemanticQuerySuggestionMissingAndInvalidBindings(t *testing.T) {
	query := datatug.QueryDefWithFolderPath{FolderPath: "detective", QueryDef: datatug.QueryDef{
		ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "by-request", Title: "By request"}},
		Type:        datatug.QueryTypeSQL,
		Text:        "SELECT 1",
		Parameters:  datatug.Parameters{{ID: "request_id", Type: "string", IsRequired: true, Meta: &datatug.EntityFieldRef{Entity: "Request", Field: "id"}}},
	}}
	suggestion, err := semanticQuerySuggestion(query, nil)
	assetAssert.NoError(t, err)
	if suggestion.Ready || len(suggestion.MissingInputs) == 0 {
		t.Fatalf("missing required input marked ready: %+v", suggestion)
	}
	values := []semantic.SemanticValue{{Entity: "Request", Field: "id", Value: "not-a-typed-value"}}
	if _, err = semanticQuerySuggestion(query, values); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("invalid semantic binding accepted: %v", err)
	}
}

func TestNativeSemanticQueryInventoryPropagatesReaderFailures(t *testing.T) {
	ctx := context.Background()
	s, a, _ := nativeSemanticMappingFixture(t)
	base := s.project.db
	failure := errors.New("query inventory failed")
	for _, db := range []dal.DB{
		sharedQueryReadFaultDB{DB: base, listQueryErr: failure},
		sharedQueryReadFaultDB{DB: base, listNextErr: failure},
		sharedQueryReadFaultDB{DB: base, invalidListType: true},
		sharedQueryReadFaultDB{DB: base, corruptList: true},
	} {
		err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := semanticListQueries(ctx, tx, a.SpaceID, a.ProjectID)
			return err
		})
		if err == nil {
			t.Fatal("query inventory fault was ignored")
		}
	}
}

func TestNativeSemanticSQLiteCancellationCallbackAndIntegerLookup(t *testing.T) {
	ctx := context.Background()
	s, _, request := nativeSemanticMappingFixture(t)
	read, err := s.prepareNativeSemantic(ctx, "actor", request.NativeSemanticScope, request.Selection.SchemaToken)
	assetAssert.NoError(t, err)
	sentinel := errors.New("semantic callback failed")
	if err = withSemanticSQLite(ctx, read.blob, read.pin, func(*sql.Conn) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("callback error lost: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = inspectSemanticSchema(cancelled, read.blob, read.pin); err == nil {
		t.Fatal("cancelled schema inspection succeeded")
	}
	value := apicontract.TypedValue{Type: "integer", Str: read.inputs["order_id"].Scalar.Str}
	rows, err := semanticReadRows(ctx, "actor", request.NativeSemanticScope, read, "requests", "order_id", &value)
	assetAssert.NoError(t, err)
	if len(rows.Rows) != 1 {
		t.Fatalf("integer lookup lost selected order: %+v", rows)
	}
	value.Str = "not-an-integer"
	if _, err = semanticReadRows(ctx, "actor", request.NativeSemanticScope, read, "requests", "order_id", &value); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("invalid integer reached SQLite: %v", err)
	}
}

func TestNativeSemanticScopeTokenAndBindingRefusals(t *testing.T) {
	ctx := context.Background()
	s, a, request := nativeSemanticMappingFixture(t)
	for _, args := range [][5]string{
		{"", a.SpaceID, a.ProjectID, "demo", a.SourceID},
		{"actor", a.SpaceID, a.ProjectID, "bad environment", a.SourceID},
		{"actor", a.SpaceID, a.ProjectID, "demo", "other-source"},
	} {
		if out, err := s.ReadNativeSemanticSchema(ctx, args[0], args[1], args[2], args[3], args[4]); err == nil || out.SchemaToken != "" {
			t.Fatalf("invalid schema scope accepted: %+v %v", out, err)
		}
	}
	short := request.NativeSemanticSelectionRequest
	short.Selection.SchemaToken = "short"
	if out, err := s.ResolveNativeSemantic(ctx, "actor", short); err == nil || out.Column != "" {
		t.Fatalf("short schema token accepted: %+v %v", out, err)
	}
	for _, bindings := range [][]models4datatug.ShippingEvidenceBinding{
		nil,
		append(append([]models4datatug.ShippingEvidenceBinding{}, request.Evidence.Context.Bindings...), request.Evidence.Context.Bindings[0]),
	} {
		candidate := request.NativeSemanticSelectionRequest
		candidate.Evidence.Context.Bindings = bindings
		if out, err := s.ResolveNativeSemantic(ctx, "actor", candidate); err == nil || out.Column != "" {
			t.Fatalf("invalid binding cardinality accepted: %+v %v", out, err)
		}
	}
}
