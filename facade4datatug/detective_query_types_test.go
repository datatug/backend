package facade4datatug

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestHostedQueryInputSchemaRejectsWrongCardinalityTypeAndMissingRequired(t *testing.T) {
	definition := datatug.QueryDef{Parameters: datatug.Parameters{{ID: "invoice_id", Type: "integer", IsRequired: true}, {ID: "order_ids", Type: "integer", IsMultiValue: true, IsRequired: true}, {ID: "note", Type: "string"}}}
	set, err := apicontract.NewTypedValueSet(apicontract.NewIntegerValue("1"), apicontract.NewIntegerValue("7"))
	if err != nil {
		t.Fatal(err)
	}
	valid := map[string]apicontract.TypedValueOrSet{
		"invoice_id": apicontract.ScalarValue(apicontract.NewIntegerValue("7")),
		"order_ids":  {Set: &set},
	}
	if err := validateHostedQueryInputs(definition, valid); err != nil {
		t.Fatalf("typed scalar and set rejected: %v", err)
	}
	for name, change := range map[string]func(map[string]apicontract.TypedValueOrSet){
		"unknown input": func(v map[string]apicontract.TypedValueOrSet) {
			v["secret"] = apicontract.ScalarValue(apicontract.NewStringValue("x"))
		},
		"missing required": func(v map[string]apicontract.TypedValueOrSet) { delete(v, "invoice_id") },
		"wrong scalar type": func(v map[string]apicontract.TypedValueOrSet) {
			v["invoice_id"] = apicontract.ScalarValue(apicontract.NewStringValue("7"))
		},
		"wrong set type": func(v map[string]apicontract.TypedValueOrSet) {
			wrong, _ := apicontract.NewTypedValueSet(apicontract.NewStringValue("7"))
			v["order_ids"] = apicontract.TypedValueOrSet{Set: &wrong}
		},
		"scalar instead of set": func(v map[string]apicontract.TypedValueOrSet) {
			v["order_ids"] = apicontract.ScalarValue(apicontract.NewIntegerValue("7"))
		},
		"set instead of scalar": func(v map[string]apicontract.TypedValueOrSet) {
			v["invoice_id"] = apicontract.TypedValueOrSet{Set: &set}
		},
	} {
		t.Run(name, func(t *testing.T) {
			inputs := make(map[string]apicontract.TypedValueOrSet, len(valid))
			for key, value := range valid {
				inputs[key] = value
			}
			change(inputs)
			if err := validateHostedQueryInputs(definition, inputs); err == nil {
				t.Fatal("invalid parameter binding reached a saved query")
			}
		})
	}
	optionalNull := make(map[string]apicontract.TypedValueOrSet, len(valid)+1)
	for key, value := range valid {
		optionalNull[key] = value
	}
	optionalNull["note"] = apicontract.ScalarValue(apicontract.NewNullValue())
	if err := validateHostedQueryInputs(definition, optionalNull); err != nil {
		t.Fatalf("optional null was rejected: %v", err)
	}
}

func TestHostedWireTypeConversionPreservesEvidenceOrFailsClosed(t *testing.T) {
	valid := []struct {
		kind string
		raw  string
		want apicontract.TypedValue
	}{
		{"string", `"Alice"`, apicontract.NewStringValue("Alice")},
		{"date", `"2026-10-13"`, apicontract.NewDateValue("2026-10-13")},
		{"datetime", `"2026-10-13T12:00:00Z"`, apicontract.NewDatetimeValue("2026-10-13T12:00:00Z")},
		{"number", `4.5`, apicontract.NewNumberValue(4.5)},
		{"integer", `7`, apicontract.NewIntegerValue("7")},
		{"decimal", `12.50`, apicontract.NewDecimalValue("12.50")},
		{"boolean", `true`, apicontract.NewBooleanValue(true)},
		{"integer", `null`, apicontract.NewNullValue()},
	}
	for _, item := range valid {
		got, err := hostedTypedValue(json.RawMessage(item.raw), item.kind)
		if err != nil || !reflect.DeepEqual(got, item.want) {
			t.Fatalf("%s %s: %+v %v", item.kind, item.raw, got, err)
		}
	}
	for _, item := range []struct{ kind, raw string }{{"integer", ""}, {"string", `7`}, {"date", `true`}, {"datetime", `false`}, {"number", `"4"`}, {"integer", `1.5`}, {"decimal", `"12.50"`}, {"boolean", `"true"`}, {"opaque", `7`}} {
		if _, err := hostedTypedValue(json.RawMessage(item.raw), item.kind); err == nil {
			t.Fatalf("invalid %s %s accepted as complete evidence", item.kind, item.raw)
		}
	}
	for _, item := range []struct {
		value apicontract.TypedValue
		want  any
	}{
		{apicontract.NewIntegerValue("7"), int64(7)},
		{apicontract.NewNumberValue(4.5), 4.5},
		{apicontract.NewBooleanValue(true), true},
		{apicontract.NewStringValue("x"), "x"},
	} {
		got, err := plainHostedValue(item.value)
		if err != nil || !reflect.DeepEqual(got, item.want) {
			t.Fatalf("parameter %+v -> %+v %v", item.value, got, err)
		}
	}
	for _, value := range []apicontract.TypedValue{apicontract.NewDecimalValue("12.50"), apicontract.NewNullValue(), apicontract.NewIntegerValue("9007199254740993"), apicontract.NewIntegerValue("broken")} {
		if _, err := plainHostedValue(value); err == nil {
			t.Fatalf("unsafe parameter %+v accepted", value)
		}
	}
}
