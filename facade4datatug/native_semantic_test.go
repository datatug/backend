package facade4datatug

import (
	"context"
	"github.com/datatug/backend/models4datatug"
	"testing"
)

func TestNativeSemanticActualSchemaAndOrderBrowse(t *testing.T) {
	ctx := context.Background()
	s, a, run, _, _ := shippingEvidenceFixtureWithCase(t, false)
	schema, err := s.ReadNativeSemanticSchema(ctx, "actor", a.SpaceID, a.ProjectID, "demo", a.SourceID)
	assetAssert.NoError(t, err)
	view, ok := semanticCollection(schema, "current_routes")
	if !ok || view.Kind != "view" || view.PrimaryKey != nil {
		t.Fatalf("invented/missing view identity: %+v", view)
	}
	scope := models4datatug.NativeSemanticScope{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", SourceID: a.SourceID, Evidence: *run.Evidence}
	for _, name := range []string{"requests", "current_routes"} {
		result, e := s.BrowseNativeSemantic(ctx, "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: scope, SchemaToken: schema.SchemaToken, Collection: name})
		assetAssert.NoError(t, e)
		if len(result.Rows) != 1 {
			t.Fatalf("%s: %+v", name, result)
		}
		c, _ := semanticCollection(schema, name)
		_, requestIndex := semanticColumn(c, "request_id")
		if requestIndex < 0 || result.Rows[0].Cells[requestIndex].Str != "request-11045" {
			t.Fatalf("wrong request: %+v", result)
		}
		_, orderIndex := semanticColumn(c, "order_id")
		if result.Rows[0].Cells[orderIndex].Str != "11045" {
			t.Fatal("escaped actual selected order")
		}
		if name == "current_routes" {
			_, partner := semanticColumn(c, "partner_id")
			if partner < 0 || result.Rows[0].Cells[partner].Type != "null" {
				t.Fatal("invented partner")
			}
		}
	}
	stale := models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: scope, SchemaToken: schema.SchemaToken, Collection: "requests"}
	stale.SchemaToken = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	result, err := s.BrowseNativeSemantic(ctx, "actor", stale)
	if err == nil || result.Rows != nil {
		t.Fatal("stale token exposed rows")
	}
}

func TestNativeSemanticMissingMappingCanonicalReloadAndFreshOrder(t *testing.T) {
	ctx := context.Background()
	s, a, run, core, principal := shippingEvidenceFixtureWithCase(t, false)
	_, err := s.InstallShippingComponent(ctx, "actor", componentRequest(a))
	assetAssert.NoError(t, err)
	schema, err := s.ReadNativeSemanticSchema(ctx, "actor", a.SpaceID, a.ProjectID, "demo", a.SourceID)
	assetAssert.NoError(t, err)
	scope := models4datatug.NativeSemanticScope{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", SourceID: a.SourceID, Evidence: *run.Evidence}
	selectRow := func(scope models4datatug.NativeSemanticScope, name string) models4datatug.NativeSemanticSelectionRequest {
		rows, e := s.BrowseNativeSemantic(ctx, "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: scope, SchemaToken: schema.SchemaToken, Collection: name})
		assetAssert.NoError(t, e)
		if len(rows.Rows) != 1 {
			t.Fatalf("expected one actual row %+v", rows)
		}
		return models4datatug.NativeSemanticSelectionRequest{NativeSemanticScope: scope, Selection: models4datatug.NativeSemanticSelection{SchemaToken: schema.SchemaToken, Collection: name, RowToken: rows.Rows[0].RowToken, Column: "request_id"}}
	}
	selected := selectRow(scope, "requests")
	resolved, err := s.ResolveNativeSemantic(ctx, "actor", selected)
	assetAssert.NoError(t, err)
	if resolved.Entity != "ShippingRequest" || resolved.Field != "id" || resolved.Provenance != "declared" {
		t.Fatalf("wrong initial resolution %+v", resolved)
	}
	suggestions, suggestionErr := s.ApplicableNativeSemantic(ctx, "actor", selected)
	assetAssert.NoError(t, suggestionErr)
	if len(suggestions.Queries) < 8 || len(suggestions.Checks) < 1 {
		t.Fatal("missing admitted suggestions")
	}
	ready := 0
	for _, q := range suggestions.Queries {
		if q.Ready {
			ready++
		}
		if q.Revision == "" {
			t.Fatal("query revision absent")
		}
	}
	if ready < 8 {
		t.Fatal("typed actual order not applicable")
	}
	for _, c := range suggestions.Checks {
		if c.DefinitionDigest == "" || c.Revision == "" || c.Preflight.State == "" || c.Ready != (c.Preflight.State == "input-bindable") {
			t.Fatal("missing actual binding-only Check proof")
		}
	}
	related, err := s.RelatedNativeSemantic(ctx, "actor", selected)
	assetAssert.NoError(t, err)
	if len(related.Lookups) != 0 {
		t.Fatalf("initial hidden mapping %+v", related)
	}
	viewSelection := selectRow(scope, "current_routes")
	unresolved, err := s.ResolveNativeSemantic(ctx, "actor", viewSelection)
	assetAssert.NoError(t, err)
	if unresolved.Entity != "" {
		t.Fatal("missing view mapping concealed by inference")
	}
	entity, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", "ShippingRequest")
	assetAssert.NoError(t, err)
	request := models4datatug.NativeSemanticMappingRequest{NativeSemanticSelectionRequest: viewSelection, OperationID: "add-view-request", EntityID: "ShippingRequest", FieldID: "id", IfMatch: entity.Revision}
	ack, err := s.AddNativeSemanticMapping(ctx, "actor", request)
	assetAssert.NoError(t, err)
	reopened, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", "ShippingRequest")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, ack.Entity, reopened.Entity)
	related, err = s.RelatedNativeSemantic(ctx, "actor", selected)
	assetAssert.NoError(t, err)
	if len(related.Lookups) != 1 || related.Lookups[0].Collection != "current_routes" {
		t.Fatalf("mapping not reused %+v", related)
	}
	rows, err := s.ReadNativeSemanticRelated(ctx, "actor", models4datatug.NativeSemanticRelatedReadRequest{NativeSemanticSelectionRequest: selected, Lookup: related.Lookups[0]})
	assetAssert.NoError(t, err)
	if len(rows.Rows) != 1 {
		t.Fatal("lost broken route row")
	}
	retry, err := s.AddNativeSemanticMapping(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, ack, retry)
	fresh := scope
	fresh.Evidence = *shippingFreshOrderContext(t, s, a, core, principal, "11062")
	freshSelection := selectRow(fresh, "requests")
	related, err = s.RelatedNativeSemantic(ctx, "actor", freshSelection)
	assetAssert.NoError(t, err)
	if len(related.Lookups) != 1 {
		t.Fatal("fresh order lost reusable mapping")
	}
	rows, err = s.ReadNativeSemanticRelated(ctx, "actor", models4datatug.NativeSemanticRelatedReadRequest{NativeSemanticSelectionRequest: freshSelection, Lookup: related.Lookups[0]})
	assetAssert.NoError(t, err)
	if len(rows.Rows) != 1 {
		t.Fatal("fresh related row missing")
	}
	c, _ := semanticCollection(schema, "current_routes")
	_, i := semanticColumn(c, "request_id")
	if rows.Rows[0].Cells[i].Str != "request-11062" {
		t.Fatal("fresh order reused old rows")
	}
}
