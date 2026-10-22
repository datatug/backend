package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestNativeSemanticPreflightDeferredAndInvalidMetadata(t *testing.T) {
	for _, mode := range []string{"deferred", "missing", "incompatible-query", "invalid-query-schema"} {
		t.Run(mode, func(t *testing.T) {
			value := apicontract.NewIntegerValue("11045")
			input := detective.Input{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}
			root := detective.Check{ID: "root", Title: "Root", Version: 1, Inputs: []detective.Input{input}, Steps: []detective.Step{{ID: "probe", Kind: "query", QueryID: "shipping/probe", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}}
			checks := map[string]detective.Check{"root": root}
			if mode == "deferred" {
				child := root
				child.Steps = append([]detective.Step(nil), root.Steps...)
				child.ID = "child"
				child.Title = "Child"
				checks["child"] = child
				root.Steps[0].Validators = []detective.Validator{{ID: "row-check", Scope: "row", Severity: "error", Kind: "check", CheckID: "child", Bindings: []detective.Binding{{Input: "order_id", FromColumn: "actual_order"}}}}
				checks["root"] = root
			}
			catalog, err := detective.LoadCatalog(context.Background(), "root", "", semanticPreflightCatalog{checks: checks})
			assetAssert.NoError(t, err)
			q := shippingSQLDefinition("SELECT @order_id AS n")
			q.ID = "probe"
			if mode == "incompatible-query" {
				q.Parameters[0].Type = "string"
			}
			if mode == "invalid-query-schema" {
				q.Parameters[0].ID = "invalid name"
			}
			raw, err := json.Marshal(q)
			assetAssert.NoError(t, err)
			queries := map[string]models4datatug.DetectiveAcceptedQuery{"shipping/probe": {Revision: models4datatug.SharedProjectQueryRevision(q), JSON: raw}}
			inputs := map[string]detective.InputValue{"order_id": {Scalar: &value}}
			if mode == "missing" {
				inputs = map[string]detective.InputValue{}
			}
			out, err := semanticCheckSuggestion(context.Background(), "root", catalog, queries, inputs)
			assetAssert.NoError(t, err)
			expected := detective.BindingMissingInput
			if mode == "deferred" {
				expected = detective.BindingDeferredRow
			}
			if mode == "invalid-query-schema" {
				expected = detective.BindingInvalidDefinition
			}
			if out.Ready || out.Preflight.State != expected {
				t.Fatal("false binding applicability", mode, out)
			}
		})
	}
}
func TestNativeSemanticPreflightRequiresUniquePersistedOrderMapping(t *testing.T) {
	for _, mode := range []string{"missing", "inferred", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			s, a, request := nativePreflightSelection(t)
			baseline, err := s.ApplicableNativeSemantic(context.Background(), "actor", request)
			assetAssert.NoError(t, err)
			bindable := false
			for _, check := range baseline.Checks {
				bindable = bindable || check.Ready
			}
			if !bindable {
				t.Fatal("fixture has no actually bindable saved Check")
			}
			if mode == "ambiguous" {
				_, err = s.SaveProjectEntity(context.Background(), "actor", a.SpaceID, dto.SaveEntityRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, Environment: "demo", OperationID: "duplicate-order-meaning", IfNoneMatch: true}, Entity: datatug.Entity{ProjectItem: datatug.ProjectItem{ID: "DuplicateOrder", Title: "Duplicate order"}, Fields: datatug.EntityFields{{ID: "id", Type: "integer", Mappings: datatug.PhysicalRefs{{Source: a.SourceID, Collection: "requests", Column: "order_id"}}}}}})
				assetAssert.NoError(t, err)
			} else {
				entity, err := s.ReadProjectEntity(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo", "Order")
				assetAssert.NoError(t, err)
				for _, field := range entity.Entity.Fields {
					field.Mappings = nil
					field.NamePatterns = nil
					if mode == "inferred" {
						field.NamePatterns = []*datatug.StringPattern{{Type: "exact", Value: "order_id"}}
					}
				}
				_, err = s.SaveProjectEntity(context.Background(), "actor", a.SpaceID, dto.SaveEntityRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, Environment: "demo", OperationID: "remove-order-declaration", IfMatch: entity.Revision}, Entity: entity.Entity})
				assetAssert.NoError(t, err)
			}
			out, err := s.ApplicableNativeSemantic(context.Background(), "actor", request)
			if mode == "ambiguous" {
				if err == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticApplicable{}) {
					t.Fatal("lexical semantic winner exposed a suggestion")
				}
				return
			}
			assetAssert.NoError(t, err)
			for _, check := range out.Checks {
				if check.Ready || check.Preflight.State != detective.BindingMissingInput || len(check.Bindings) != 0 {
					t.Fatal("missing/inferred meaning fabricated Check input", check)
				}
			}
		})
	}
}

