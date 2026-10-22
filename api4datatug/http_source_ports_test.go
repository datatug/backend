package api4datatug

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type portsSourceHistoryHTTP struct {
	shippingRouteFixture
	historyCalls int
}

func (f *portsSourceHistoryHTTP) ShippingSourceOperations(context.Context, string, string, string, string) (facade4datatug.ShippingSourceOperationsResponse, error) {
	f.historyCalls++
	return facade4datatug.ShippingSourceOperationsResponse{}, nil
}
func (f *portsSourceHistoryHTTP) OpenShippingSourceOperation(context.Context, string, facade4datatug.ShippingSourceOperationOpenRequest) (facade4datatug.ShippingSourceOperationOpenResponse, error) {
	f.historyCalls++
	return facade4datatug.ShippingSourceOperationOpenResponse{}, nil
}

func TestPortsSourceHistoryHTTPRefusesUnboundAmbiguousAndMissingPrincipal(t *testing.T) {
	const query = "/?storage=firestore&spaceID=s&project=p&environment=demo"
	const body = `{"spaceID":"s","projectId":"p","environment":"demo","reference":{"storeId":"firestore","spaceID":"s","projectId":"p","sourceId":"source","receiptActorId":"actor","operationId":"operation","requestSHA256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","result":{"generation":"g-1","revision":1,"sha256":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}}`
	for _, post := range []bool{false, true} {
		for _, service := range []ShippingRouteService{nil, &shippingRouteFixture{}} {
			handler := httpGetShippingSourceOperations(ShippingRouteOptions{Service: service})
			method, url, payload := "GET", query, ""
			if post {
				handler = httpPostShippingSourceOperationOpen(ShippingRouteOptions{Service: service})
				method, url, payload = "POST", "/", body
			}
			r := httptest.NewRequest(method, url, strings.NewReader(payload))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler(w, r)
			if w.Code != 503 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unbound source history: %d %s", w.Code, w.Body)
			}
		}
	}
	service := &portsSourceHistoryHTTP{}
	w := httptest.NewRecorder()
	httpGetShippingSourceOperations(ShippingRouteOptions{Service: service})(w, httptest.NewRequest("GET", query+"&environment=other", nil))
	if w.Code != 400 || service.historyCalls != 0 {
		t.Fatal("ambiguous source history scope reached owner")
	}
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	for _, post := range []bool{false, true} {
		handler := httpGetShippingSourceOperations(ShippingRouteOptions{Service: service})
		method, url, payload := "GET", query, ""
		if post {
			handler = httpPostShippingSourceOperationOpen(ShippingRouteOptions{Service: service})
			method, url, payload = "POST", "/", body
		}
		r := httptest.NewRequest(method, url, strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		w = httptest.NewRecorder()
		handler(w, r)
		if w.Code != 403 || service.historyCalls != 0 {
			t.Fatalf("missing verified UID reached receipt owner: %d %s", w.Code, w.Body)
		}
	}
}
func TestPortsNativeSemanticHTTPMissingVerifiedUIDNeverReachesOwner(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	service := &nativeSemanticHTTPFixture{}
	handlers := []http.HandlerFunc{httpGetNativeSemanticSchema(NativeSemanticRouteOptions{Service: service}), nativeSemanticPost(NativeSemanticRouteOptions{Service: service}, func(NativeSemanticRouteService, context.Context, string, struct{}) (struct{}, error) {
		t.Fatal("missing UID reached semantic owner")
		return struct{}{}, nil
	})}
	for i, handler := range handlers {
		method, url, body := "GET", "/?storage=firestore&spaceID=s&project=p&sourceId=source&environment=demo", ""
		if i == 1 {
			method, url, body = "POST", "/", "{}"
		}
		r := httptest.NewRequest(method, url, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != 403 || service.calls != 0 {
			t.Fatalf("missing semantic principal: %d %s", w.Code, w.Body)
		}
	}
}
func TestPortsExplicitNullComparisonIsNotScalarQueryFallback(t *testing.T) {
	var request facade4datatug.HostedQueryRunRequest
	handled, err := decodeShippingEnvelope([]byte(`{"comparison":null}`), &request)
	if !handled || err == nil {
		t.Fatal("explicit null comparison silently selected scalar query behavior")
	}
}

func TestPortsSourceReceiptOpenRejectsIncompleteOrAliasedReferenceBeforeOwner(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	for _, reference := range []string{`{}`, `null`, `{"StoreID":"firestore"}`, `{"storeId":"firestore","spaceID":"s","projectId":"p","sourceId":"source","receiptActorId":"verified-actor","operationId":"op","result":{}}`} {
		service := &portsSourceHistoryHTTP{}
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"spaceID":"s","projectId":"p","environment":"demo","reference":`+reference+`}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		httpPostShippingSourceOperationOpen(ShippingRouteOptions{Service: service})(w, r)
		if w.Code != 400 || service.historyCalls != 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("incomplete authority reference reached receipt owner: %d %s", w.Code, w.Body)
		}
	}
}
