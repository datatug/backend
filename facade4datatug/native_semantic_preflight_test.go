package facade4datatug

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

type semanticPreflightCatalog struct {
	checks  map[string]detective.Check
	queries map[string]bool
}

func (c semanticPreflightCatalog) GetCheck(_ context.Context, id string) (detective.Check, error) {
	v, ok := c.checks[id]
	if !ok {
		return v, detective.ErrNotFound
	}
	return v, nil
}
func (c semanticPreflightCatalog) GetPublishedValidator(context.Context, string) (detective.PublishedValidator, error) {
	return detective.PublishedValidator{}, detective.ErrNotFound
}
func (c semanticPreflightCatalog) GetQueryValidators(context.Context, string) (detective.QueryValidators, bool, error) {
	return detective.QueryValidators{}, false, nil
}
func (c semanticPreflightCatalog) QueryExists(_ context.Context, id string) (bool, error) {
	return id == "shipping/probe" || c.queries[id], nil
}

func TestNativeSemanticPreflightAgreesWithActualCoreMapping(t *testing.T) {
	for _, kind := range []string{"scalar", "set", "range-start", "range-end", "nested"} {
		t.Run(kind, func(t *testing.T) {
			low, high := apicontract.NewIntegerValue("10"), apicontract.NewIntegerValue("20")
			input := detective.Input{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}
			value := detective.InputValue{Scalar: &low}
			expected := apicontract.ScalarValue(low)
			binding := detective.Binding{Input: "order_id", FromInput: "order_id"}
			q := shippingSQLDefinition("SELECT @order_id AS n")
			q.ID = "probe"
			if kind == "set" {
				set, err := apicontract.NewTypedValueSet(low, high)
				assetAssert.NoError(t, err)
				input.Cardinality = "set"
				value = detective.InputValue{Set: &set}
				expected = apicontract.SetValue(set)
				q.Parameters[0].IsMultiValue = true
			}
			if kind == "range-start" || kind == "range-end" {
				input.Cardinality = "range"
				value = detective.InputValue{Range: &detective.ValueRange{Type: "range", Start: low, End: high}}
				binding.Part = "start"
				if kind == "range-end" {
					binding.Part = "end"
					expected = apicontract.ScalarValue(high)
				}
			}
			root := detective.Check{ID: "root", Title: "Root", Version: 1, Inputs: []detective.Input{input}, Steps: []detective.Step{{ID: "probe", Kind: "query", QueryID: "shipping/probe", Bindings: []detective.Binding{binding}}}}
			checks := map[string]detective.Check{"root": root}
			if kind == "nested" {
				child := root
				child.ID = "child"
				child.Title = "Child"
				checks["child"] = child
				root.Steps = []detective.Step{{ID: "child", Kind: "check", CheckID: "child", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}
				checks["root"] = root
			}
			catalog, err := detective.LoadCatalog(context.Background(), "root", "", semanticPreflightCatalog{checks: checks})
			assetAssert.NoError(t, err)
			raw, err := json.Marshal(q)
			assetAssert.NoError(t, err)
			queries := map[string]models4datatug.DetectiveAcceptedQuery{"shipping/probe": {Revision: models4datatug.SharedProjectQueryRevision(q), JSON: raw}}
			inputs := map[string]detective.InputValue{"order_id": value}
			suggestion, err := semanticCheckSuggestion(context.Background(), "root", catalog, queries, inputs)
			assetAssert.NoError(t, err)
			if !suggestion.Ready || suggestion.Preflight.State != detective.BindingInputBindable || len(suggestion.DefinitionDigest) != 64 {
				t.Fatal("real input binding unavailable", suggestion)
			}
			calls := 0
			var mapped map[string]apicontract.TypedValueOrSet
			runner := func(_ context.Context, _ string, _ string, got map[string]apicontract.TypedValueOrSet) (apicontract.Result, error) {
				calls++
				mapped = got
				return apicontract.Result{}, &detective.QueryFailure{Code: "UNAVAILABLE"}
			}
			run, err := detective.EvaluateCheck(context.Background(), detective.RunRequest{ID: "binding-probe", CheckID: "root", Environment: "demo", Actor: "actor", Inputs: suggestion.Bindings}, catalog, runner, nil)
			assetAssert.NoError(t, err)
			if calls != 1 || !reflect.DeepEqual(mapped["order_id"], expected) {
				t.Fatal("preflight/engine mapping disagreement", mapped, expected)
			}
			if run.Outcome == "pass" {
				t.Fatal("binding preflight predicted unavailable query success")
			}
		})
	}
}
func nativePreflightSelection(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, models4datatug.NativeSemanticSelectionRequest) {
	t.Helper()
	s, a, mapping := nativeSemanticMappingFixture(t)
	request := nativeSemanticRequestSelection(t, s, mapping.NativeSemanticSelectionRequest)
	return s, a, request
}
func TestNativeSemanticPreflightActualAdmittedDigestAndNoExecution(t *testing.T) {
	s, a, request := nativePreflightSelection(t)
	setupSemanticPreflightStates(t, s, a)
	executor := &detectiveFixtureExecutor{}
	s.execute = executor
	writes := 0
	s.project.db = shippingReaderNoWriteDB{DB: s.project.db, attempts: &writes}
	out, err := s.ApplicableNativeSemantic(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	if len(out.Checks) == 0 {
		t.Fatal("no real saved Check")
	}
	states := map[string]string{}
	for _, check := range out.Checks {
		states[check.ID] = check.Preflight.State
	}
	for id, want := range map[string]string{"preflight-need-set": detective.BindingMissingInput, "preflight-need-range": detective.BindingMissingInput, "preflight-row-deferred": detective.BindingDeferredRow, "shipping-request-received": detective.BindingInputBindable} {
		if states[id] != want {
			t.Fatal("actual persisted Check state mismatch", id, states[id], want)
		}
	}
	for _, check := range out.Checks {
		if check.Title == "" || check.Revision == "" || len(check.DefinitionDigest) != 64 || check.Preflight.CheckID == "" || check.Ready != (check.Preflight.State == detective.BindingInputBindable) {
			t.Fatal("unbound Check DTO", check)
		}
		var digest string
		assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			read, err := s.shippingSourceInTx(ctx, tx, a.SpaceID, a.ProjectID, "demo", mustNativePreflightAccess(t, s, tx, a), nil)
			if err != nil {
				return err
			}
			_, digest, err = s.admitCriterionDefinition(ctx, tx, hostedIncidentScope{actor: "actor", space: a.SpaceID, project: a.ProjectID, environment: "demo"}, check.ID, read)
			return err
		}))
		assetAssert.Equal(t, digest, check.DefinitionDigest)
	}
	if executor.calls != 0 || writes != 0 {
		t.Fatal("applicability executed or mutated", executor.calls, writes)
	}
	if output := os.Getenv("DATATUG_NATIVE_PREFLIGHT_FIXTURE"); output != "" {
		body, err := json.MarshalIndent(map[string]any{"request": request, "response": out}, "", "  ")
		assetAssert.NoError(t, err)
		assetAssert.NoError(t, os.WriteFile(output, body, 0600))
	}
}
func mustNativePreflightAccess(t *testing.T, s *DetectiveService, tx dal.ReadTransaction, a models4datatug.ShippingAction) sharedProjectQueryAccess {
	t.Helper()
	access, err := s.detectiveExecutionAccess(context.Background(), tx, "actor", a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, err)
	return access
}

