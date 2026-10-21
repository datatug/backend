package api4datatug

import (
	"context"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type shippingComponentHTTPFixture struct {
	shippingRouteFixture
	request models4datatug.ShippingComponentInstallRequest
	scope   []string
}

func (f *shippingComponentHTTPFixture) ReadShippingComponent(_ context.Context, actor, space, project, source, env string) (models4datatug.ShippingComponentState, error) {
	f.calls++
	f.actor = actor
	f.scope = []string{space, project, source, env}
	return models4datatug.ShippingComponentState{Available: models4datatug.ShippingComponentDescriptor{ComponentID: "secret-on-error"}}, f.err
}
func (f *shippingComponentHTTPFixture) InstallShippingComponent(_ context.Context, actor string, request models4datatug.ShippingComponentInstallRequest) (models4datatug.ShippingComponentInstallation, error) {
	f.calls++
	f.actor = actor
	f.request = request
	return models4datatug.ShippingComponentInstallation{ActorID: actor, OperationID: request.OperationID}, f.err
}
func TestShippingComponentHTTPRealPositiveBodyAuthAndClosedEnvelope(t *testing.T) {
	shippingRealHTTPToken(t)
	body := `{"spaceID":"s","projectId":"p","sourceId":"shipping-working-copy","environment":"demo","operationId":"install","componentId":"shipping-investigation","version":1,"componentDigest":"digest"}`
	for _, tc := range []struct {
		name, body, url, content string
		length                   int64
		auth                     bool
		status                   int
	}{
		{"valid", body, "/", "application/json", int64(len(body)), true, 200}, {"unknown-length", body, "/", "application/json", -1, true, 200}, {"signed-out", body, "/", "application/json", int64(len(body)), false, 401},
		{"declared-excess", body, "/", "application/json", 4097, true, 400}, {"actual-excess", strings.Repeat("x", 4097), "/", "application/json", -1, true, 400},
		{"unknown", strings.Replace(body, `"spaceID":`, `"actorId":"forged","spaceID":`, 1), "/", "application/json", -1, true, 400},
		{"alias", strings.Replace(body, `"spaceID":`, `"SpaceID":`, 1), "/", "application/json", -1, true, 400},
		{"semantic-duplicate", strings.Replace(body, `"spaceID":"s"`, `"spaceID":"s","SpaceID":"other"`, 1), "/", "application/json", -1, true, 400},
		{"duplicate", strings.Replace(body, `"spaceID":"s"`, `"spaceID":"s","spaceID":"other"`, 1), "/", "application/json", -1, true, 400},
		{"missing", strings.Replace(body, `"environment":"demo",`, "", 1), "/", "application/json", -1, true, 400},
		{"null-member", strings.Replace(body, `"environment":"demo"`, `"environment":null`, 1), "/", "application/json", -1, true, 400},
		{"fractional-version", strings.Replace(body, `"version":1`, `"version":1.5`, 1), "/", "application/json", -1, true, 400},
		{"trailing", body + `{}`, "/", "application/json", -1, true, 400}, {"empty", "", "/", "application/json", 0, true, 400}, {"null", "null", "/", "application/json", -1, true, 400},
		{"query", body, "/?storage=firestore", "application/json", -1, true, 400}, {"content", body, "/", "text/plain", -1, true, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &shippingComponentHTTPFixture{}
			r := httptest.NewRequest("POST", tc.url, strings.NewReader(tc.body))
			r.ContentLength = tc.length
			r.Header.Set("Content-Type", tc.content)
			if tc.auth {
				r.Header.Set("Authorization", "Bearer verified")
			}
			w := httptest.NewRecorder()
			httpPostShippingComponent(ShippingRouteOptions{Service: service})(w, r)
			if w.Code != tc.status {
				t.Fatalf("status%d %s", w.Code, w.Body)
			}
			if tc.status == 200 {
				if service.calls != 1 || service.actor != "actual-actor" || service.request.OperationID != "install" || service.request.Version != 1 {
					t.Fatal("verified actor or exact request lost")
				}
			} else if service.calls != 0 {
				t.Fatal("invalid request reached installer")
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("installer became cacheable")
			}
		})
	}
}
func TestShippingComponentHTTPCurrentReadAndErrorBoundaries(t *testing.T) {
	shippingRealHTTPToken(t)
	base := "/?storage=firestore&spaceID=s&project=p&sourceId=shipping-working-copy&environment=demo"
	for _, tc := range []struct {
		name, url string
		auth      bool
		status    int
	}{
		{"current", base, true, 200}, {"signed-out", base, false, 401}, {"query-duplicate", base + "&project=other", true, 400}, {"unknown", base + "&actor=other", true, 400},
		{"missing", strings.Replace(base, "&environment=demo", "", 1), true, 400}, {"alias", strings.Replace(base, "spaceID=s", "SpaceID=s", 1), true, 400}, {"storage", strings.Replace(base, "firestore", "github.com", 1), true, 400}, {"malformed", "/?%", true, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &shippingComponentHTTPFixture{}
			r := httptest.NewRequest("GET", tc.url, nil)
			r.Header.Set("If-None-Match", `"old-receipt"`)
			if tc.auth {
				r.Header.Set("Authorization", "Bearer verified")
			}
			w := httptest.NewRecorder()
			httpGetShippingComponent(ShippingRouteOptions{Service: service})(w, r)
			if w.Code != tc.status {
				t.Fatalf("status%d %s", w.Code, w.Body)
			}
			if tc.status == 200 {
				if service.actor != "actual-actor" || service.calls != 1 || strings.Join(service.scope, ",") != "s,p,shipping-working-copy,demo" {
					t.Fatal("scope or current read skipped")
				}
			} else if service.calls != 0 {
				t.Fatal("invalid read reached installer")
			}
		})
	}
	for _, kind := range []string{"get", "post"} {
		handler := httpGetShippingComponent(ShippingRouteOptions{})
		if kind == "post" {
			handler = httpPostShippingComponent(ShippingRouteOptions{})
		}
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest("GET", base, nil))
		if w.Code != 503 {
			t.Fatal("missing service not unavailable")
		}
		for _, err := range []error{facade4datatug.ErrDetectiveUnauthorized, facade4datatug.ErrDetectiveConflict, facade4datatug.ErrDetectiveUnavailable} {
			service := &shippingComponentHTTPFixture{shippingRouteFixture: shippingRouteFixture{err: err}}
			r := httptest.NewRequest("GET", base, nil)
			handler = httpGetShippingComponent(ShippingRouteOptions{Service: service})
			if kind == "post" {
				r = httptest.NewRequest("POST", "/", strings.NewReader(`{"spaceID":"s","projectId":"p","sourceId":"shipping-working-copy","environment":"demo","operationId":"install","componentId":"shipping-investigation","version":1,"componentDigest":"digest"}`))
				r.Header.Set("Content-Type", "application/json")
				handler = httpPostShippingComponent(ShippingRouteOptions{Service: service})
			}
			r.Header.Set("Authorization", "Bearer verified")
			w := httptest.NewRecorder()
			handler(w, r)
			if w.Code < 400 || strings.Contains(w.Body.String(), "secret-on-error") || strings.Contains(w.Body.String(), "actual-actor") {
				t.Fatal("protected output on error")
			}
		}
	}
	r := httptest.NewRequest("GET", base, strings.NewReader("body"))
	r.Header.Set("Authorization", "Bearer verified")
	w := httptest.NewRecorder()
	httpGetShippingComponent(ShippingRouteOptions{Service: &shippingComponentHTTPFixture{}})(w, r)
	if w.Code != 400 {
		t.Fatal("GET body accepted")
	}
}

func TestShippingComponentHTTPMissingVerifiedIdentity(t *testing.T) {
	setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return nil, nil
	})
	service := &shippingComponentHTTPFixture{}
	for _, method := range []string{"GET", "POST"} {
		url := "/?storage=firestore&spaceID=s&project=p&sourceId=shipping-working-copy&environment=demo"
		handler := httpGetShippingComponent(ShippingRouteOptions{Service: service})
		if method == "POST" {
			url = "/"
			handler = httpPostShippingComponent(ShippingRouteOptions{Service: service})
		}
		r := httptest.NewRequest(method, url, strings.NewReader(`{}`))
		if method == "GET" {
			r = httptest.NewRequest(method, url, nil)
		}
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != 403 || service.calls != 0 {
			t.Fatal("missing actor reached service")
		}
	}
}
