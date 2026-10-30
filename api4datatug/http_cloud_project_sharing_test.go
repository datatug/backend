// Copyright 2026 Sneat.co
package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type fakeCloudSharingService struct {
	err     error
	invite  facade4datatug.CloudProjectInviteCommand
	join    facade4datatug.CloudProjectJoinCommand
	actorID string
}

func (s *fakeCloudSharingService) CreateCloudProjectInvite(ctx facade.ContextWithUser, c facade4datatug.CloudProjectInviteCommand) (facade4datatug.CloudProjectInviteResult, error) {
	s.invite, s.actorID = c, ctx.User().GetUserID()
	return facade4datatug.CloudProjectInviteResult{InviteID: "inv1", Pin: "4321", JoinURL: "https://datatug.app/join/group?id=inv1&project=p#pin=4321"}, s.err
}
func (s *fakeCloudSharingService) CloudProjectJoinEligibility(_ context.Context, actor string, c facade4datatug.CloudProjectJoinCommand) (facade4datatug.CloudProjectJoinEligibility, error) {
	s.join, s.actorID = c, actor
	return facade4datatug.CloudProjectJoinEligibility{Allowed: true, Basis: "joiner_pro", Title: "T"}, s.err
}
func (s *fakeCloudSharingService) JoinCloudProject(ctx facade.ContextWithUser, c facade4datatug.CloudProjectJoinCommand) (facade4datatug.CloudProjectJoinResult, error) {
	s.join, s.actorID = c, ctx.User().GetUserID()
	return facade4datatug.CloudProjectJoinResult{SpaceID: c.SpaceID, ProjectID: c.ProjectID, Role: "viewer"}, s.err
}
func (s *fakeCloudSharingService) ReadCloudProjectAccess(_ context.Context, actor, _, _ string) (facade4datatug.CloudProjectAccess, error) {
	s.actorID = actor
	return facade4datatug.CloudProjectAccess{You: "owner"}, s.err
}

func authenticateCloudSharing(t *testing.T, user string, decodeErr error) {
	t.Helper()
	origDecode, origVerify := verifyAuthenticatedRequestAndDecodeBody, verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody, verifyAuthenticatedRequest = origDecode, origVerify })
	verifyAuthenticatedRequestAndDecodeBody = func(w http.ResponseWriter, r *http.Request, _ verify.RequestOptions, request facade.Request) (facade.ContextWithUser, error) {
		if decodeErr != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return nil, decodeErr
		}
		switch body := request.(type) {
		case *CreateCloudProjectInviteRequest:
			*body = CreateCloudProjectInviteRequest{Storage: "firestore", SpaceID: "s1", Project: "p1", OperationID: "op1", Role: "contributor", Channel: "link"}
		case *JoinCloudProjectRequest:
			*body = JoinCloudProjectRequest{Storage: "firestore", SpaceID: "s1", Project: "p1", InviteID: "inv1", Pin: "4321"}
		case *CloudProjectJoinEligibilityRequest:
			body.JoinCloudProjectRequest = JoinCloudProjectRequest{Storage: "firestore", SpaceID: "s1", Project: "p1", InviteID: "inv1", Pin: "4321"}
		}
		return facade.NewContextWithUser(context.Background(), userWithID{id: user}), nil
	}
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		if decodeErr != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return nil, decodeErr
		}
		return facade.NewContextWithUser(context.Background(), userWithID{id: user}), nil
	}
}

func serveCloudSharing(handler http.HandlerFunc, method, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(method, target, strings.NewReader("{}")))
	return w
}

const (
	cloudEligibilityTarget = "/v0/datatug/projects/join_eligibility"
	cloudAccessTarget      = "/v0/datatug/projects/project_access?storage=firestore&spaceID=s1&project=p1"
)

