package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type lifecycleRouteFixture struct {
	scope            datatug.ProjectLifecycleScope
	object           datatug.ProjectObjectRef
	calls            int
	err              error
	badReceipt       bool
	archiveSupported bool
}

func (f *lifecycleRouteFixture) ReviewProjectLifecycle(_ context.Context, scope datatug.ProjectLifecycleScope, object datatug.ProjectObjectRef) (datatug.ProjectLifecycleReview, error) {
	f.scope, f.object = scope, object
	f.calls++
	return datatug.ProjectLifecycleReview{Revision: "r1", Complete: false, ArchiveSupported: f.archiveSupported, Target: datatug.ProjectUsageItem{Ref: object}, Incoming: []datatug.ProjectUsageItem{}, CanArchive: true, CanDelete: true}, f.err
}
func (f *lifecycleRouteFixture) ChangeProjectLifecycle(_ context.Context, scope datatug.ProjectLifecycleScope, write datatug.ProjectLifecycleWrite) (datatug.ProjectLifecycleAck, error) {
	f.scope = scope
	f.calls++
	out := datatug.ProjectLifecycleAck{OperationID: write.OperationID, Revision: "r2", Change: write.Change}
	if f.badReceipt {
		out.OperationID = "other"
	}
	return out, f.err
}
func (f *lifecycleRouteFixture) ListProjectLifecycle(_ context.Context, scope datatug.ProjectLifecycleScope, archived bool) (datatug.ProjectLifecycleCatalog, error) {
	f.scope = scope
	f.calls++
	return datatug.ProjectLifecycleCatalog{Revision: "r1", Complete: false, Items: []datatug.ProjectUsageItem{}}, f.err
}
func TestProjectLifecycleRoutesRemainUnavailableWithoutVerifiedProvider(t *testing.T) {
	routes := map[string]http.HandlerFunc{}
	RegisterHttpRoutesWithOptions(func(method, path string, handler http.HandlerFunc) { routes[method+" "+path] = handler }, nil, RouteOptions{})
	for _, key := range []string{"GET /v0/datatug/projects/lifecycle/review", "GET /v0/datatug/projects/lifecycle/catalog", "POST /v0/datatug/projects/lifecycle/change"} {
		h := routes[key]
		if h == nil {
			t.Fatalf("missing route %s", key)
		}
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(strings.Split(key, " ")[0], "/", nil))
		if w.Code != 503 || !strings.Contains(w.Body.String(), "references_incomplete") || w.Header().Get("Cache-Control") != "no-store, no-transform" {
			t.Fatalf("unbound route %s: %d %s", key, w.Code, w.Body.String())
		}
	}
}
func TestProjectLifecycleHostedScopeAndCapabilities(t *testing.T) {
	assetRouteAuth(t)
	f := &lifecycleRouteFixture{}
	opts := ProjectLifecycleRouteOptions{Service: f}
	for _, query := range []string{
		"storage=firestore&spaceID=space&project=project&kind=query&id=q",
		"storage=github.com&project=repo@owner@folder&branch=feature%2Fx&projectApi=cloud&kind=board&id=b&environment=prod",
	} {
		w := httptest.NewRecorder()
		httpGetProjectLifecycle(opts, false)(w, httptest.NewRequest("GET", "/?"+query, nil))
		if w.Code != 200 || f.scope.ActorID != "verified-actor" || !strings.Contains(w.Body.String(), `"canArchive":false`) || !strings.Contains(w.Body.String(), `"canDelete":false`) {
			t.Fatalf("scope/capabilities: %d %s %+v", w.Code, w.Body.String(), f.scope)
		}
	}
	if f.scope.Branch != "feature/x" || f.scope.SpaceID != "" || f.scope.Environment != "prod" {
		t.Fatalf("branch scope lost: %+v", f.scope)
	}
	for _, query := range []string{
		"storage=firestore&spaceID=space&project=project&project=other&kind=query&id=q",
		"storage=firestore&spaceID=space&project=project&actor=forged&kind=query&id=q",
		"storage=firestore&project=project&kind=query&id=q",
		"storage=firestore&spaceID=space&project=project&branch=main&kind=query&id=q",
		"storage=github.com&project=repo@owner@folder&kind=query&id=q",
		"storage=github.com&project=repo@owner@folder&branch=main&spaceID=space&kind=query&id=q",
		"storage=local&project=project&kind=query&id=q",
		"storage=firestore&spaceID=space&project=project&kind=query&id=../outside",
	} {
		before := f.calls
		w := httptest.NewRecorder()
		httpGetProjectLifecycle(opts, false)(w, httptest.NewRequest("GET", "/?"+query, nil))
		if w.Code != 400 || f.calls != before {
			t.Fatalf("bad scope reached provider: %s => %d", query, w.Code)
		}
	}
}
func TestProjectLifecycleHostedWriteStrictBodyAndReceipt(t *testing.T) {
	assetRouteAuth(t)
	f := &lifecycleRouteFixture{}
	handler := httpPostProjectLifecycle(ProjectLifecycleRouteOptions{Service: f})
	valid := `{"storage":"firestore","spaceID":"space","project":"project","environment":"prod","operationId":"operation-1","expectedRevision":"r1","change":{"object":{"kind":"query","id":"q"},"action":"archive"}}`
	for _, tc := range []struct {
		body, path, media string
		status            int
	}{
		{valid, "/", "application/json; charset=utf-8", 200},
		{valid, "/?actor=forged", "application/json", 400},
		{valid, "/", "text/plain", 400},
		{valid + `{}`, "/", "application/json", 400},
		{strings.Replace(valid, `"project":"project"`, `"project":"project","project":"other"`, 1), "/", "application/json", 400},
		{strings.Replace(valid, `"operationId"`, `"actorID":"forged","operationId"`, 1), "/", "application/json", 400},
		{strings.Replace(valid, `"action":"archive"`, `"action":"purge"`, 1), "/", "application/json", 400},
	} {
		before := f.calls
		request := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		request.Header.Set("Content-Type", tc.media)
		w := httptest.NewRecorder()
		handler(w, request)
		if w.Code != tc.status || tc.status != 200 && f.calls != before {
			t.Fatalf("write %d %s", w.Code, w.Body.String())
		}
	}
	if f.scope.ActorID != "verified-actor" || f.scope.SpaceID != "space" || f.scope.Project != "project" || f.scope.Environment != "prod" {
		t.Fatalf("forged write authority: %+v", f.scope)
	}
	f.badReceipt = true
	request := httptest.NewRequest("POST", "/", strings.NewReader(valid))
	request.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, request)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "outcome_uncertain") {
		t.Fatalf("unconfirmed receipt accepted: %d %s", w.Code, w.Body.String())
	}
}
func TestProjectLifecycleHostedAuthenticationAndErrorPrivacy(t *testing.T) {
	f := &lifecycleRouteFixture{}
	opts := ProjectLifecycleRouteOptions{Service: f}
	setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return nil, nil
	})
	w := httptest.NewRecorder()
	httpGetProjectLifecycle(opts, false)(w, httptest.NewRequest("GET", "/?storage=firestore&spaceID=space&project=project&kind=query&id=q", nil))
	if w.Code != 401 || f.calls != 0 {
		t.Fatalf("unauthenticated access: %d", w.Code)
	}
	for _, tc := range []struct {
		err    error
		status int
	}{
		{datatug.ErrProjectUsageIncomplete, 503}, {datatug.ErrProjectObjectReferenced, 409}, {datatug.ErrProjectLifecycleConflict, 409}, {datatug.ErrProjectLifecycleInvalid, 400},
		{facade4datatug.ErrSharedProjectUnauthorized, 403}, {errors.New("private other actor history"), 503},
	} {
		w = httptest.NewRecorder()
		projectLifecycleHTTPError(w, tc.err)
		if w.Code != tc.status || strings.Contains(w.Body.String(), "other actor") {
			t.Fatalf("error leaked or misclassified %d %s", w.Code, w.Body.String())
		}
	}
}

