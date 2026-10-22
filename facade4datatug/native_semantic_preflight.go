package facade4datatug

import (
	"context"
	"strconv"
	"unicode/utf8"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/semantic"
)

// Check inputs have no semantic labels. Only the already admitted, explicit
// applied-context input binding supplies a root input; never reverse a query
// mapping or guess an input from its spelling. Physical meaning must have one
// persisted declared owner before even that context value can seed preflight.
func semanticCheckContextInputs(read nativeSemanticRead, scope models4datatug.NativeSemanticScope, order semantic.Resolution) map[string]detective.InputValue {
	out := map[string]detective.InputValue{}
	if order.Provenance != semantic.Declared || order.Entity == "" || order.Field == "" {
		return out
	}
	for _, binding := range scope.Evidence.Context.Bindings {
		value, ok := read.inputs[binding.InputName]
		if !ok || value.Validate() != nil {
			continue
		}
		out[binding.InputName] = detective.InputValue{Scalar: value.Scalar, Set: value.Set}
	}
	return out
}

func semanticCheckSuggestion(ctx context.Context, root string, catalog detective.Catalog, queries map[string]models4datatug.DetectiveAcceptedQuery, inputs map[string]detective.InputValue) (models4datatug.NativeSemanticCheckSuggestion, error) {
	// The catalog is the selected Check's full transitive closure, while the
	// native query catalogue also includes unrelated standalone comparisons.
	closure := map[string]models4datatug.DetectiveAcceptedQuery{}
	for _, check := range catalog.Checks {
		for _, step := range check.Steps {
			if step.Kind == "query" {
				if query, ok := queries[step.QueryID]; ok {
					closure[step.QueryID] = query
				}
			}
		}
	}
	definition, digest, err := criterionDefinition(ctx, root, catalog, closure)
	if err != nil {
		return models4datatug.NativeSemanticCheckSuggestion{}, err
	}
	if !utf8.ValidString(definition.Check.Title) || len(definition.Check.Title) > 4096 {
		return models4datatug.NativeSemanticCheckSuggestion{}, ErrDetectiveCapacity
	}
	schemas := map[string][]detective.Input{}
	for _, query := range definition.Queries {
		// Use the exact canonical admitted query, not a name-only existence proof.
		var q datatug.QueryDefWithFolderPath
		if strictAssetDecode(query.DefinitionJSON, &q) != nil || q.ConnectionID != models4datatug.ShippingSourceID {
			return models4datatug.NativeSemanticCheckSuggestion{}, ErrDetectiveUnavailable
		}
		schema := []detective.Input{}
		for _, p := range q.Parameters {
			cardinality := "scalar"
			if p.IsMultiValue {
				cardinality = "set"
			}
			schema = append(schema, detective.Input{Name: p.ID, Type: apicontract.ValueType(p.Type), Cardinality: cardinality, Required: p.IsRequired})
		}
		schemas[query.QueryID] = schema
	}
	bindings := map[string]detective.InputValue{}
	for _, in := range definition.Check.Inputs {
		if value, ok := inputs[in.Name]; ok {
			bindings[in.Name] = value
		}
	}
	preflight := detective.PreflightBindings(catalog, root, bindings, schemas)
	return models4datatug.NativeSemanticCheckSuggestion{Title: definition.Check.Title, ID: root, Revision: strconv.FormatInt(definition.Check.Version, 10), DefinitionDigest: digest, Bindings: bindings, Preflight: preflight, Ready: preflight.State == detective.BindingInputBindable}, nil
}