func cloudSharingHandlers(options CloudProjectSharingRouteOptions) map[string]struct {
	handler        http.HandlerFunc
	method, target string
} {
	return map[string]struct {
		handler        http.HandlerFunc
		method, target string
	}{
		"create_invite":    {httpPostCreateCloudProjectInvite(options), http.MethodPost, "/v0/datatug/projects/create_invite"},
		"join_eligibility": {httpPostCloudProjectJoinEligibility(options), http.MethodPost, cloudEligibilityTarget},
		"join_project":     {httpPostJoinCloudProject(options), http.MethodPost, "/v0/datatug/projects/join_project"},
		"project_access":   {httpGetCloudProjectAccess(options), http.MethodGet, cloudAccessTarget},
	}
}

func TestCloudProjectSharingRoutesServeAuthenticatedCallers(t *testing.T) {
	service := &fakeCloudSharingService{}
	authenticateCloudSharing(t, "u1", nil)
	for name, route := range cloudSharingHandlers(CloudProjectSharingRouteOptions{Service: service}) {
		w := serveCloudSharing(route.handler, route.method, route.target)
		if w.Code != http.StatusOK && w.Code != http.StatusCreated || w.Header().Get("Cache-Control") != "no-store" || service.actorID != "u1" {
			t.Fatalf("%s: %d %s actor=%q", name, w.Code, w.Body, service.actorID)
		}
	}
	if service.invite.Role != "contributor" || service.invite.ProjectID != "p1" || service.join.InviteID != "inv1" || service.join.Pin != "4321" {
		t.Fatalf("commands: %+v %+v", service.invite, service.join)
	}
	// Unbound routes answer 503 before authentication; failed authentication stops a route.
	for name, route := range cloudSharingHandlers(CloudProjectSharingRouteOptions{}) {
		if w := serveCloudSharing(route.handler, route.method, route.target); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s unbound: %d", name, w.Code)
		}
	}
	authenticateCloudSharing(t, "", nil)
	for name, route := range cloudSharingHandlers(CloudProjectSharingRouteOptions{Service: service}) {
		if w := serveCloudSharing(route.handler, route.method, route.target); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a user: %d", name, w.Code)
		}
	}
	authenticateCloudSharing(t, "u1", errors.New("no token"))
	for name, route := range cloudSharingHandlers(CloudProjectSharingRouteOptions{Service: service}) {
		if w := serveCloudSharing(route.handler, route.method, route.target); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s with a bad token: %d", name, w.Code)
		}
	}
}