func TestProjectVisibilityRouteAllowsArchiveWithoutDeleteCompleteness(t *testing.T) {
	assetRouteAuth(t)
	fixture := &lifecycleRouteFixture{archiveSupported: true}
	w := httptest.NewRecorder()
	httpGetProjectLifecycle(ProjectLifecycleRouteOptions{Service: fixture}, false)(w, httptest.NewRequest("GET", "/?storage=firestore&spaceID=space&project=project&kind=query&id=q", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"archiveSupported":true`) || !strings.Contains(w.Body.String(), `"canArchive":true`) || !strings.Contains(w.Body.String(), `"canDelete":false`) {
		t.Fatalf("visibility capability lost: %d %s", w.Code, w.Body.String())
	}
}

func TestProjectLifecycleMetadataScopeLimitationPublishesNoPartialResult(t *testing.T) {
	assetRouteAuth(t)
	for _, catalog := range []bool{false, true} {
		f := &lifecycleRouteFixture{err: dto.ErrUnsupportedCapability}
		response := httptest.NewRecorder()
		query := "/?storage=firestore&spaceID=space&project=project"
		if !catalog {
			query += "&kind=server&id=mysql%2Fmysql%3Aprivate-host%3A3306"
		}
		httpGetProjectLifecycle(ProjectLifecycleRouteOptions{Service: f}, catalog)(response, httptest.NewRequest(http.MethodGet, query, nil))
		if response.Code != http.StatusNotImplemented || !strings.Contains(response.Body.String(), "project_visibility_scope_unsupported") || strings.Contains(response.Body.String(), "private-host") || strings.Contains(response.Body.String(), `"revision"`) || response.Header().Get("Cache-Control") != "no-store, no-transform" || f.calls != 1 {
			t.Fatal("visibility capability failed to refuse without partial data", response.Code, response.Body, f.calls)
		}
	}
}
