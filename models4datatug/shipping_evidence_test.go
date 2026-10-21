package models4datatug

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestShippingEvidenceCanonicalTypedTransport(t *testing.T) {
	valid := `{"retention":"project-pinned","incidentRef":"INC-2","context":{"sessionId":"s","expectedSessionVersion":1,"expectedContextSetId":"a","scope":{"environmentId":"e","identityDomain":"d"},"bindings":[{"inputName":"order_id","entryId":"entry","revisionId":"revision"}]}}`
	var value ShippingEvidenceRequest
	if err := json.Unmarshal([]byte(valid), &value); err != nil {
		t.Fatal(err)
	}
	if value.CaseID != "" || value.Context.Bindings[0].InputName != "order_id" {
		t.Fatal("optional Case/canonical binding lost")
	}
	for _, body := range []string{
		`null`, `[]`, `{"unknown":1}`, strings.Replace(valid, `"retention"`, `"Retention"`, 1), strings.Replace(valid, `"context":{`, `"context":{"Context":{},`, 1), strings.Replace(valid, `"scope":{`, `"scope":{"EnvironmentId":"forged",`, 1), strings.Replace(valid, `"bindings":[{`, `"bindings":[{"InputName":"forged",`, 1), strings.Replace(valid, `"sessionId":"s"`, `"sessionId":9`, 1), strings.Replace(valid, `"inputName":"order_id"`, `"inputName":9`, 1), strings.Replace(valid, `"retention":"project-pinned"`, `"retention":9`, 1), strings.Replace(valid, `"retention":"project-pinned"`, `"retention":"project-pinned","retention":"other"`, 1),
	} {
		t.Run(body, func(t *testing.T) {
			var decoded ShippingEvidenceRequest
			if json.Unmarshal([]byte(body), &decoded) == nil {
				t.Fatal("ambiguous/invalid typed evidence admitted")
			}
		})
	}
	for _, body := range []string{`null`, `[]`, `{"sessionId":"s"}`, `{"scope":null}`, `{"scope":{},"bindings":9}`} {
		var decoded ShippingEvidenceContext
		if json.Unmarshal([]byte(body), &decoded) == nil {
			t.Fatalf("invalid context admitted: %s", body)
		}
	}
	for _, body := range []string{`null`, `[]`, `{"unknown":1}`, `{"inputName":9}`} {
		var decoded ShippingEvidenceBinding
		if json.Unmarshal([]byte(body), &decoded) == nil {
			t.Fatalf("invalid binding admitted: %s", body)
		}
	}
}
