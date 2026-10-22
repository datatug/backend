package api4datatug

import (
	"context"
	"encoding/json"
	"github.com/datatug/backend/facade4datatug"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestShippingOriginalOpenRequiresClosedCompleteEnvelope(t *testing.T) {
	valid := `{"spaceID":"s","projectId":"p","environment":"demo","selector":{"execution":{"storeId":"firestore","projectId":"p","executionId":"e"},"recordsetFingerprint":"f","scope":{"storeId":"firestore","spaceID":"s","projectId":"p","environment":"demo"},"source":{"id":"shipping-working-copy","generation":"g"},"rowKeyColumn":"row_key","rowKey":{"type":"string","value":"event"},"slotColumn":"evidence_ref"}}`
	var request facade4datatug.ShippingEvidenceOpenRequest
	if matched, err := decodeShippingEnvelope([]byte(valid), &request); !matched || err != nil {
		t.Fatal("valid envelope", err)
	}
	var root map[string]json.RawMessage
	_ = json.Unmarshal([]byte(valid), &root)
	for _, field := range []string{"spaceID", "projectId", "environment", "selector"} {
		for _, null := range []bool{false, true} {
			copy := map[string]json.RawMessage{}
			for k, v := range root {
				copy[k] = v
			}
			if null {
				copy[field] = json.RawMessage(`null`)
			} else {
				delete(copy, field)
			}
			body, _ := json.Marshal(copy)
			if _, err := decodeShippingEnvelope(body, &request); err == nil {
				t.Fatal("accepted absent/null", field, null)
			}
		}
	}
	var selector map[string]json.RawMessage
	_ = json.Unmarshal(root["selector"], &selector)
	for field, raw := range selector {
		var nested map[string]json.RawMessage
		if json.Unmarshal(raw, &nested) != nil || nested == nil {
			continue
		}
		for name := range nested {
			for _, replacement := range []string{"", "null"} {
				copy := map[string]json.RawMessage{}
				for k, v := range nested {
					copy[k] = v
				}
				if replacement == "" {
					delete(copy, name)
				} else {
					copy[name] = json.RawMessage(replacement)
				}
				changed, _ := json.Marshal(copy)
				sc := map[string]json.RawMessage{}
				for k, v := range selector {
					sc[k] = v
				}
				sc[field] = changed
				rootCopy := map[string]json.RawMessage{}
				for k, v := range root {
					rootCopy[k] = v
				}
				rootCopy["selector"], _ = json.Marshal(sc)
				body, _ := json.Marshal(rootCopy)
				if _, err := decodeShippingEnvelope(body, &request); err == nil {
					t.Fatal("accepted incomplete nested", field, name, replacement)
				}
			}
		}
	}
	for _, body := range []string{`{"spaceID":"s","spaceID":"x"}`, `{"SpaceID":"s"}`, valid + `{}`} {
		if _, err := decodeShippingEnvelope([]byte(body), &request); err == nil {
			t.Fatal("accepted invalid envelope")
		}
	}
}

type shippingOriginalResponseHTTPFixture struct {
	shippingReadHTTPFixture
	response facade4datatug.ShippingEvidenceOpenResponse
}

func (f *shippingOriginalResponseHTTPFixture) OpenShippingEvidence(_ context.Context, actor string, _ facade4datatug.ShippingEvidenceOpenRequest) (facade4datatug.ShippingEvidenceOpenResponse, error) {
	f.mark(actor)
	return f.response, nil
}
func TestShippingOriginalHTTPBoundsSuccessBeforeWriting(t *testing.T) {
	shippingRealHTTPToken(t)
	body := `{"spaceID":"s","projectId":"p","environment":"demo","selector":{"execution":{"storeId":"firestore","projectId":"p","executionId":"e"},"recordsetFingerprint":"f","scope":{"storeId":"firestore","spaceID":"s","projectId":"p","environment":"demo"},"source":{"id":"shipping-working-copy","generation":"g"},"rowKeyColumn":"row_key","rowKey":{"type":"string","value":"event"},"slotColumn":"evidence_ref"}}`
	service := &shippingOriginalResponseHTTPFixture{response: facade4datatug.ShippingEvidenceOpenResponse{SavedQuery: json.RawMessage(`"` + strings.Repeat("protected-detail", 40000) + `"`)}}
	request := httptest.NewRequest("POST", "/", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer verified")
	response := httptest.NewRecorder()
	httpPostShippingEvidenceOpen(ShippingRouteOptions{Service: service})(response, request)
	if response.Code != 503 || strings.Contains(response.Body.String(), "protected-detail") || service.calls != 1 || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("oversize success partially sent", response.Code, response.Body.Len())
	}
}
