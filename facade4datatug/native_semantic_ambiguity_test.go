package facade4datatug

import (
	"context"
	"reflect"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/semantic"
)

// Competing definitions enter through the ordinary revisioned writer, which
// intentionally permits different canonical fields to name the same column.
func saveNativeSemanticCompetitor(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, id, collection string, inferred bool) dto.SaveEntityResponse {
	t.Helper()
	field := &datatug.EntityField{ID: "id", Type: "string"}
	if inferred {
		field.NamePatterns = []*datatug.StringPattern{{Type: "exact", Value: "request_id"}}
	} else if collection != "" {
		field.Mappings = datatug.PhysicalRefs{{Source: a.SourceID, Collection: collection, Column: "request_id"}}
	}
	saved, err := s.SaveProjectEntity(context.Background(), "actor", a.SpaceID, dto.SaveEntityRequest{
		AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, Environment: "demo", OperationID: "save-" + id, IfNoneMatch: true},
		Entity:              datatug.Entity{ProjectItem: datatug.ProjectItem{ID: id, Title: id}, Fields: datatug.EntityFields{field}},
	})
	assetAssert.NoError(t, err)
	return saved
}

func nativeSemanticRequestSelection(t *testing.T, s *DetectiveService, r models4datatug.NativeSemanticSelectionRequest) models4datatug.NativeSemanticSelectionRequest {
	t.Helper()
	rows, err := s.BrowseNativeSemantic(context.Background(), "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: r.NativeSemanticScope, SchemaToken: r.Selection.SchemaToken, Collection: "requests"})
	assetAssert.NoError(t, err)
	if len(rows.Rows) != 1 {
		t.Fatalf("missing actual request row: %+v", rows)
	}
	r.Selection.Collection, r.Selection.RowToken = "requests", rows.Rows[0].RowToken
	return r
}

func TestNativeSemanticAmbiguousSelectedOwnership(t *testing.T) {
	for _, inferred := range []bool{false, true} {
		name := "declared"
		if inferred {
			name = "inferred"
		}
		t.Run(name, func(t *testing.T) {
			s, a, mapping := nativeSemanticMappingFixture(t)
			selected := mapping.NativeSemanticSelectionRequest // the initially unmapped view
			if !inferred {
				selected = nativeSemanticRequestSelection(t, s, selected)
			}
			saveNativeSemanticCompetitor(t, s, a, "AShadow", selected.Selection.Collection, inferred)
			if inferred {
				// A unique declared mapping must still beat this inferred candidate.
				request := nativeSemanticRequestSelection(t, s, selected)
				resolved, err := s.ResolveNativeSemantic(context.Background(), "actor", request)
				assetAssert.NoError(t, err)
				if resolved.Entity != "ShippingRequest" || resolved.Provenance != semantic.Declared {
					t.Fatalf("declared priority lost: %+v", resolved)
				}
				unique, err := s.ResolveNativeSemantic(context.Background(), "actor", selected)
				assetAssert.NoError(t, err)
				if unique.Entity != "AShadow" || unique.Provenance != semantic.Inferred {
					t.Fatalf("unique inference lost: %+v", unique)
				}
				saveNativeSemanticCompetitor(t, s, a, "ZShadow", selected.Selection.Collection, true)
			}
			resolved, err := s.ResolveNativeSemantic(context.Background(), "actor", selected)
			if err == nil || !reflect.DeepEqual(resolved, models4datatug.NativeSemanticResolution{}) {
				t.Fatalf("ambiguous %s selection published a winner: %+v %v", name, resolved, err)
			}
			related, err := s.RelatedNativeSemantic(context.Background(), "actor", selected)
			if err == nil || !reflect.DeepEqual(related, models4datatug.NativeSemanticRelated{}) {
				t.Fatalf("ambiguous selection published Related: %+v %v", related, err)
			}
			applicable, err := s.ApplicableNativeSemantic(context.Background(), "actor", selected)
			if err == nil || !reflect.DeepEqual(applicable, models4datatug.NativeSemanticApplicable{}) {
				t.Fatalf("ambiguous selection published bindings: %+v %v", applicable, err)
			}
		})
	}
}

func TestNativeSemanticAmbiguousTargetAfterOrdinaryEdit(t *testing.T) {
	ctx := context.Background()
	s, a, mapping := nativeSemanticMappingFixture(t)
	competitor := saveNativeSemanticCompetitor(t, s, a, "AShadow", "", false)
	_, err := s.AddNativeSemanticMapping(ctx, "actor", mapping)
	assetAssert.NoError(t, err)
	selected := nativeSemanticRequestSelection(t, s, mapping.NativeSemanticSelectionRequest)
	offers, err := s.RelatedNativeSemantic(ctx, "actor", selected)
	assetAssert.NoError(t, err)
	if len(offers.Lookups) != 1 {
		t.Fatalf("expected admitted saved mapping: %+v", offers)
	}
	// A later ordinary Save is legitimate even though native Add prevents duplicates.
	competitor.Entity.Fields[0].Mappings = datatug.PhysicalRefs{{Source: a.SourceID, Collection: "current_routes", Column: "request_id"}}
	_, err = s.SaveProjectEntity(ctx, "actor", a.SpaceID, dto.SaveEntityRequest{
		AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, Environment: "demo", OperationID: "edit-shadow-after-native-add", IfMatch: competitor.Revision},
		Entity:              competitor.Entity,
	})
	assetAssert.NoError(t, err)
	resolved, err := s.ResolveNativeSemantic(ctx, "actor", selected)
	assetAssert.NoError(t, err)
	if resolved.Entity != "ShippingRequest" {
		t.Fatalf("unambiguous source changed: %+v", resolved)
	}
	after, err := s.RelatedNativeSemantic(ctx, "actor", selected)
	assetAssert.NoError(t, err)
	if len(after.Lookups) != 0 || len(after.Unsupported) == 0 {
		t.Fatalf("ambiguous target still offered: %+v", after)
	}
	rows, err := s.ReadNativeSemanticRelated(ctx, "actor", models4datatug.NativeSemanticRelatedReadRequest{NativeSemanticSelectionRequest: selected, Lookup: offers.Lookups[0]})
	if err == nil || !reflect.DeepEqual(rows, models4datatug.NativeSemanticRows{}) {
		t.Fatalf("stale offer read ambiguous target: %+v %v", rows, err)
	}
	target, err := s.ApplicableNativeSemantic(ctx, "actor", mapping.NativeSemanticSelectionRequest)
	if err == nil || !reflect.DeepEqual(target, models4datatug.NativeSemanticApplicable{}) {
		t.Fatalf("ambiguous target produced bindings: %+v %v", target, err)
	}
}

