package api4datatug

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/julienschmidt/httprouter"
)

func TestAccessDecisionAliasesRequireNativeFamilyAndOriginalDeadline(t *testing.T) {
	for _, tc := range []struct {
		method, path, action, body string
		native                     bool
	}{
		{"GET", "/v0/datatug/access/decision/protection?spaceID=s&projectId=p&connectionId=c", "read-protection", "", true},
		{"GET", "/v0/datatug/access/decision/requests?spaceID=s&projectId=p&connectionId=c", "list", "", true},
		{"POST", "/v0/datatug/access/decision/grants/g/revoke", "revoked", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, true},
		{"GET", "/v0/datatug/access/protection?spaceID=s&projectId=p&connectionId=c", "read-protection", "", false},
		{"GET", "/v0/datatug/access/requests?spaceID=s&projectId=p&connectionId=c", "list", "", false},
		{"POST", "/v0/datatug/access/grants/g/revoke", "revoked", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			for _, bearer := range []string{"native", "product"} {
				service := new(accessRouteRecorder)
				proofDeadline := time.Now().Add(time.Minute)
				options := AccessControlRouteOptions{Service: service, Verifier: accessVerifierFunc(func(_ context.Context, b string, native bool) (facade4datatug.AccessActor, error) {
					if native != tc.native {
						t.Fatal("wrong verifier family selected")
					}
					if (b == "native") != native {
						return facade4datatug.AccessActor{}, facade4datatug.ErrAccessControlDenied
					}
					actor := facade4datatug.AccessActor{Subject: dataaccess.Subject{Realm: "host", Kind: dataaccess.User, ID: "uid"}, CredentialFamily: facade4datatug.AccessCredentialProductDelegation, ValidUntil: proofDeadline.Add(time.Hour)}
					if native {
						actor.CredentialFamily = facade4datatug.AccessCredentialFirebase
						actor.Decision = &facade4datatug.AccessDecisionProof{AuthTime: time.Now(), ValidUntil: proofDeadline, BindingID: "pin", BindingRevision: 1}
					}
					return actor, nil
				})}
				router := httprouter.New()
				registerAccessControlRoutes(router.HandlerFunc, options)
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Authorization", "Bearer "+bearer)
				req.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				if (bearer == "native") != tc.native {
					if response.Code != 403 || service.calls != 0 {
						t.Fatal("wrong family reached service")
					}
					continue
				}
				if response.Code != 200 || service.calls != 1 || service.action != tc.action {
					t.Fatalf("route did not preserve service action: status=%d action=%s", response.Code, service.action)
				}
				expected := proofDeadline.Add(time.Hour)
				if tc.native {
					expected = proofDeadline
				}
				if !service.deadline.Equal(expected) {
					t.Fatal("original verified deadline changed")
				}
				if tc.action == "revoked" && service.command.(facade4datatug.AccessDecisionCommand).GrantID != "g" {
					t.Fatal("grant identity not taken from exact alias path")
				}
			}
		})
	}
}

func TestAccessDecisionAliasesStrictTransportAndUnavailable(t *testing.T) {
	query := "?spaceID=s&projectId=p&connectionId=c"
	for _, tc := range []struct {
		action, path, body string
		change             func(*http.Request)
	}{
		{"decision-read-protection", "/v0/datatug/access/decision/protection" + query, "", func(r *http.Request) { r.URL.RawPath = "/encoded" }},
		{"decision-list", "/v0/datatug/access/decision/requests" + query + "&spaceID=foreign", "", nil},
		{"decision-list", "/v0/datatug/access/decision/requests" + query + "&extra=1", "", nil},
		{"decision-revoke", "/v0/datatug/access/decision/grants/g/revoke?x=1", `{}`, nil},
		{"decision-revoke", "/v0/datatug/access/decision/grants/g/revoke", `{"grantId":"foreign"}`, nil},
		{"decision-revoke", "/v0/datatug/access/decision/grants/g/revoke", `{}`, func(r *http.Request) { r.URL.RawPath = "/encoded" }},
		{"decision-revoke", "/v0/datatug/access/grants/g/revoke", `{}`, nil},
		{"decision-revoke", "/v0/datatug/access/decision/grants/g/approve", `{}`, nil},
		{"decision-revoke", "/v0/datatug/access/decision/grants/g/x/revoke", `{}`, nil},
		{"revoke", "/v0/datatug/access/decision/grants/g/revoke", `{}`, nil},
	} {
		service := new(accessRouteRecorder)
		response := accessTestHTTP(t, accessRouteTestOptions(service), tc.action, tc.path, tc.body, tc.change)
		if response.Code != 400 || service.calls != 0 {
			t.Fatalf("invalid alias input reached service: status=%d", response.Code)
		}
	}
	router := httprouter.New()
	registerAccessControlRoutes(router.HandlerFunc, AccessControlRouteOptions{})
	for _, tc := range []struct{ method, path string }{{"GET", "/v0/datatug/access/decision/protection"}, {"GET", "/v0/datatug/access/decision/requests"}, {"POST", "/v0/datatug/access/decision/grants/g/revoke"}} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(tc.method, tc.path, nil))
		if response.Code != 503 {
			t.Fatal("missing alias ports did not refuse")
		}
		preflight := httptest.NewRecorder()
		router.ServeHTTP(preflight, httptest.NewRequest(http.MethodOptions, tc.path, nil))
		if preflight.Code != http.StatusOK || !strings.Contains(preflight.Header().Get("Allow"), tc.method) {
			t.Fatal("alias did not retain ordinary router preflight")
		}
	}
}
