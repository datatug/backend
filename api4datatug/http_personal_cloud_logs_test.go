package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

type personalVerifierFake struct {
	identity   logs.Identity
	err        error
	management bool
}

func (v *personalVerifierFake) VerifyPersonalCloudLogCaller(_ context.Context, _ *http.Request, management bool) (logs.Identity, error) {
	v.management = management
	return v.identity, v.err
}

type personalRegistryFake struct {
	completion logs.Completion
	logs.Registry
	pending    logs.Pending
	grant      logs.Grant
	connection logs.Connection
	consumed   bool
}

func (r *personalRegistryFake) SavePending(_ context.Context, p logs.Pending) error {
	r.pending = p
	return nil
}
func (r *personalRegistryFake) ConsumePending(_ context.Context, hash string, now time.Time) (logs.Pending, error) {
	if r.consumed || r.pending.StateHash != hash || !r.pending.ExpiresAt.After(now) {
		return logs.Pending{}, logs.ErrUnauthorized
	}
	r.consumed = true
	return r.pending, nil
}

func (r *personalRegistryFake) List(_ context.Context, _ string) (logs.Listing, error) {
	return logs.Listing{Grants: []logs.GrantInfo{}, Connections: []logs.Connection{}}, nil
}
func (r *personalRegistryFake) GetGrant(_ context.Context, uid, id string) (logs.Grant, error) {
	if r.grant.UID != uid || r.grant.ID != id {
		return logs.Grant{}, logs.ErrNotFound
	}
	return r.grant, nil
}
func (r *personalRegistryFake) CreateConnection(_ context.Context, c logs.Connection) error {
	r.connection = c
	return nil
}
func (r *personalRegistryFake) GetConnection(_ context.Context, uid, id string) (logs.Connection, error) {
	if r.connection.UID != uid || r.connection.ID != id {
		return logs.Connection{}, logs.ErrNotFound
	}
	return r.connection, nil
}
func (r *personalRegistryFake) RemoveConnection(_ context.Context, uid, id string) error {
	if r.connection.UID != uid || r.connection.ID != id {
		return logs.ErrNotFound
	}
	r.connection.Active = false
	return nil
}
func (r *personalRegistryFake) BeginDisconnect(_ context.Context, uid, id string, _ time.Time) (logs.Grant, error) {
	if r.grant.UID != uid || r.grant.ID != id {
		return logs.Grant{}, logs.ErrNotFound
	}
	r.grant.State = logs.Revoking
	r.connection.Active = false
	return r.grant, nil
}

type personalOAuthFake struct{ start logs.Authorization }

func (o *personalOAuthFake) AuthorizationURL(a logs.Authorization) (string, error) {
	o.start = a
	return "https://accounts.google.com/consent", nil
}
func (o *personalOAuthFake) Exchange(_ context.Context, _ logs.Exchange) (logs.GoogleIdentity, error) {
	return logs.GoogleIdentity{Subject: "sub", Email: "test@example.test", RefreshToken: "private-refresh-token"}, nil
}

type personalPortsFake struct{}

func (personalPortsFake) Seal(context.Context, logs.Grant, string) ([]byte, error) {
	return []byte("ciphertext"), nil
}
func (personalPortsFake) Acquire(ctx context.Context, _ logs.Grant, _ *logs.Connection) (context.Context, func(), error) {
	return ctx, func() {}, nil
}
func (personalPortsFake) Cleanup(context.Context, logs.Grant) (bool, error) {
	panic("disconnect must enqueue cleanup without calling provider operations")
}
func (personalPortsFake) Probe(context.Context, logs.Grant, logs.Connection) error { return nil }
func (personalPortsFake) Query(context.Context, logs.Grant, logs.Connection, logs.Query) (logs.Result, error) {
	return logs.Result{Entries: []logs.Entry{{Message: "synthetic"}}}, nil
}
func personalOptions(t *testing.T) (PersonalCloudLogRouteOptions, *personalRegistryFake, *personalOAuthFake) {
	t.Helper()
	registry := &personalRegistryFake{}
	oauth := &personalOAuthFake{}
	ports := personalPortsFake{}
	service, err := logs.New(logs.Config{OAuthProject: "isolated", RedirectURI: "https://api.example.test/callback", Registry: registry, OAuth: oauth, Vault: ports, Operations: ports, Reader: ports})
	if err != nil {
		t.Fatal(err)
	}
	return PersonalCloudLogRouteOptions{Service: service, Verifier: &personalVerifierFake{identity: logs.Identity{UID: "owner", Browser: true}}, MutationAllowed: func(r *http.Request) bool { return r.Header.Get("Origin") == "https://app.example.test" }, Admit: func(context.Context, string) (func(), error) { return func() {}, nil }, FrontendURL: "https://app.example.test/my/cloud-logs"}, registry, oauth
}
func personalRequest(t *testing.T, o PersonalCloudLogRouteOptions, action, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "https://api.example.test/", strings.NewReader(body))
	r.Header.Set("Origin", "https://app.example.test")
	w := httptest.NewRecorder()
	o.handler(action, action != "query")(w, r)
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing no-store")
	}
	return w
}