func TestCloudProjectSharingRoutesRejectInvalidLocators(t *testing.T) {
	handlers := cloudSharingHandlers(CloudProjectSharingRouteOptions{Service: &fakeCloudSharingService{}})
	for _, c := range []struct{ route, target, code string }{
		{"project_access", "/x?storage=github.com&spaceID=s1&project=p1", "invalid_store"},
		{"project_access", "/x?storage=firestore&spaceID=&project=p1", "invalid_project"},
	} {
		w := serveCloudSharing(handlers[c.route].handler, http.MethodGet, c.target)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"`+c.code+`"`) {
			t.Fatalf("%s %s: %d %s", c.route, c.target, w.Code, w.Body)
		}
	}
	for _, request := range []interface{ Validate() error }{
		&CreateCloudProjectInviteRequest{Storage: "github.com"},
		&CreateCloudProjectInviteRequest{Storage: "firestore", SpaceID: "s1", Project: "p1"},
		&JoinCloudProjectRequest{Storage: "github.com"},
		&JoinCloudProjectRequest{Storage: "firestore", SpaceID: "s1", Project: "p1"},
		&JoinCloudProjectRequest{Storage: "firestore", SpaceID: "s1", Project: "p1", InviteID: "i1"},
		&CloudProjectJoinEligibilityRequest{JoinCloudProjectRequest{Storage: "firestore", SpaceID: "s1", Project: "p1"}},
	} {
		if request.Validate() == nil {
			t.Fatalf("%+v validated", request)
		}
	}
	if (&CreateCloudProjectInviteRequest{Storage: "firestore", SpaceID: "s1", Project: "p1", OperationID: "o"}).Validate() != nil ||
		(&JoinCloudProjectRequest{Storage: "firestore", SpaceID: "s1", Project: "p1", InviteID: "i1", Pin: "1"}).Validate() != nil ||
		(&CloudProjectJoinEligibilityRequest{JoinCloudProjectRequest{Storage: "firestore", SpaceID: "s1", Project: "p1", InviteID: "i1"}}).Validate() != nil {
		t.Fatal("valid requests refused")
	}
}

func TestCloudProjectSharingErrorsMapToStableCodes(t *testing.T) {
	authenticateCloudSharing(t, "u1", nil)
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{&facade4datatug.CloudProjectPlanRequiredError{UpgradeURL: "https://example.com/pro"}, http.StatusPaymentRequired, "plan_required"},
		{facade4datatug.ErrCloudProjectSharingInvalid, http.StatusBadRequest, "invalid"},
		{facade4datatug.ErrCloudProjectEmailInvitesUnavailable, http.StatusNotImplemented, "email_invites_unavailable"},
		{facade4datatug.ErrCloudProjectUnavailable, http.StatusGone, "project_unavailable"},
		{facade4datatug.ErrCloudProjectInviteInvalid, http.StatusForbidden, "invite_invalid"},
		{facade4datatug.ErrCloudProjectInviteAttemptsExceeded, http.StatusTooManyRequests, "invite_attempts_exceeded"},
		{facade4datatug.ErrSharedProjectUnauthorized, http.StatusForbidden, "project_denied"},
		{facade4datatug.ErrSharedProjectConflict, http.StatusConflict, "conflict"},
		{errors.New("boom"), http.StatusServiceUnavailable, "unavailable"},
	} {
		for name, route := range cloudSharingHandlers(CloudProjectSharingRouteOptions{Service: &fakeCloudSharingService{err: c.err}}) {
			w := serveCloudSharing(route.handler, route.method, route.target)
			if w.Code != c.status || !strings.Contains(w.Body.String(), `"code":"`+c.code+`"`) {
				t.Fatalf("%s %v: %d %s", name, c.err, w.Code, w.Body)
			}
			if c.status == http.StatusPaymentRequired && !strings.Contains(w.Body.String(), `"upgradeUrl":"https://example.com/pro"`) {
				t.Fatalf("402 without upgradeUrl: %s", w.Body)
			}
		}
	}
}

func TestCloudProjectSharingRoutesAreRegistered(t *testing.T) {
	routes := map[string]bool{}
	RegisterHttpRoutesWithOptions(func(method, path string, _ http.HandlerFunc) { routes[method+" "+path] = true }, nil, RouteOptions{})
	for _, route := range []string{"POST /v0/datatug/projects/create_invite", "POST /v0/datatug/projects/join_eligibility", "POST /v0/datatug/projects/join_project", "GET /v0/datatug/projects/project_access"} {
		if !routes[route] {
			t.Fatalf("%s is not registered", route)
		}
	}
}

// Contract with the web lane: join_eligibility is POST only, so the pin never
// travels in a logged query string, and its errors keep {"error":{"code":…}}.
func TestCloudProjectJoinEligibilityContract(t *testing.T) {
	routes := map[string]http.HandlerFunc{}
	RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { routes[method+" "+path] = h }, nil, RouteOptions{CloudProjectSharing: CloudProjectSharingRouteOptions{Service: &fakeCloudSharingService{err: facade4datatug.ErrSharedProjectUnauthorized}}})
	if routes["GET /v0/datatug/projects/join_eligibility"] != nil {
		t.Fatal("join_eligibility must not accept GET")
	}
	authenticateCloudSharing(t, "u1", nil)
	w := serveCloudSharing(routes["POST /v0/datatug/projects/join_eligibility"], http.MethodPost, cloudEligibilityTarget)
	if w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != `{"error":{"code":"project_denied"}}` {
		t.Fatalf("error body = %d %s", w.Code, w.Body)
	}
}
