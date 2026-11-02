package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

// apiGuardSpaceAccessPort is a controlled spaceAccessRouteService. It records
// the exact actor/reference the handler forwards so denial tests can also prove
// that no side effect was dispatched.
type apiGuardSpaceAccessPort struct {
	// fakeSharedProjectQueryService supplies the unrelated shared-query portion
	// of the mounted route service so the space-access port still satisfies the
	// full SharedProjectQueryRouteService interface.
	*fakeSharedProjectQueryService
	preview  m.SpaceAccessPreview
	commit   m.SpaceAccessCommit
	view     m.SpaceAccessView
	err      error
	calls    []string
	gotActor string
	gotRef   m.TeamProjectRef
}

func (p *apiGuardSpaceAccessPort) PreviewSpaceAccess(_ context.Context, actor string, request m.SpaceAccessRequest) (m.SpaceAccessPreview, error) {
	p.calls = append(p.calls, "preview")
	p.gotActor, p.gotRef = actor, request.ProjectRef
	return p.preview, p.err
}

func (p *apiGuardSpaceAccessPort) CommitSpaceAccess(_ facade.ContextWithUser, actor string, ref m.TeamProjectRef, previewID, operationID string) (m.SpaceAccessCommit, error) {
	p.calls = append(p.calls, "commit:"+previewID+":"+operationID)
	p.gotActor, p.gotRef = actor, ref
	return p.commit, p.err
}

func (p *apiGuardSpaceAccessPort) ReadSpaceAccess(_ context.Context, actor string, ref m.TeamProjectRef) (m.SpaceAccessView, error) {
	p.calls = append(p.calls, "read")
	p.gotActor, p.gotRef = actor, ref
	return p.view, p.err
}

// apiGuardAdmitSpaceAccessPort adds only the optional admit operation port.
type apiGuardAdmitSpaceAccessPort struct {
	*apiGuardSpaceAccessPort
	state string
}

func (p *apiGuardAdmitSpaceAccessPort) AdmitSpaceAccess(_ facade.ContextWithUser, actor string, ref m.TeamProjectRef, grantee string) (string, error) {
	p.calls = append(p.calls, "admit:"+grantee)
	p.gotActor, p.gotRef = actor, ref
	return p.state, p.err
}

// apiGuardNilUserContext models an authenticated seam that returns a context
// whose User() is nil. The production handler must still fail closed with 401.
type apiGuardNilUserContext struct{ context.Context }

func (apiGuardNilUserContext) User() facade.UserContext        { return nil }
func (apiGuardNilUserContext) Analytics() facade.UserAnalytics { return nil }

func apiGuardInstallSpaceAccessSeams(t *testing.T, ctx facade.ContextWithUser) {
	t.Helper()
	oldGet, oldDecode := verifyAuthenticatedRequest, verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() {
		verifyAuthenticatedRequest, verifyAuthenticatedRequestAndDecodeBody = oldGet, oldDecode
	})
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return ctx, nil
	}
	verifyAuthenticatedRequestAndDecodeBody = func(w http.ResponseWriter, r *http.Request, _ verify.RequestOptions, body facade.Request) (facade.ContextWithUser, error) {
		if err := json.NewDecoder(r.Body).Decode(body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return nil, err
		}
		if err := body.Validate(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return nil, err
		}
		return ctx, nil
	}
}

func apiGuardSpaceAccessActorContext(actor string) facade.ContextWithUser {
	return facade.NewContextWithUser(context.Background(), facade.NewUserContext(actor))
}

func apiGuardAssertErrorResponse(t *testing.T, w *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if w.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, wantStatus, w.Body.String())
	}
	if cache := w.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cache)
	}
	if wantCode == "" {
		return
	}
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error body %q: %v", w.Body.String(), err)
	}
	if payload.Error.Code != wantCode {
		t.Fatalf("error code = %q, want %q; body=%s", payload.Error.Code, wantCode, w.Body.String())
	}
}

func apiGuardTarget(target string) string {
	if target == "" {
		return "/"
	}
	return target
}

func TestSpaceAccessGuardCoverageHTTPBodyValidation(t *testing.T) {
	if err := (&spaceAccessHTTP{}).Validate(); err == nil {
		t.Fatal("empty expectedActor accepted")
	}
	if err := (&spaceAccessHTTP{ExpectedActor: "actor"}).Validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	for _, body := range []string{
		`{"expectedActor":"actor","expectedActor":"other"}`,
		`{"expectedActor":"actor","projectRef":{"storeId":"firestore","storeId":"github.com","projectId":"p"}}`,
		`{"expectedActor":"actor","projectRef":{"storeId":"firestore","projectId":"p","spaceID":"space"},"granteeSpaceID":"space","intent":"set_roles","roles":["viewer"],"roles":["owner"]}`,
		`{"expectedActor":"actor","unknownField":true}`,
		`{"expectedActor":"actor"} {}`,
		`{"expectedActor":"actor"`,
	} {
		var request spaceAccessHTTP
		if err := request.UnmarshalJSON([]byte(body)); err == nil {
			t.Fatalf("accepted invalid body %s", body)
		}
	}
}