// This is a published-Core value-model fixture for decoder parity only. It
// does not claim native Shipping context can supply sets or ranges.
func TestNativeSemanticPreflightPublishedInputWire(t *testing.T) {
	integerStart, integerEnd := apicontract.NewIntegerValue("9007199254740993"), apicontract.NewIntegerValue("9007199254740994")
	set, err := apicontract.NewTypedValueSet(integerStart, integerEnd)
	assetAssert.NoError(t, err)
	values := map[string]detective.InputValue{
		"scalar":        {Scalar: &integerStart},
		"set":           {Set: &set},
		"integerRange":  {Range: &detective.ValueRange{Type: "range", Start: integerStart, End: integerEnd}},
		"decimalRange":  {Range: &detective.ValueRange{Type: "range", Start: apicontract.TypedValue{Type: "decimal", Str: "1.0001"}, End: apicontract.TypedValue{Type: "decimal", Str: "2.0001"}}},
		"dateRange":     {Range: &detective.ValueRange{Type: "range", Start: apicontract.TypedValue{Type: "date", Str: "2018-05-20"}, End: apicontract.TypedValue{Type: "date", Str: "2018-05-21"}}},
		"datetimeRange": {Range: &detective.ValueRange{Type: "range", Start: apicontract.TypedValue{Type: "datetime", Str: "2018-05-20T09:00:00.001Z"}, End: apicontract.TypedValue{Type: "datetime", Str: "2018-05-20T09:00:00.002Z"}}},
	}
	for _, value := range values {
		assetAssert.NoError(t, value.Validate())
	}
	raw, err := json.MarshalIndent(values, "", "  ")
	assetAssert.NoError(t, err)
	var decoded map[string]detective.InputValue
	assetAssert.NoError(t, json.Unmarshal(raw, &decoded))
	assetAssert.Equal(t, values, decoded)
	if output := os.Getenv("DATATUG_NATIVE_PREFLIGHT_INPUT_VALUES_FIXTURE"); output != "" {
		assetAssert.NoError(t, os.WriteFile(output, raw, 0600))
	}
}

