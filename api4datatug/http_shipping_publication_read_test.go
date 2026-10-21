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

type publicationReadHTTPFixture struct {
	shippingRouteFixture
	state models4datatug.ShippingPublicationState
}

func (f *publicationReadHTTPFixture) ReadShippingPublication(_ context.Context, actor, space, project, source, environment string) (models4datatug.ShippingPublicationState, error) {
	f.calls++
	f.actor = actor
	if space != "s" || project != "p" || source != models4datatug.ShippingSourceID || environment != "demo" {
		return models4datatug.ShippingPublicationState{}, facade4datatug.ErrDetectiveInvalid
	}
	return f.state, f.err
}
func TestShippingPublicationGETRealVerifierCurrentMetadata(t *testing.T) {
	shippingRealHTTPToken(t)
	url := "/?storage=firestore&spaceID=s&project=p&sourceId=shipping-working-copy&environment=demo"
	for _, tc := range []struct {
		name, url string
		auth      bool
		state     models4datatug.ShippingPublicationState
		err       error
		status    int
		body      string
	}{
		{name: "absent", url: url, auth: true, status: 200, body: `{"exists":false}`},
		{name: "disabled", url: url, auth: true, status: 200, state: models4datatug.ShippingPublicationState{Exists: true, Publication: &models4datatug.ShippingPublicationStatus{Revision: 2}}, body: `{"exists":true,"publication":{"revision":2,"enabled":false}}`},
		{name: "revoked conditional", url: url, auth: true, err: facade4datatug.ErrDetectiveUnauthorized, status: 403},
		{name: "unavailable", url: url, auth: true, err: facade4datatug.ErrDetectiveUnavailable, status: 503},
		{name: "signed out", url: url, status: 401},
		{name: "unknown", url: url + "&actor=foreign", auth: true, status: 400},
		{name: "duplicate", url: url + "&environment=other", auth: true, status: 400},
		{name: "missing source", url: strings.Replace(url, "&sourceId=shipping-working-copy", "", 1), auth: true, status: 400},
		{name: "missing environment", url: strings.Replace(url, "&environment=demo", "", 1), auth: true, status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &publicationReadHTTPFixture{state: tc.state}
			f.err = tc.err
			req := httptest.NewRequest("GET", tc.url, nil)
			if tc.auth {
				req.Header.Set("Authorization", "Bearer verified")
			}
			req.Header.Set("If-None-Match", `"old"`)
			w := httptest.NewRecorder()
			httpGetShippingPublication(ShippingRouteOptions{Service: f})(w, req)
			if w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if tc.body != "" && strings.TrimSpace(w.Body.String()) != tc.body {
				t.Fatalf("%s", w.Body)
			}
			if tc.status == 200 || tc.err != nil {
				if f.calls != 1 || f.actor != "actual-actor" {
					t.Fatal("current verifier identity missing")
				}
			} else if f.calls != 0 {
				t.Fatal("invalid request reached service")
			}
		})
	}
	w := httptest.NewRecorder()
	httpGetShippingPublication(ShippingRouteOptions{})(w, httptest.NewRequest(http.MethodGet, url, nil))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
}

func TestShippingPublicationGETRejectsEmptyVerifiedActor(t *testing.T) {
	old := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = old })
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	f := &publicationReadHTTPFixture{}
	w := httptest.NewRecorder()
	httpGetShippingPublication(ShippingRouteOptions{Service: f})(w, httptest.NewRequest("GET", "/?storage=firestore&spaceID=s&project=p&sourceId=shipping-working-copy&environment=demo", nil))
	if w.Code != 403 || f.calls != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
