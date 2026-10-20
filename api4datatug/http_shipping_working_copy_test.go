package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

type shippingRouteFixture struct {
	calls int
	actor string
	err   error
}

func (f *shippingRouteFixture) ShippingAction(_ context.Context, a string, r models4datatug.ShippingAction) (models4datatug.ShippingActionResponse, error) {
	f.calls++
	f.actor = a
	return models4datatug.ShippingActionResponse{Receipt: models4datatug.ShippingReceipt{OperationID: r.OperationID, ActorID: a}}, f.err
}
func (f *shippingRouteFixture) ReadShippingRevision(_ context.Context, a, _, _, _ string, _ *models4datatug.ShippingPointer) (models4datatug.ShippingRevision, []byte, error) {
	f.calls++
	f.actor = a
	return models4datatug.ShippingRevision{}, nil, f.err
}
func TestShippingHTTPRealVerifierStrictBoundsAndActor(t *testing.T) {
	prior, token := verifyAuthenticatedRequest, apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = prior; apicore.GetAuthTokenFromHttpRequest = token })
	verifyAuthenticatedRequest = apicore.VerifyRequestAndCreateUserContext
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, required bool) (*sneatauth.Token, error) {
		if !required || r.Header.Get("Authorization") != "Bearer verified" {
			return nil, errors.New("unauthenticated")
		}
		return &sneatauth.Token{UID: "actual-actor"}, nil
	}
	body := `{"spaceID":"s","projectId":"p","sourceId":"shipping-working-copy","operationId":"init","action":"initialize"}`
	for _, tc := range []struct {
		name, body, url, content string
		length                   int64
		auth                     bool
		status                   int
	}{
		{"valid", body, "/", "application/json", int64(len(body)), true, 200},
		{"unknown-length", body, "/", "application/json", -1, true, 200},
		{"signed-out", body, "/", "application/json", int64(len(body)), false, 401},
		{"declared-excess", body, "/", "application/json", 4097, true, 400},
		{"actual-excess", strings.Repeat("x", 4097), "/", "application/json", -1, true, 400},
		{"forged-actor", `{"actorId":"forged"}`, "/", "application/json", 20, true, 400},
		{"duplicate", `{"spaceID":"s","spaceID":"x"}`, "/", "application/json", 27, true, 400},
		{"fractional-order", `{"orderId":11045.5}`, "/", "application/json", 19, true, 400},
		{"trailing", body + `{}`, "/", "application/json", -1, true, 400},
		{"query", body, "/?actor=forged", "application/json", -1, true, 400},
		{"content", body, "/", "text/plain", -1, true, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &shippingRouteFixture{}
			r := httptest.NewRequest("POST", tc.url, strings.NewReader(tc.body))
			r.ContentLength = tc.length
			r.Header.Set("Content-Type", tc.content)
			if tc.auth {
				r.Header.Set("Authorization", "Bearer verified")
			}
			w := httptest.NewRecorder()
			httpPostShippingAction(ShippingRouteOptions{Service: f})(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if tc.status == 200 {
				if f.calls != 1 || f.actor != "actual-actor" {
					t.Fatal("actual actor not supplied")
				}
			} else if f.calls != 0 {
				t.Fatal("invalid request reached service")
			}
		})
	}
	for _, method := range []string{"GET", "POST"} {
		w := httptest.NewRecorder()
		if method == "GET" {
			httpGetShippingRevision(ShippingRouteOptions{})(w, httptest.NewRequest(method, "/", nil))
		} else {
			httpPostShippingAction(ShippingRouteOptions{})(w, httptest.NewRequest(method, "/", nil))
		}
		if w.Code != 503 {
			t.Fatal(w.Code)
		}
	}
	f := &shippingRouteFixture{}
	handler := httpGetShippingRevision(ShippingRouteOptions{Service: f})
	for _, query := range []string{"storage=firestore&spaceID=s&project=p&sourceId=shipping-working-copy", "storage=firestore&spaceID=s&project=p&sourceId=unknown", "storage=firestore&spaceID=s&project=p&sourceId=shipping-working-copy&sourceId=shipping-working-copy"} {
		r := httptest.NewRequest("GET", "/?"+query, nil)
		r.Header.Set("Authorization", "Bearer verified")
		w := httptest.NewRecorder()
		handler(w, r)
		expected := 400
		if strings.Count(query, "sourceId=") == 1 && strings.HasSuffix(query, "shipping-working-copy") {
			expected = 200
		}
		if w.Code != expected {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	f.err = facade4datatug.ErrDetectiveUnauthorized
	r := httptest.NewRequest("GET", "/?storage=firestore&spaceID=s&project=p&sourceId=shipping-working-copy", nil)
	r.Header.Set("Authorization", "Bearer verified")
	w := httptest.NewRecorder()
	handler(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	r = httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer verified")
	w = httptest.NewRecorder()
	httpPostShippingAction(ShippingRouteOptions{Service: f})(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestShippingHTTPMissingVerifiedIdentity(t *testing.T) {
	setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return nil, nil
	})
	f := &shippingRouteFixture{}
	for _, method := range []string{"GET", "POST"} {
		url := "/?storage=firestore&spaceID=s&project=p&sourceId=shipping-working-copy"
		var body *strings.Reader
		if method == "POST" {
			url = "/"
			body = strings.NewReader(`{}`)
		} else {
			body = strings.NewReader("")
		}
		r := httptest.NewRequest(method, url, body)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		if method == "GET" {
			httpGetShippingRevision(ShippingRouteOptions{Service: f})(w, r)
		} else {
			httpPostShippingAction(ShippingRouteOptions{Service: f})(w, r)
		}
		if w.Code != 403 || f.calls != 0 {
			t.Fatalf("missing identity reached service: %d", w.Code)
		}
	}
	setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(401)
		return nil, errors.New("unauthenticated")
	})
	w := httptest.NewRecorder()
	httpGetShippingRevision(ShippingRouteOptions{Service: f})(w, httptest.NewRequest("GET", "/?storage=firestore&spaceID=s&project=p&sourceId=shipping-working-copy", nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}