func TestSpaceAccessGuardCoverageHTTPNilPortsFailClosed(t *testing.T) {
	stub := &apiGuardSpaceAccessPort{view: m.SpaceAccessView{}}
	for _, test := range []struct {
		name   string
		op     string
		port   SharedProjectQueryRouteService
		method string
		body   string
	}{
		{name: "preview nil service", op: "preview", method: http.MethodPost, body: `{"expectedActor":"actor"}`},
		{name: "commit nil service", op: "commit", method: http.MethodPost, body: `{"expectedActor":"actor"}`},
		{name: "read nil service GET", op: "read", method: http.MethodGet, body: ""},
		{name: "read nil service POST", op: "read", method: http.MethodPost, body: `{"expectedActor":"actor"}`},
		{name: "admit nil service", op: "admit", method: http.MethodPost, body: `{"expectedActor":"actor"}`},
		{name: "admit nil admit port", op: "admit", port: stub, method: http.MethodPost, body: `{"expectedActor":"actor"}`},
		{name: "nil service before malformed body", op: "preview", method: http.MethodPost, body: `{not-json`},
	} {
		t.Run(test.name, func(t *testing.T) {
			apiGuardInstallSpaceAccessSeams(t, apiGuardSpaceAccessActorContext("actor"))
			options := RouteOptions{}
			if test.port != nil {
				options.SharedProjectQueries.Service = test.port
			}
			w := httptest.NewRecorder()
			httpSpaceAccess(options, test.op)(w, httptest.NewRequest(test.method, "/v0/datatug/projects/space_access", strings.NewReader(test.body)))
			apiGuardAssertErrorResponse(t, w, http.StatusServiceUnavailable, "unavailable")
		})
	}
	if len(stub.calls) != 0 {
		t.Fatalf("unreachable port was called: %v", stub.calls)
	}
}

func TestSpaceAccessGuardCoverageHTTPStrictQuery(t *testing.T) {
	port := &apiGuardSpaceAccessPort{view: m.SpaceAccessView{CanManage: true, ProjectRef: m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "project"}}}
	apiGuardInstallSpaceAccessSeams(t, apiGuardSpaceAccessActorContext("actor"))
	handler := httpSpaceAccess(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: port}}, "read")
	for _, test := range []struct {
		name   string
		target string
		status int
		code   string
	}{
		{name: "canonical query", target: "/v0/datatug/projects/space_access?expectedActor=actor&storeId=firestore&spaceID=space&projectId=project", status: http.StatusOK},
		{name: "unknown query key", target: "/?expectedActor=actor&extra=1", status: http.StatusBadRequest, code: "invalid_request"},
		{name: "duplicate expectedActor", target: "/?expectedActor=actor&expectedActor=other&storeId=firestore&spaceID=space&projectId=project", status: http.StatusBadRequest, code: "invalid_request"},
		{name: "duplicate storeId", target: "/?expectedActor=actor&storeId=firestore&storeId=github.com&spaceID=space&projectId=project", status: http.StatusBadRequest, code: "invalid_request"},
		{name: "duplicate projectId", target: "/?expectedActor=actor&storeId=firestore&spaceID=space&projectId=a&projectId=b", status: http.StatusBadRequest, code: "invalid_request"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler(w, httptest.NewRequest(http.MethodGet, test.target, nil))
			if test.status == http.StatusOK {
				if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("canonical GET status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
				}
				var view m.SpaceAccessView
				if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
					t.Fatal(err)
				}
				if !view.CanManage || view.ProjectRef != (m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "project"}) {
					t.Fatalf("canonical GET projection changed: %+v", view)
				}
				if port.gotActor != "actor" || port.gotRef != (m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "project"}) {
					t.Fatalf("dispatch actor=%q ref=%+v", port.gotActor, port.gotRef)
				}
				return
			}
			apiGuardAssertErrorResponse(t, w, test.status, test.code)
		})
	}
}