// These definitions are normally saved in the real native project. Current
// Shipping context has one scalar: set/range requirements must stay missing,
// while a real row-child mapping stays deferred without fabricating any row.
func setupSemanticPreflightStates(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction) {
	t.Helper()
	child := detective.Check{ID: "preflight-row-child", Title: "Verify received order", Inputs: []detective.Input{{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "receipt", Kind: "query", QueryID: "shipping/request-receipt", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}}
	saveSemanticPreflightCheck(t, s, a, child, "save-preflight-row-child")
	deferred := child
	deferred.ID = "preflight-row-deferred"
	deferred.Title = "Verify each observed milestone"
	deferred.Steps = []detective.Step{{ID: "events", Kind: "query", QueryID: "shipping/events", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detective.Validator{{ID: "row-child", Kind: "check", Scope: "row", Severity: "error", CheckID: child.ID, Bindings: []detective.Binding{{Input: "order_id", FromColumn: "order_id"}}}}}}
	saveSemanticPreflightCheck(t, s, a, deferred, "save-preflight-row-deferred")
	for _, kind := range []string{"set", "range"} {
		check := child
		check.ID = "preflight-need-" + kind
		check.Title = "Requires explicit " + kind + " context"
		check.Inputs = append([]detective.Input(nil), child.Inputs...)
		check.Inputs[0].Cardinality = kind
		check.Steps = append([]detective.Step(nil), child.Steps...)
		check.Steps[0].Bindings = append([]detective.Binding(nil), child.Steps[0].Bindings...)
		if kind == "range" {
			check.Steps[0].Bindings[0].Part = "end"
		}
		saveSemanticPreflightCheck(t, s, a, check, "save-preflight-need-"+kind)
	}
}

func TestNativeSemanticPreflightBindingDoesNotPredictSQLSuccess(t *testing.T) {
	s, a, request := nativePreflightSelection(t)
	q := shippingSQLDefinition("SELECT missing_original_column AS n FROM requests WHERE order_id=@order_id")
	q.ID = "late-source-error"
	shippingSaveTestQuery(t, s, a, q)
	check := detective.Check{ID: "preflight-late-source-error", Title: "Source verification remains required", Inputs: []detective.Input{{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "probe", Kind: "query", QueryID: "shipping/late-source-error", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}}
	saveSemanticPreflightCheck(t, s, a, check, "save-preflight-late-source-error")
	executor := &detectiveFixtureExecutor{}
	s.execute = executor
	writes := 0
	base := s.project.db
	s.project.db = shippingReaderNoWriteDB{DB: base, attempts: &writes}
	out, err := s.ApplicableNativeSemantic(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	found := false
	for _, suggestion := range out.Checks {
		if suggestion.ID == check.ID {
			found = true
			if !suggestion.Ready || suggestion.Preflight.State != detective.BindingInputBindable {
				t.Fatal("binding preflight inferred source outcome")
			}
		}
	}
	if !found || executor.calls != 0 || writes != 0 {
		t.Fatal("preflight executed or mutated", found, executor.calls, writes)
	}
	// This separate explicit control executes the admitted SQL AFTER preflight,
	// demonstrating why its binding state cannot promise execution or PASS.
	s.project.db = base
	meta, blob, err := s.ReadShippingRevision(context.Background(), "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	_, err = executeShippingSQL(context.Background(), blob, meta, q, HostedSavedQueryExecution{Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))}}, s.now())
	if err == nil {
		t.Fatal("expected real missing-column execution failure")
	}
}
func TestNativeSemanticPreflightTitleBoundFailsWithoutTruncation(t *testing.T) {
	root := detective.Check{ID: "root", Title: strings.Repeat("x", 4097), Version: 1, Steps: []detective.Step{{ID: "probe", Kind: "query", QueryID: "shipping/probe"}}}
	catalog, err := detective.LoadCatalog(context.Background(), "root", "", semanticPreflightCatalog{checks: map[string]detective.Check{"root": root}})
	assetAssert.NoError(t, err)
	q := shippingSQLDefinition("SELECT 1 AS n")
	q.ID = "probe"
	q.Parameters = nil
	raw, err := json.Marshal(q)
	assetAssert.NoError(t, err)
	out, err := semanticCheckSuggestion(context.Background(), "root", catalog, map[string]models4datatug.DetectiveAcceptedQuery{"shipping/probe": {Revision: models4datatug.SharedProjectQueryRevision(q), JSON: raw}}, map[string]detective.InputValue{})
	if !errors.Is(err, ErrDetectiveCapacity) || !reflect.DeepEqual(out, models4datatug.NativeSemanticCheckSuggestion{}) {
		t.Fatal("title was truncated or bound omitted")
	}
}