func TestNativeSemanticPreflightIgnoresUnrelatedComparisonButRefusesChildComparison(t *testing.T) {
	ctx := context.Background()
	ordinary := shippingSQLDefinition("SELECT @order_id AS n")
	ordinary.ID = "probe"
	comparisonBytes, err := os.ReadFile("testdata/shipping-comparison.query.json")
	assetAssert.NoError(t, err)
	var comparison datatug.QueryDefWithFolderPath
	assetAssert.NoError(t, strictAssetDecode(comparisonBytes, &comparison))
	raw, err := json.Marshal(ordinary)
	assetAssert.NoError(t, err)
	queries := map[string]models4datatug.DetectiveAcceptedQuery{
		"shipping/probe":      {Revision: models4datatug.SharedProjectQueryRevision(ordinary), JSON: raw},
		"shipping/comparison": {Revision: models4datatug.SharedProjectQueryRevision(comparison), JSON: comparisonBytes},
	}
	root := detective.Check{ID: "root", Title: "Root", Version: 1, Inputs: []detective.Input{{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "probe", Kind: "query", QueryID: "shipping/probe", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}}
	checks := map[string]detective.Check{"root": root}
	catalog, err := detective.LoadCatalog(ctx, "root", "", semanticPreflightCatalog{checks: checks})
	assetAssert.NoError(t, err)
	value := apicontract.NewIntegerValue("11045")
	result, err := semanticCheckSuggestion(ctx, "root", catalog, queries, map[string]detective.InputValue{"order_id": {Scalar: &value}})
	assetAssert.NoError(t, err)
	if !result.Ready || len(result.DefinitionDigest) != 64 {
		t.Fatal("unrelated comparison poisoned ordinary full-closure binding", result)
	}
	child := root
	child.ID = "child"
	child.Title = "Child"
	child.Steps = append([]detective.Step(nil), root.Steps...)
	child.Steps[0].QueryID = "shipping/comparison"
	root.Steps = []detective.Step{{ID: "child", Kind: "check", CheckID: "child", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}
	checks = map[string]detective.Check{"root": root, "child": child}
	catalog, err = detective.LoadCatalog(ctx, "root", "", semanticPreflightCatalog{checks: checks, queries: map[string]bool{"shipping/comparison": true}})
	assetAssert.NoError(t, err)
	_, err = semanticCheckSuggestion(ctx, "root", catalog, queries, map[string]detective.InputValue{"order_id": {Scalar: &value}})
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
}