func TestSpaceAccessGuardCoverageHTTPActorRefAndSessionDenials(t *testing.T) {
	port := &apiGuardSpaceAccessPort{view: m.SpaceAccessView{}}
	for _, test := range []struct {
		name   string
		method string
		target string
		body   string
		status int
		code   string
	}{
		{name: "POST actor mismatch", method: http.MethodPost, body: `{"expectedActor":"other","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"project"}}`, status: http.StatusConflict, code: "actor_changed"},
		{name: "GET actor mismatch", method: http.MethodGet, target: "/?expectedActor=other&storeId=firestore&spaceID=space&projectId=project", status: http.StatusConflict, code: "actor_changed"},
		{name: "invalid ref store", method: http.MethodPost, body: `{"expectedActor":"actor","projectRef":{"storeId":"machine","projectId":"project","projectApi":"local"}}`, status: http.StatusBadRequest, code: "unsupported_ref"},
		{name: "missing space", method: http.MethodPost, body: `{"expectedActor":"actor","projectRef":{"storeId":"firestore","projectId":"project"}}`, status: http.StatusBadRequest, code: "unsupported_ref"},
		{name: "github store unsupported", method: http.MethodPost, body: `{"expectedActor":"actor","projectRef":{"storeId":"github.com","projectId":"repo@owner@datatug","branch":"main"}}`, status: http.StatusBadRequest, code: "unsupported_ref"},
	} {
		t.Run(test.name, func(t *testing.T) {
			apiGuardInstallSpaceAccessSeams(t, apiGuardSpaceAccessActorContext("actor"))
			w := httptest.NewRecorder()
			request := httptest.NewRequest(test.method, apiGuardTarget(test.target), strings.NewReader(test.body))
			httpSpaceAccess(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: port}}, "read")(w, request)
			apiGuardAssertErrorResponse(t, w, test.status, test.code)
		})
	}
	// Session denials: nil verified context, nil User(), and an empty user ID.
	for _, test := range []struct {
		name string
		ctx  facade.ContextWithUser
	}{
		{name: "nil context", ctx: nil},
		{name: "nil user", ctx: apiGuardNilUserContext{Context: context.Background()}},
		{name: "empty user ID", ctx: emptyUserContext()},
	} {
		t.Run(test.name, func(t *testing.T) {
			apiGuardInstallSpaceAccessSeams(t, test.ctx)
			w := httptest.NewRecorder()
			httpSpaceAccess(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: port}}, "read")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"expectedActor":"actor","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"project"}}`)))
			apiGuardAssertErrorResponse(t, w, http.StatusUnauthorized, "unauthorized")
		})
	}
	if len(port.calls) != 0 {
		t.Fatalf("denied request reached the port: %v", port.calls)
	}
}

func TestSpaceAccessGuardCoverageHTTPErrorMapping(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{name: "remote denied", err: &facade4datatug.SpaceAccessError{Code: "denied"}, status: http.StatusForbidden, code: "denied"},
		{name: "unsupported ref", err: &facade4datatug.SpaceAccessError{Code: "unsupported_ref"}, status: http.StatusBadRequest, code: "unsupported_ref"},
		{name: "conflict", err: &facade4datatug.SpaceAccessError{Code: "conflict"}, status: http.StatusConflict, code: "conflict"},
		{name: "expired", err: &facade4datatug.SpaceAccessError{Code: "expired"}, status: http.StatusConflict, code: "expired"},
		{name: "capacity exceeded", err: &facade4datatug.SpaceAccessError{Code: "capacity_exceeded"}, status: http.StatusConflict, code: "capacity_exceeded"},
		{name: "grant map limit", err: &facade4datatug.SpaceAccessError{Code: "grant_map_limit"}, status: http.StatusConflict, code: "grant_map_limit"},
		{name: "cohort too large", err: &facade4datatug.SpaceAccessError{Code: "cohort_too_large"}, status: http.StatusConflict, code: "cohort_too_large"},
		{name: "readmission required", err: &facade4datatug.SpaceAccessError{Code: "readmission_required"}, status: http.StatusConflict, code: "readmission_required"},
		{name: "typed assignment required", err: &facade4datatug.SpaceAccessError{Code: "typed_assignment_required"}, status: http.StatusConflict, code: "typed_assignment_required"},
		{name: "membership unavailable", err: &facade4datatug.SpaceAccessError{Code: "membership_unavailable"}, status: http.StatusServiceUnavailable, code: "membership_unavailable"},
		{name: "entitlement unavailable", err: &facade4datatug.SpaceAccessError{Code: "entitlement_unavailable"}, status: http.StatusServiceUnavailable, code: "entitlement_unavailable"},
		{name: "recovery unavailable", err: &facade4datatug.SpaceAccessError{Code: "recovery_unavailable"}, status: http.StatusServiceUnavailable, code: "recovery_unavailable"},
		{name: "unknown space access code", err: &facade4datatug.SpaceAccessError{Code: "validation"}, status: http.StatusServiceUnavailable, code: "validation"},
		{name: "plain error", err: errors.New("private detail"), status: http.StatusServiceUnavailable, code: "unavailable"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			port := &apiGuardSpaceAccessPort{err: test.err}
			apiGuardInstallSpaceAccessSeams(t, apiGuardSpaceAccessActorContext("actor"))
			w := httptest.NewRecorder()
			httpSpaceAccess(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: port}}, "read")(w, httptest.NewRequest(http.MethodGet, "/?expectedActor=actor&storeId=firestore&spaceID=space&projectId=project", nil))
			apiGuardAssertErrorResponse(t, w, test.status, test.code)
			if strings.Contains(w.Body.String(), "private detail") {
				t.Fatalf("internal detail leaked: %s", w.Body.String())
			}
			if len(port.calls) != 1 {
				t.Fatalf("service calls = %v, want exactly one read", port.calls)
			}
		})
	}
}