func TestPersonalCloudRoutesOAuthReceiptAndCallback(t *testing.T) {
	o, registry, oauth := personalOptions(t)
	w := personalRequest(t, o, "start", "POST", "{}")
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var start logs.AuthorizationStart
	if err := json.Unmarshal(w.Body.Bytes(), &start); err != nil {
		t.Fatal(err)
	}
	if len(w.Result().Cookies()) != 0 || start.FinishKey == "" {
		t.Fatal("cross-site cookie dependency or missing proof")
	}
	r := httptest.NewRequest("GET", "https://api.example.test/callback?state="+oauth.start.State+"&code=private-code", nil)
	w = httptest.NewRecorder()
	o.callback(w, r)
	location, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	receipt := location.Query().Get("receipt")
	if w.Code != 303 || location.Query().Get("googleLogs") != "complete" || receipt == "" {
		t.Fatal(w.Header())
	}
	if !registry.consumed || registry.grant.UID != "" {
		t.Fatal("callback must not claim grant")
	}
	if strings.Contains(w.Body.String(), "private-") || strings.Contains(w.Header().Get("Location"), oauth.start.State) {
		t.Fatal("callback disclosed code/state")
	}
	w = personalRequest(t, o, "finish", "POST", `{"receipt":"`+receipt+`","finishKey":"`+start.FinishKey+`"}`)
	if w.Code != 200 || registry.grant.UID != "owner" {
		t.Fatal(w.Body.String())
	}
	w = httptest.NewRecorder()
	o.callback(w, r)
	if got := w.Header().Get("Location"); !strings.HasSuffix(got, "=failed") {
		t.Fatal("state replay accepted")
	}
	w = personalRequest(t, o, "finish", "POST", `{"receipt":"`+receipt+`","finishKey":"`+start.FinishKey+`"}`)
	if w.Code != 401 {
		t.Fatal("receipt replay accepted")
	}
}

