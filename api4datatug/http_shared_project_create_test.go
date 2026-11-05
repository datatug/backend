package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/strongo/validation"
)

type sharedHTTPAuthority struct {
	issuedAt  time.Time
	err       error
	validated int
}

func (a *sharedHTTPAuthority) PrepareSharedProjectCreate(ctx context.Context, binding facade4datatug.SharedProjectCreateBinding) (facade4datatug.PreparedSharedProjectCreate, error) {
	caller, ok := ctx.(facade.ContextWithUser)
	if !ok || caller.User().GetUserID() != binding.ActorID || binding.ActorID != "user1" {
		return facade4datatug.PreparedSharedProjectCreate{}, errors.New("caller mismatch")
	}
	return facade4datatug.PreparedSharedProjectCreate{Binding: binding, IssuedAt: a.issuedAt, Validator: a}, nil
}

func (a *sharedHTTPAuthority) ValidateSharedProjectCreateInTransaction(_ context.Context, _ dal.ReadwriteTransaction, _ facade4datatug.SharedProjectCreateBinding, _ time.Time) error {
	a.validated++
	return a.err
}

func newSharedHTTPOptions(t *testing.T, db dal.DB, a *sharedHTTPAuthority) SharedProjectRouteOptions {
	t.Helper()
	s, err := facade4datatug.NewSharedProjectService(db, fakeIDs{next: "shared-project"}, a, func() time.Time { return a.issuedAt })
	if err != nil {
		t.Fatal(err)
	}
	return SharedProjectRouteOptions{Service: s}
}

func postShared(handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/v0/datatug/projects/create_shared_project", strings.NewReader(body)))
	return w
}

func TestSharedProjectHTTPVerifiedActorReplayAndErrors(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	stubVerification(t, db)
	a := &sharedHTTPAuthority{issuedAt: time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)}
	h := httpPostCreateSharedProject(newSharedHTTPOptions(t, db, a))
	body := `{"spaceID":"space","commandID":"command","title":"Shared","actorID":"foreign","userIDs":["foreign"],"payerID":"forged"}`
	first := postShared(h, body)
	if first.Code != http.StatusCreated || first.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("response %d %s", first.Code, first.Body.String())
	}
	var ref models4datatug.SharedProjectRef
	if err := json.Unmarshal(first.Body.Bytes(), &ref); err != nil || ref != (models4datatug.SharedProjectRef{StoreID: "firestore", SpaceID: "space", ProjectID: "shared-project"}) {
		t.Fatalf("ref %+v: %v", ref, err)
	}
	r, receipt := models4datatug.NewSharedProjectCreateReceiptRecord("space", "command")
	if err := db.Get(context.Background(), r); err != nil || receipt.ActorID != "user1" {
		t.Fatalf("receipt %+v: %v", receipt, err)
	}
	if replay := postShared(h, body); replay.Code != http.StatusCreated || replay.Body.String() != first.Body.String() || a.validated != 2 {
		t.Fatalf("replay %d %s, validation %d", replay.Code, replay.Body.String(), a.validated)
	}
	if conflict := postShared(h, `{"spaceID":"space","commandID":"command","title":"Changed"}`); conflict.Code != http.StatusConflict {
		t.Fatalf("conflict %d %s", conflict.Code, conflict.Body.String())
	}
	a.err = errors.New("secret internal role failure")
	if denied := postShared(h, body); denied.Code != http.StatusForbidden || strings.Contains(denied.Body.String(), "secret") {
		t.Fatalf("denied %d %s", denied.Code, denied.Body.String())
	}
	for _, unsafe := range []string{`{"spaceID":"../foreign","commandID":"command","title":"T"}`, `{"spaceID":"space","commandID":"","title":"T"}`, `{"spaceID":"space","commandID":"command","title":" "}`, `{"spaceID":"space","commandID":"invalid-intent","title":"T","billingIntent":"unlimited"}`, `not-json`} {
		if rejected := postShared(h, unsafe); rejected.Code != http.StatusBadRequest {
			t.Fatalf("invalid %q: %d", unsafe, rejected.Code)
		}
	}
}