func TestNativeSemanticSchemaForeignKeyIgnoresMeaningOwnership(t *testing.T) {
	read := nativeSemanticRead{pin: models4datatug.ShippingSourcePin{SourceID: "source"}, schema: models4datatug.NativeSemanticSchema{Collections: []models4datatug.NativeSemanticCollection{
		{Name: "requests", Columns: []models4datatug.NativeSemanticColumn{{Name: "request_id", Type: "TEXT"}, {Name: "order_id", Type: "INTEGER"}}, ForeignKeys: []models4datatug.NativeSemanticForeignKey{{Columns: []string{"request_id"}, Collection: "current_routes", ReferencedColumns: []string{"request_id"}}}},
		{Name: "current_routes", Columns: []models4datatug.NativeSemanticColumn{{Name: "request_id", Type: "TEXT"}, {Name: "order_id", Type: "INTEGER"}}},
	}}}
	for _, id := range []string{"A", "Z"} {
		read.entities = append(read.entities, &datatug.Entity{ProjectItem: datatug.ProjectItem{ID: id}, Fields: datatug.EntityFields{{ID: "id", Type: "string", Mappings: datatug.PhysicalRefs{{Source: "source", Collection: "current_routes", Column: "request_id"}}}}})
	}
	selected := semantic.SemanticValue{Source: "source", Collection: "requests", Column: "request_id", Value: apicontract.TypedValue{Type: "string", Str: "request-11045"}}
	related := semanticRelated(read, models4datatug.NativeSemanticSelection{}, selected)
	if len(related.Lookups) != 1 || related.Lookups[0].Kind != semantic.LookupForeignKey {
		t.Fatalf("schema-only FK depended on target meaning: %+v", related)
	}
}