func TestSpaceAccessGuardCoverageHTTPPositiveProjection(t *testing.T) {
	ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "project"}
	port := &apiGuardSpaceAccessPort{
		view:    m.SpaceAccessView{ProjectRef: ref, Spaces: map[string]m.SpaceAccessGrant{"grantee": {Roles: []string{"viewer"}, Generation: 7}}, CanManage: true},
		preview: m.SpaceAccessPreview{PreviewID: "preview-1", GranteeSpaceID: "grantee", Roles: []string{"viewer"}, Intent: m.SpaceAccessSetRoles},
		commit:  m.SpaceAccessCommit{GranteeSpaceID: "grantee", Generation: 7, Revision: 3, AuditReceipt: "receipt"},
	}
	admit := &apiGuardAdmitSpaceAccessPort{apiGuardSpaceAccessPort: port, state: "admitted"}
	apiGuardInstallSpaceAccessSeams(t, apiGuardSpaceAccessActorContext("actor"))

	t.Run("read", func(t *testing.T) {
		w := httptest.NewRecorder()
		httpSpaceAccess(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: port}}, "read")(w, httptest.NewRequest(http.MethodGet, "/?expectedActor=actor&storeId=firestore&spaceID=space&projectId=project", nil))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("read status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
		}
		var view m.SpaceAccessView
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		if !view.CanManage || view.ProjectRef != ref || len(view.Spaces["grantee"].Roles) != 1 || view.Spaces["grantee"].Roles[0] != "viewer" || view.Spaces["grantee"].Generation != 7 {
			t.Fatalf("read projection changed: %+v", view)
		}
	})
	t.Run("preview", func(t *testing.T) {
		w := httptest.NewRecorder()
		body := `{"expectedActor":"actor","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"project"},"granteeSpaceID":"grantee","intent":"set_roles","roles":["viewer"]}`
		httpSpaceAccess(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: port}}, "preview")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("preview status=%d body=%s", w.Code, w.Body.String())
		}
		var preview m.SpaceAccessPreview
		if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
			t.Fatal(err)
		}
		if preview.PreviewID != "preview-1" || preview.GranteeSpaceID != "grantee" || preview.Intent != m.SpaceAccessSetRoles {
			t.Fatalf("preview projection changed: %+v", preview)
		}
	})
	t.Run("commit", func(t *testing.T) {
		w := httptest.NewRecorder()
		body := `{"expectedActor":"actor","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"project"},"previewID":"preview-1","operationID":"op-1"}`
		httpSpaceAccess(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: port}}, "commit")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("commit status=%d body=%s", w.Code, w.Body.String())
		}
		var commit m.SpaceAccessCommit
		if err := json.Unmarshal(w.Body.Bytes(), &commit); err != nil {
			t.Fatal(err)
		}
		if commit.Generation != 7 || commit.Revision != 3 || commit.AuditReceipt != "receipt" {
			t.Fatalf("commit projection changed: %+v", commit)
		}
	})
	t.Run("admit", func(t *testing.T) {
		w := httptest.NewRecorder()
		body := `{"expectedActor":"actor","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"project"},"granteeSpaceID":"grantee"}`
		httpSpaceAccess(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: admit}}, "admit")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != http.StatusOK || w.Body.String() != "{\"state\":\"admitted\"}\n" {
			t.Fatalf("admit status=%d body=%q", w.Code, w.Body.String())
		}
	})
	if port.gotActor != "actor" || port.gotRef != ref {
		t.Fatalf("last dispatch actor=%q ref=%+v", port.gotActor, port.gotRef)
	}
}