func TestSharedProjectHTTPDisabledAndAuthenticationFailure(t *testing.T) {
	original := verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = original })
	verifyAuthenticatedRequestAndDecodeBody = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions, _ facade.Request) (facade.ContextWithUser, error) {
		t.Fatal("disabled handler attempted authentication")
		return nil, nil
	}
	if w := postShared(httpPostCreateSharedProject(SharedProjectRouteOptions{}), `{}`); w.Code != http.StatusServiceUnavailable {
		t.Fatal(w.Code)
	}
	db := sneatcoretesting.NewMemoryDB()
	a := &sharedHTTPAuthority{issuedAt: time.Now().UTC()}
	h := httpPostCreateSharedProject(newSharedHTTPOptions(t, db, a))
	verifyAuthenticatedRequestAndDecodeBody = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions, _ facade.Request) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("invalid token")
	}
	if w := postShared(h, `{}`); w.Code != http.StatusUnauthorized || a.validated != 0 {
		t.Fatalf("auth %d validations=%d", w.Code, a.validated)
	}
	verifyAuthenticatedRequestAndDecodeBody = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions, _ facade.Request) (facade.ContextWithUser, error) {
		return nil, nil
	}
	if w := postShared(h, `{}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("missing verified context %d", w.Code)
	}
}

func TestSharedProjectRouteOptionsAreAdditiveAndDisabled(t *testing.T) {
	routes := map[string]http.HandlerFunc{}
	RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { routes[method+" "+path] = h }, fakeIDs{}, RouteOptions{})
	for _, path := range []string{
		"POST /v0/datatug/shipping/action",
		"GET /v0/datatug/shipping/source-operations",
		"POST /v0/datatug/shipping/source-operation/open",
		"GET /v0/datatug/shipping/revision",
		"GET /v0/datatug/shipping/publication",
		"GET /v0/datatug/shipping/component",
		"POST /v0/datatug/shipping/component",
		"GET /v0/datatug/dbservers/discovery_refs",
		"GET /v0/datatug/meanings/discovery",
		"GET /v0/datatug/boards/all_boards",
		"GET /v0/datatug/boards/board",
		"GET /v0/datatug/cards/all_cards",
		"GET /v0/datatug/cards/card",
		"POST /v0/datatug/cards/save_card",
		"GET /v0/datatug/entities/all_entities",
		"GET /v0/datatug/entities/entity",
		"GET /v0/datatug/environments/all_environments",
		"GET /v0/datatug/environments/state",
		"POST /v0/datatug/environment/create_environment",
		"POST /v0/datatug/environments/save_order",
		"POST /v0/datatug/environments/operation_status",
		"GET /v0/datatug/projects/lifecycle/review",
		"GET /v0/datatug/projects/lifecycle/catalog",
		"POST /v0/datatug/projects/lifecycle/change",
	} {
		if routes[path] == nil {
			t.Errorf("missing qualified asset read route %s", path)
		}
	}
	// Watch adds 35 protocol resources, each with GET, POST and OPTIONS.
	// Postmortems adds four GET views and two explicit POST commands, and the
	// Work/Watch bridge adds three distinct Work watch routes. The cloud
	// project routes are create_cloud_project and save_connection, and the
	// share-and-join routes are create_invite, join_eligibility, join_project
	// and project_access. Access control adds eighteen dormant protocol routes (plus the agent
	// routes and their five web review aliases),
	// and ordinary metadata discovery adds two guarded GET projections.
	if len(routes) != 119+35*3+cloudProjectRouteCount+4+18+2+3+5+6+3+5 {
		t.Fatalf("routes %+v", routes)
	}
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/v0/datatug/access/decision/activation"},
		{http.MethodPost, "/v0/datatug/access/decision/activation"},
		{http.MethodGet, "/v0/datatug/access/protection"},
		{http.MethodGet, "/v0/datatug/access/requests"},
		{http.MethodPost, "/v0/datatug/access/protection"},
		{http.MethodPost, "/v0/datatug/access/requests"},
		{http.MethodPost, "/v0/datatug/access/resolve"},
		{http.MethodPost, "/v0/datatug/access/read"},
		{http.MethodPost, "/v0/datatug/access/agent/resolve"},
		{http.MethodPost, "/v0/datatug/access/agent/read"},
		{http.MethodPost, "/v0/datatug/access/table/read"},
		{http.MethodPost, "/v0/datatug/access/agent/table/read"},
		{http.MethodPost, "/v0/datatug/access/grants/:id/approve"},
		{http.MethodPost, "/v0/datatug/access/grants/:id/refuse"},
		{http.MethodPost, "/v0/datatug/access/grants/:id/revoke"},
		{http.MethodGet, "/v0/datatug/access/decision/protection"},
		{http.MethodGet, "/v0/datatug/access/decision/requests"},
		{http.MethodPost, "/v0/datatug/access/decision/grants/:id/revoke"},
		{http.MethodPost, "/v0/datatug/access/grants/:id/forward"},
		{http.MethodGet, "/v0/datatug/access/agents"},
		{http.MethodPost, "/v0/datatug/access/agents"},
		{http.MethodPost, "/v0/datatug/access/agents/:id/disable"},
		{http.MethodGet, "/v0/datatug/access/agent-requests"},
		{http.MethodPost, "/v0/datatug/access/agent/requests"},
		{http.MethodPost, "/v0/datatug/access/agent/sessions"},
		{http.MethodPost, "/v0/datatug/access/agent/sessions/:id/refresh"},
		{http.MethodPost, "/v0/datatug/access/agent/sessions/:id/end"},
		{http.MethodGet, "/v0/datatug/access/decision/agents"},
		{http.MethodPost, "/v0/datatug/access/decision/agents"},
		{http.MethodPost, "/v0/datatug/access/decision/agents/:id/disable"},
		{http.MethodGet, "/v0/datatug/access/decision/agent-requests"},
		{http.MethodPost, "/v0/datatug/access/decision/grants/:id/forward"},
	} {
		h := routes[route.method+" "+route.path]
		if h == nil {
			t.Fatalf("missing dormant access route %s %s", route.method, route.path)
		}
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(route.method, strings.ReplaceAll(route.path, ":id", "fixture"), nil))
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "ACCESS_CONTROL_UNAVAILABLE") {
			t.Fatalf("unbound access route %s admitted request: status=%d", route.path, w.Code)
		}
	}
	for _, route := range []string{"GET /v0/datatug/projects/query_activity_context", "POST /v0/datatug/projects/query_activity_report", "POST /v0/datatug/github/oauth/start", "POST /v0/datatug/github/oauth/complete", "POST /v0/datatug/github/oauth/resolve-repository", "GET /v0/datatug/github/oauth/repositories", "GET /v0/datatug/projects/create_project/status", "GET /v0/datatug/github/projects/pending-setups"} {
		if h := routes[route]; h == nil {
			t.Fatalf("missing opt-in route %s", route)
		} else if w := httptest.NewRecorder(); route[:3] == "GET" {
			h(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/projects/query_activity_context", nil))
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unconfigured activity handler status=%d headers=%v", w.Code, w.Header())
			}
		} else {
			h(w, httptest.NewRequest(http.MethodPost, "/v0/datatug/projects/query_activity_report", strings.NewReader(`{}`)))
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unconfigured activity handler status=%d headers=%v", w.Code, w.Header())
			}
		}
	}
	for _, route := range []string{"GET /v0/datatug/work/items", "GET /v0/datatug/work/item", "GET /v0/datatug/work/context", "GET /v0/datatug/work/activity", "GET /v0/datatug/work/artifact-links", "POST /v0/datatug/work/actions", "GET /v0/datatug/work/migration/plan", "POST /v0/datatug/work/migration", "GET /v0/datatug/work/watch-events", "POST /v0/datatug/work/watch-actions", "POST /v0/datatug/work/watch-coordination"} {
		handler := routes[route]
		if handler == nil {
			t.Fatalf("missing Work route %s", route)
		}
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(strings.SplitN(route, " ", 2)[0], strings.SplitN(route, " ", 2)[1], nil))
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unconfigured Work route status=%d", w.Code)
		}
	}
	h := routes["POST /v0/datatug/projects/create_shared_project"]
	if h == nil {
		t.Fatal("missing shared route")
	}
	if w := postShared(h, `{}`); w.Code != http.StatusServiceUnavailable {
		t.Fatal(w.Code)
	}
	if eligibility := routes["GET /v0/datatug/projects/ai_eligibility"]; eligibility == nil {
		t.Fatal("missing shared-project AI eligibility route")
	} else {
		w := httptest.NewRecorder()
		eligibility(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/projects/ai_eligibility?storage=firestore&spaceID=space&project=project", nil))
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unconfigured AI eligibility status=%d headers=%v", w.Code, w.Header())
		}
	}
	if routes["POST /v0/datatug/github/authorization/start"] == nil || routes["POST /v0/datatug/github/authorization/complete"] == nil || routes["GET /v0/datatug/github/repositories"] == nil {
		t.Fatalf("missing additive GitHub authorization routes: %+v", routes)
	}
	if branches := routes["GET /v0/datatug/projects/branches"]; branches == nil {
		t.Fatal("missing GitHub project branch discovery route")
	} else {
		w := httptest.NewRecorder()
		branches(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/projects/branches?storage=github.com&project=repo@owner@datatug", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("unconfigured branch discovery status=%d", w.Code)
		}
	}
	for _, route := range []string{"POST /v0/datatug/github/authorization/start", "POST /v0/datatug/github/authorization/complete", "GET /v0/datatug/github/repositories"} {
		w := httptest.NewRecorder()
		routes[route](w, httptest.NewRequest(http.MethodGet, "/", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("unconfigured %s route status=%d", route, w.Code)
		}
	}
	for _, field := range []CreateSharedProjectRequest{{SpaceID: "../bad", CommandID: "command", Title: "T"}, {SpaceID: "space", CommandID: "command", Title: "", BillingIntent: "space_business"}, {SpaceID: "space", CommandID: "command", Title: "T", BillingIntent: "unlimited"}} {
		if err := field.Validate(); !validation.IsBadRequestError(err) {
			t.Fatalf("validation is not a client error: %v", err)
		}
	}
	if err := (CreateSharedProjectRequest{SpaceID: "space", CommandID: "command", Title: "Business", BillingIntent: facade4datatug.BillingIntentSpaceBusiness}).Validate(); err != nil {
		t.Fatalf("supported Business billing intent rejected: %v", err)
	}
}
