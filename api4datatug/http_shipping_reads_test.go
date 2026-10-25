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
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

type shippingReadHTTPFixture struct{ shippingRouteFixture }

func (f *shippingReadHTTPFixture) mark(a string) { f.calls++; f.actor = a }
func (f *shippingReadHTTPFixture) PublishShippingSource(_ context.Context, a string, _ models4datatug.ShippingPublicationRequest) (models4datatug.ShippingPublication, error) {
	f.mark(a)
	return models4datatug.ShippingPublication{}, f.err
}
func (f *shippingReadHTTPFixture) OpenShippingEvidence(_ context.Context, a string, _ facade4datatug.ShippingEvidenceOpenRequest) (facade4datatug.ShippingEvidenceOpenResponse, error) {
	f.mark(a)
	return facade4datatug.ShippingEvidenceOpenResponse{}, f.err
}
func (f *shippingReadHTTPFixture) ShippingContextScope(_ context.Context, a, _, _, _ string) (sessioncontext.Scope, sessioncontext.Subject, error) {
	f.mark(a)
	return sessioncontext.Scope{}, sessioncontext.Subject{}, f.err
}
func (f *shippingReadHTTPFixture) ReadShippingCheckRun(_ context.Context, a, _, _, _ string, _ incidents.CheckRunRef) (facade4datatug.ShippingCheckRunOpenResponse, error) {
	f.mark(a)
	return facade4datatug.ShippingCheckRunOpenResponse{}, f.err
}
func (f *shippingReadHTTPFixture) ReadShippingExecution(_ context.Context, a, _, _, _ string, _ apicontract.ExecutionRef) (facade4datatug.ShippingEvidenceOpenResponse, error) {
	f.mark(a)
	return facade4datatug.ShippingEvidenceOpenResponse{}, f.err
}
func shippingRealHTTPToken(t *testing.T) {
	t.Helper()
	before, token := verifyAuthenticatedRequest, apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before; apicore.GetAuthTokenFromHttpRequest = token })
	verifyAuthenticatedRequest = apicore.VerifyRequestAndCreateUserContext
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, required bool) (*sneatauth.Token, error) {
		if !required || r.Header.Get("Authorization") != "Bearer verified" {
			return nil, errors.New("unauthenticated")
		}
		return &sneatauth.Token{UID: "actual-actor"}, nil
	}
}
func TestShippingReadHTTPAlwaysReauthorizesIncludingConditional(t *testing.T) {
	shippingRealHTTPToken(t)
	base := "/?storage=firestore&spaceID=s&project=p&environment=training"
	for _, kind := range []string{"scope", "check", "execution"} {
		t.Run(kind, func(t *testing.T) {
			f := &shippingReadHTTPFixture{}
			opts := ShippingRouteOptions{Service: f}
			url := base
			handler := httpGetShippingContextScope(opts)
			switch kind {
			case "check":
				handler = httpGetShippingRetained(opts, true)
				url += "&checkId=receipt&checkVersion=1&runId=run"
			case "execution":
				handler = httpGetShippingRetained(opts, false)
				url += "&executionId=execution"
			}
			for _, tc := range []struct {
				name, url string
				auth      bool
				err       error
				status    int
			}{
				{"current", url, true, nil, 200}, {"revoked-conditional", url, true, facade4datatug.ErrDetectiveUnauthorized, 403}, {"signed-out", url, false, nil, 401}, {"duplicate", url + "&environment=other", true, nil, 400}, {"foreign-query", url + "&actor=forged", true, nil, 400}, {"missing-environment", strings.Replace(url, "&environment=training", "", 1), true, nil, 400},
			} {
				t.Run(tc.name, func(t *testing.T) {
					f.calls = 0
					f.err = tc.err
					r := httptest.NewRequest("GET", tc.url, nil)
					if tc.auth {
						r.Header.Set("Authorization", "Bearer verified")
					}
					r.Header.Set("If-None-Match", `"old-authorized-tag"`)
					w := httptest.NewRecorder()
					handler(w, r)
					if w.Code != tc.status {
						t.Fatalf("status %d %s", w.Code, w.Body)
					}
					if w.Header().Get("Cache-Control") != "no-store" {
						t.Fatal("retained read became cacheable")
					}
					if tc.status == 200 || tc.err != nil {
						if f.calls != 1 || f.actor != "actual-actor" {
							t.Fatal("current authenticated service not consulted")
						}
					} else if f.calls != 0 {
						t.Fatal("invalid read reached service")
					}
				})
			}
		})
	}
	for _, value := range []string{"0", "01", "-1", "1.5", "18446744073709551616", ""} {
		f := &shippingReadHTTPFixture{}
		r := httptest.NewRequest("GET", base+"&checkId=c&runId=r&checkVersion="+value, nil)
		r.Header.Set("Authorization", "Bearer verified")
		w := httptest.NewRecorder()
		httpGetShippingRetained(ShippingRouteOptions{Service: f}, true)(w, r)
		if w.Code != 400 || f.calls != 0 {
			t.Fatalf("noncanonical Check version %q admitted", value)
		}
	}
	for _, check := range []bool{false, true} {
		f := &shippingReadHTTPFixture{}
		r := httptest.NewRequest("GET", base, nil)
		r.Header.Set("Authorization", "Bearer verified")
		w := httptest.NewRecorder()
		httpGetShippingRetained(ShippingRouteOptions{Service: f}, check)(w, r)
		if w.Code != 400 || f.calls != 0 {
			t.Fatal("missing execution/run identity reached service")
		}
	}
	for _, handler := range []http.HandlerFunc{httpGetShippingContextScope(ShippingRouteOptions{}), httpGetShippingRetained(ShippingRouteOptions{}, true), httpPostShippingPublication(ShippingRouteOptions{}), httpPostShippingEvidenceOpen(ShippingRouteOptions{})} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != 503 {
			t.Fatal("missing configured port not unavailable")
		}
	}
}
func TestShippingPublicationHTTPStrictActorAndBounds(t *testing.T) {
	shippingRealHTTPToken(t)
	body := `{"spaceID":"s","projectId":"p","sourceId":"shipping-working-copy","environment":"training","operationId":"publish","expectedRevision":0,"enabled":true}`
	for _, tc := range []struct {
		name, body, url, content string
		auth                     bool
		status                   int
	}{
		{"valid", body, "/", "application/json", true, 200}, {"signed-out", body, "/", "application/json", false, 401}, {"query", body, "/?actor=forged", "application/json", true, 400}, {"media", body, "/", "text/plain", true, 400}, {"oversize", strings.Repeat("x", 4097), "/", "application/json", true, 400}, {"alias", strings.Replace(body, `"enabled"`, `"Enabled"`, 1), "/", "application/json", true, 400}, {"null-enabled", strings.Replace(body, `true`, `null`, 1), "/", "application/json", true, 400}, {"missing-condition", strings.Replace(body, `"expectedRevision":0,`, "", 1), "/", "application/json", true, 400}, {"duplicate", strings.Replace(body, `"enabled":true`, `"enabled":true,"enabled":false`, 1), "/", "application/json", true, 400}, {"trailing", body + `{}`, "/", "application/json", true, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &shippingReadHTTPFixture{}
			r := httptest.NewRequest("POST", tc.url, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.content)
			if tc.auth {
				r.Header.Set("Authorization", "Bearer verified")
			}
			w := httptest.NewRecorder()
			httpPostShippingPublication(ShippingRouteOptions{Service: f})(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d %s", w.Code, w.Body)
			}
			if tc.status == 200 {
				if f.calls != 1 || f.actor != "actual-actor" {
					t.Fatal("actor lost")
				}
			} else if f.calls != 0 {
				t.Fatal("invalid publication reached service")
			}
		})
	}
}

