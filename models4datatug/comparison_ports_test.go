package models4datatug

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func portsComparison(t *testing.T) (ShippingComparisonAdmission, datatug.QueryDef, ShippingAppliedManifest) {
	t.Helper()
	raw, err := os.ReadFile("../facade4datatug/testdata/shipping-comparison.query.json")
	if err != nil {
		t.Fatal(err)
	}
	var wrapped datatug.QueryDefWithFolderPath
	if err = json.Unmarshal(raw, &wrapped); err != nil {
		t.Fatal(err)
	}
	q := wrapped.QueryDef
	if err = q.Validate(); err != nil {
		t.Fatal(err)
	}
	v := ShippingComparisonAdmission{Version: 1, Declaration: *q.Comparison, Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045")), "comparison_order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11038"))}, QueryID: "shipping/comparison", QueryRevision: "saved-revision", ManifestRef: "applied-manifest"}
	return v, q, ShippingAppliedManifest{Ref: v.ManifestRef, Inputs: map[string]apicontract.TypedValueOrSet{"order_id": v.Inputs["order_id"]}}
}
func TestPortsComparisonAdmissionBindsPairDeclarationAndSelectedManifest(t *testing.T) {
	v, q, m := portsComparison(t)
	if err := v.Validate(q, v.QueryID, v.QueryRevision, m); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*ShippingComparisonAdmission, *ShippingAppliedManifest){
		func(v *ShippingComparisonAdmission, _ *ShippingAppliedManifest) { v.QueryID = "other" }, func(v *ShippingComparisonAdmission, _ *ShippingAppliedManifest) { v.QueryRevision = "other" }, func(v *ShippingComparisonAdmission, _ *ShippingAppliedManifest) { v.ManifestRef = "" },
		func(_ *ShippingComparisonAdmission, m *ShippingAppliedManifest) {
			m.Inputs["extra"] = apicontract.ScalarValue(apicontract.NewIntegerValue("1"))
		}, func(_ *ShippingComparisonAdmission, m *ShippingAppliedManifest) {
			m.Inputs["order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11038"))
		},
	} {
		v, q, m = portsComparison(t)
		change(&v, &m)
		if v.Validate(q, "shipping/comparison", "saved-revision", m) == nil {
			t.Fatal("foreign retained admission accepted")
		}
	}
	for _, value := range []string{"0", "-1", "01", "9223372036854775808", "1.5", "11045"} {
		v, q, _ = portsComparison(t)
		v.Inputs["comparison_order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue(value))
		if v.ValidateInputs(q) == nil {
			t.Fatalf("invalid/equal comparison pair %q admitted", value)
		}
	}
	for _, mutate := range []func(*ShippingComparisonAdmission, *datatug.QueryDef){
		func(v *ShippingComparisonAdmission, _ *datatug.QueryDef) { v.Version = 2 }, func(_ *ShippingComparisonAdmission, q *datatug.QueryDef) { q.Comparison = nil }, func(v *ShippingComparisonAdmission, _ *datatug.QueryDef) { v.Declaration.ControlInput = "other" }, func(v *ShippingComparisonAdmission, _ *datatug.QueryDef) { delete(v.Inputs, "comparison_order_id") }, func(v *ShippingComparisonAdmission, _ *datatug.QueryDef) {
			v.Inputs["comparison_order_id"] = apicontract.ScalarValue(apicontract.NewStringValue("11038"))
		},
	} {
		v, q, _ = portsComparison(t)
		mutate(&v, &q)
		if v.ValidateInputs(q) == nil {
			t.Fatal("malformed declaration or typed pair admitted")
		}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`null`, `[]`, string(raw[:len(raw)-1]) + `,"actor":"forged"}`, strings.Replace(string(raw), `"version":1`, `"version":"1"`, 1)} {
		var decoded ShippingComparisonAdmission
		if json.Unmarshal([]byte(body), &decoded) == nil {
			t.Fatalf("invalid closed wire admitted: %s", body)
		}
	}
	v, _, _ = portsComparison(t)
	raw, err = json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var decoded ShippingComparisonAdmission
	if err = json.Unmarshal(raw, &decoded); err != nil || !reflect.DeepEqual(v, decoded) {
		t.Fatal("canonical transport lost", err)
	}
}
func TestPortsSharedEnvironmentMetadataPreservesProjectRootIdentity(t *testing.T) {
	root, _ := NewSharedProjectRecord("space-a", "project-a")
	projection, data := NewSharedEnvironmentMetadataRecord("space-a", "project-a")
	if !reflect.DeepEqual(root.Key(), projection.Key()) || projection.Data() != data {
		t.Fatal("environment metadata projection changed owning root")
	}
	other, _ := NewSharedEnvironmentMetadataRecord("space-b", "project-a")
	if reflect.DeepEqual(projection.Key(), other.Key()) {
		t.Fatal("environment metadata crossed Space")
	}
}
