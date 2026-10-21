package facade4datatug

import (
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"testing"
)

func TestShippingCheckExecutionTreeRejectsMalformedAndExcessiveProofs(t *testing.T) {
	valid := detective.StepResult{Kind: "query", QueryID: "shipping/receipt", QueryRevision: "revision", ResultFingerprint: "fingerprint", Execution: &apicontract.ExecutionRef{StoreID: "firestore", ProjectID: "project", ExecutionID: "execution"}}
	for _, tc := range []struct {
		name  string
		steps []detective.StepResult
	}{
		{"empty", nil},
		{"duplicate", []detective.StepResult{valid, valid}},
		{"invalid-reference", []detective.StepResult{{Kind: "query", Execution: &apicontract.ExecutionRef{}}}},
		{"step-budget", make([]detective.StepResult, 4097)},
	} {
		t.Run(tc.name, func(t *testing.T) { _, err := shippingCheckExecutions(tc.steps); assetAssert.Error(t, err) })
	}
	nested := []detective.StepResult{valid}
	for range 17 {
		nested = []detective.StepResult{{Children: nested}}
	}
	_, err := shippingCheckExecutions(nested)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	_, err = shippingCheckExecutions([]detective.StepResult{{Validators: []detective.ValidationResult{{Children: nested}}}})
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	many := make([]detective.StepResult, 101)
	for i := range many {
		many[i] = valid
		ref := *valid.Execution
		ref.ExecutionID = string(rune('a' + i))
		many[i].Execution = &ref
	}
	_, err = shippingCheckExecutions(many)
	assetAssert.ErrorIs(t, err, ErrDetectiveSnapshot)
}
