package models4datatug

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"

	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// ShippingComparisonAdmission is a server-owned receipt-linked pair, never a client grant.
// Version1 freezes the Shipping observation/status/observed-start verification policy.
type ShippingComparisonAdmission struct {
	Version       int                                    `json:"version"`
	Declaration   datatug.QueryComparison                `json:"declaration"`
	Inputs        map[string]apicontract.TypedValueOrSet `json:"inputs"`
	QueryID       string                                 `json:"queryId"`
	QueryRevision string                                 `json:"queryRevision"`
	ManifestRef   string                                 `json:"manifestRef"`
}

func (v ShippingComparisonAdmission) Validate(q datatug.QueryDef, queryID, revision string, manifest ShippingAppliedManifest) error {
	if v.ValidateInputs(q) != nil || v.QueryID != queryID || v.QueryRevision != revision || v.ManifestRef == "" || v.ManifestRef != manifest.Ref || len(manifest.Inputs) != 1 {
		return fmt.Errorf("invalid retained comparison")
	}
	if !reflect.DeepEqual(v.Inputs[v.Declaration.PrimaryInput], manifest.Inputs["order_id"]) {
		return fmt.Errorf("comparison does not match selected input")
	}
	return nil
}

// ValidateInputs checks the exact declaration and bounded typed pair, not source truth.
func (v ShippingComparisonAdmission) ValidateInputs(q datatug.QueryDef) error {
	if v.Version != 1 || q.Comparison == nil || q.Validate() != nil || !reflect.DeepEqual(&v.Declaration, q.Comparison) || v.Declaration.PrimaryInput != "order_id" || len(q.Parameters) != 2 || len(v.Inputs) != 2 {
		return fmt.Errorf("invalid comparison declaration")
	}
	for _, id := range []string{v.Declaration.PrimaryInput, v.Declaration.ControlInput} {
		input, ok := v.Inputs[id]
		if !ok || input.Scalar == nil || input.Set != nil || input.Scalar.Type != apicontract.ValueTypeInteger || input.Validate() != nil {
			return fmt.Errorf("invalid comparison input")
		}
		value, err := strconv.ParseInt(input.Scalar.Str, 10, 64)
		if err != nil || value < 1 || strconv.FormatInt(value, 10) != input.Scalar.Str {
			return fmt.Errorf("invalid comparison integer")
		}
	}
	primary := v.Inputs[v.Declaration.PrimaryInput]
	control := v.Inputs[v.Declaration.ControlInput]
	if reflect.DeepEqual(primary, control) {
		return fmt.Errorf("comparison does not match selected input")
	}
	return nil
}
func (v *ShippingComparisonAdmission) UnmarshalJSON(data []byte) error {
	if err := shippingEvidenceMembers(data, "version", "declaration", "inputs", "queryId", "queryRevision", "manifestRef"); err != nil {
		return err
	}
	type wire ShippingComparisonAdmission
	var value wire
	if err := apicontract.DecodeStrict(data, &value); err != nil {
		return err
	}
	*v = ShippingComparisonAdmission(value)
	return nil
}

// Marshal through the normal typed value wire, without a second comparison input model.
var _ json.Unmarshaler = (*ShippingComparisonAdmission)(nil)
