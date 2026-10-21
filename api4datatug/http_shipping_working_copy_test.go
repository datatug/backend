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

func TestShippingHTTPCanonicalMembersWithProductionVerifier(t *testing.T) {
	prior, token := verifyAuthenticatedRequest, apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = prior; apicore.GetAuthTokenFromHttpRequest = token })
	verifyAuthenticatedRequest = apicore.VerifyRequestAndCreateUserContext
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, required bool) (*sneatauth.Token, error) {
		if !required || r.Header.Get("Authorization") != "Bearer verified" {
			return nil, errors.New("credential rejected")
		}
		return &sneatauth.Token{UID: "actual-actor"}, nil
	}
	prefix := `"spaceID":"s","projectId":"p","sourceId":"shipping-working-copy","operationId":"op"`
	expected := `{"generation":"g","revision":1,"sha256":"` + strings.Repeat("a", 64) + `"}`
	valid := `{` + prefix + `,"action":"correct","expected":` + expected + `}`
	invalid := []string{
		strings.Replace(valid, `"action":"correct"`, `"action":"correct","Action":"reset"`, 1),
		strings.Replace(valid, `"action":"correct"`, `"Action":"reset"`, 1),
		strings.Replace(valid, `"expected":`, `"Expected":`, 1),
		strings.Replace(valid, `"generation":"g"`, `"generation":"g","Generation":"other"`, 1),
		strings.Replace(valid, `"revision":1`, `"revision":1,"Revision":2`, 1),
		strings.Replace(valid, `"sha256":`, `"SHA256":`, 1),
		strings.Replace(valid, `"generation":`, `"Generation":`, 1),
		strings.Replace(valid, `"revision":`, `"Revision":`, 1),
		strings.Replace(valid, `"spaceID":`, `"SpaceID":`, 1),
		strings.Replace(valid, `"projectId":`, `"ProjectID":`, 1),
		strings.Replace(valid, `"sourceId":`, `"SourceId":`, 1),
		strings.Replace(valid, `"operationId":`, `"OperationId":`, 1),
		strings.Replace(valid, `"spaceID":"s"`, `"spaceID":"s","SpaceID":"foreign"`, 1),
		strings.Replace(valid, `"projectId":"p"`, `"projectId":"p","ProjectId":"foreign"`, 1),
		strings.Replace(valid, `"action":"correct"`, `"action":"correct","orderID":11045`, 1),
		`{` + prefix + `,"action":"correct","expected":[]}`,
		`null`,
	}
	for _, body := range invalid {
		f := &shippingRouteFixture{}
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer verified")
		w := httptest.NewRecorder()
		httpPostShippingAction(ShippingRouteOptions{Service: f})(w, r)
		if w.Code != 400 || f.calls != 0 {
			t.Fatalf("noncanonical payload reached mutation status=%d calls=%d: %s", w.Code, f.calls, body)
		}
	}
	for _, action := range []string{"initialize", "correct", "replay", "reset"} {
		body := `{` + prefix + `,"action":"` + action + `"`
		if action != "initialize" {
			body += `,"expected":` + expected
		}
		if action == "replay" {
			body += `,"orderId":11045`
		}
		body += `}`
		f := &shippingRouteFixture{}
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer verified")
		w := httptest.NewRecorder()
		httpPostShippingAction(ShippingRouteOptions{Service: f})(w, r)
		if w.Code != 200 || f.calls != 1 || f.actor != "actual-actor" {
			t.Fatalf("canonical action refused: %s, %d %s", action, w.Code, w.Body)
		}
	}
	// The helper also rejects malformed input before the HTTP duplicate walker;
	// nested canonical duplicates are rejected by Core's typed schema decoder.
	for _, body := range []string{`null`, `{`, `{"expected":[]}`, `{"action":"correct","expected":{"generation":"g","generation":"other"}}`} {
		var target models4datatug.ShippingAction
		if decodeStrictShipping([]byte(body), &target) == nil {
			t.Fatal("strict helper accepted malformed/duplicate object")
		}
	}
}