func TestPersonalCloudRoutesStrictBoundaryAndSanitizedErrors(t *testing.T) {
	o, _, _ := personalOptions(t)
	for _, test := range []struct{ action, body string }{{"start", `{"uid":"victim"}`}, {"start", `{} {}`}, {"start", `{"unknown":"x"}`}, {"start", `{"grantId":"known-but-inapplicable"}`}, {"create", `{"grantId":"g","projectId":"p"}`}, {"remove", `{"connectionId":"c","projectId":"override"}`}, {"query", `{"connectionId":"c","logViewId":"override"}`}, {"query", `{"connectionId":"c","sql":"select *"}`}, {"disconnect", `{"grantId":"g","confirm":false}`}, {"start", strings.Repeat(" ", 16<<10) + "{}"}} {
		if w := personalRequest(t, o, test.action, "POST", test.body); w.Code != 400 {
			t.Fatalf("%s: %d %s", test.body, w.Code, w.Body.String())
		}
	}
	if w := personalRequest(t, o, "list", "POST", "{}"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := personalRequest(t, o, "start", "GET", ""); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := personalRequest(t, PersonalCloudLogRouteOptions{}, "start", "POST", "{}"); w.Code != 503 {
		t.Fatal(w.Code)
	}
	verifier := o.Verifier.(*personalVerifierFake)
	verifier.identity.Browser = false
	if w := personalRequest(t, o, "start", "POST", "{}"); w.Code != 401 {
		t.Fatal("CLI management allowed")
	}
	verifier.identity.Browser = true
	o.MutationAllowed = func(*http.Request) bool { return false }
	if w := personalRequest(t, o, "start", "POST", "{}"); w.Code != 403 {
		t.Fatal("origin accepted")
	}
	o.MutationAllowed = func(*http.Request) bool { return true }
	o.Admit = func(context.Context, string) (func(), error) { return nil, logs.ErrThrottled }
	if w := personalRequest(t, o, "list", "GET", ""); w.Code != 429 {
		t.Fatal(w.Code)
	}
	for _, err := range []error{logs.ErrInvalid, logs.ErrUnauthorized, logs.ErrNotFound, logs.ErrConflict, logs.ErrExpired, logs.ErrDenied, logs.ErrThrottled, errors.New("provider secret=private-refresh-token")} {
		w := httptest.NewRecorder()
		personalCloudLogError(w, err)
		if strings.Contains(w.Body.String(), "private-refresh-token") {
			t.Fatal("provider detail leaked")
		}
	}
}

func TestPersonalCloudRoutesRoundtripAndRegistration(t *testing.T) {
	o, registry, _ := personalOptions(t)
	registry.grant = logs.Grant{ID: "g", UID: "owner", State: logs.Active, Generation: "generation"}
	routes := map[string]http.HandlerFunc{}
	RegisterPersonalCloudLogRoutes(func(method, path string, h http.HandlerFunc) { routes[method+" "+path] = h }, o)
	if len(routes) != 8 || routes["POST "+PersonalCloudLogConnectionsPath+"/query"] == nil {
		t.Fatal("route contract changed")
	}
	if w := personalRequest(t, o, "list", "GET", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"grants":[]`) {
		t.Fatal(w.Body.String())
	}
	w := personalRequest(t, o, "create", "POST", `{"grantId":"g","projectId":"my-project","logViewId":"projects/my-project/locations/global/buckets/_Default/views/app"}`)
	if w.Code != 200 || registry.connection.UID != "owner" {
		t.Fatal(w.Body.String())
	}
	body := `{"connectionId":"` + registry.connection.ID + `","from":"2026-10-19T00:00:00Z","to":"2026-10-19T01:00:00Z"}`
	w = personalRequest(t, o, "query", "POST", body)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "synthetic") {
		t.Fatal(w.Body.String())
	}
	if o.Verifier.(*personalVerifierFake).management {
		t.Fatal("query classified management")
	}
	w = personalRequest(t, o, "remove", "POST", `{"connectionId":"`+registry.connection.ID+`"}`)
	if w.Code != 200 || registry.connection.Active {
		t.Fatal(w.Body.String())
	}
	w = personalRequest(t, o, "disconnect", "POST", `{"grantId":"g","confirm":true}`)
	if w.Code != 200 || registry.grant.State != logs.Revoking || !strings.Contains(w.Body.String(), `"state":"revocation_pending"`) || strings.Contains(w.Body.String(), "revocationConfirmed") {
		t.Fatal(w.Body.String())
	}
	w = personalRequest(t, o, "query", "POST", body)
	if w.Code != 404 {
		t.Fatal(w.Body.String())
	}
}

func (r *personalRegistryFake) SaveCompletion(_ context.Context, c logs.Completion) error {
	r.completion = c
	return nil
}
func (r *personalRegistryFake) ActivateCompletion(_ context.Context, uid, receipt, key, project string, now time.Time) (logs.Grant, error) {
	c := r.completion
	if c.ReceiptHash != receipt || c.FinishKeyHash != key || c.Grant.UID != uid || c.Grant.OAuthProject != project || c.Grant.State != logs.Active || !c.ExpiresAt.After(now) {
		return logs.Grant{}, logs.ErrUnauthorized
	}
	r.completion = logs.Completion{}
	r.grant = c.Grant
	return c.Grant, nil
}

func TestPersonalCloudUnsupportedQueryResponse(t *testing.T) {
	w := httptest.NewRecorder()
	personalCloudLogError(w, logs.ErrUnsupported)
	if w.Code != http.StatusUnprocessableEntity || w.Body.String() != "{\"error\":\"unsupported_query\"}\n" {
		t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
	}
}