func TestShippingEvidenceOpenHTTPAndInvalidIdentity(t *testing.T) {
	shippingRealHTTPToken(t)
	body := `{"spaceID":"s","projectId":"p","environment":"training","selector":{"execution":{"storeId":"firestore","projectId":"p","executionId":"e"},"recordsetFingerprint":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":{"storeId":"firestore","spaceID":"s","projectId":"p","environment":"training"},"source":{"id":"shipping-working-copy","generation":"g"},"rowKeyColumn":"row_key","rowKey":{"type":"string","value":"r"},"slotColumn":"evidence_ref"}}`
	for _, tc := range []struct {
		name, body string
		auth       bool
		err        error
		status     int
	}{{"valid", body, true, nil, 200}, {"revoked", body, true, facade4datatug.ErrDetectiveUnauthorized, 403}, {"signed-out", body, false, nil, 401}, {"forged-principal", strings.Replace(body, `"selector":`, `"actorId":"forged","selector":`, 1), true, nil, 400}, {"duplicate-scope", strings.Replace(body, `"spaceID":"s"`, `"spaceID":"s","SpaceID":"other"`, 1), true, nil, 400},
		{"selector-alias", strings.Replace(body, `"selector":{"execution"`, `"selector":{"Execution"`, 1), true, nil, 400},
		{"nested-scope-alias", strings.Replace(body, `"scope":{"storeId"`, `"scope":{"StoreId"`, 1), true, nil, 400},
		{"nested-source-alias", strings.Replace(body, `"generation":"g"`, `"Generation":"g"`, 1), true, nil, 400},
		{"selector-null", strings.Replace(body, `"selector":{`, `"selector":null,"ignored":{`, 1), true, nil, 400}} {
		t.Run(tc.name, func(t *testing.T) {
			f := &shippingReadHTTPFixture{}
			f.err = tc.err
			r := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			if tc.auth {
				r.Header.Set("Authorization", "Bearer verified")
			}
			w := httptest.NewRecorder()
			httpPostShippingEvidenceOpen(ShippingRouteOptions{Service: f})(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if tc.status == 200 || tc.err != nil {
				if f.actor != "actual-actor" || f.calls != 1 {
					t.Fatal("verified actor missing")
				}
			} else if f.calls != 0 {
				t.Fatal("invalid open reached service")
			}
		})
	}
	// A malformed installed verifier context must never manufacture an actor.
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return nil, nil
	}
	f := &shippingReadHTTPFixture{}
	options := ShippingRouteOptions{Service: f}
	for _, tc := range []struct {
		handler           http.HandlerFunc
		method, url, body string
	}{
		{httpPostShippingEvidenceOpen(options), "POST", "/", body},
		{httpGetShippingContextScope(options), "GET", "/?storage=firestore&spaceID=s&project=p&environment=training", ""},
		{httpGetShippingRetained(options, false), "GET", "/?storage=firestore&spaceID=s&project=p&environment=training&executionId=e", ""},
		{httpPostShippingPublication(options), "POST", "/", `{"spaceID":"s"}`},
	} {
		r := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		tc.handler(w, r)
		if w.Code != 403 || f.calls != 0 {
			t.Fatalf("malformed identity admitted: %d %s", w.Code, w.Body)
		}
	}
}
func TestShippingStrictDecodersRejectNonObjectsAndAuthorityFields(t *testing.T) {
	for _, body := range []string{`null`, `[]`, `{`, `{"spaceID":"s","projectId":"p","sourceId":"shipping-working-copy","environment":"training","operationId":"publish","expectedRevision":0,"enabled":true,"actorId":"forged"}`} {
		var publication models4datatug.ShippingPublicationRequest
		if decodeShippingPublication([]byte(body), &publication) == nil {
			t.Fatalf("invalid publication admitted: %s", body)
		}
	}
	for _, body := range []string{`null`, `[]`, `{`} {
		var query facade4datatug.HostedQueryRunRequest
		if handled, err := decodeShippingEnvelope([]byte(body), &query); !handled || err == nil {
			t.Fatal("nonobject envelope admitted")
		}
	}
}

func TestShippingPublicationHTTPCurrentGrantDenial(t *testing.T) {
	shippingRealHTTPToken(t)
	f := &shippingReadHTTPFixture{}
	f.err = facade4datatug.ErrDetectiveUnauthorized
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"spaceID":"s","projectId":"p","sourceId":"shipping-working-copy","environment":"training","operationId":"publish","expectedRevision":0,"enabled":true}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer verified")
	w := httptest.NewRecorder()
	httpPostShippingPublication(ShippingRouteOptions{Service: f})(w, r)
	if w.Code != 403 || f.actor != "actual-actor" || f.calls != 1 {
		t.Fatalf("current grant denial lost: %d %s", w.Code, w.Body)
	}
}
