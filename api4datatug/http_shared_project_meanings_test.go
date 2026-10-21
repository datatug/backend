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
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type meaningRouteFixture struct {
	actor, space, project string
	calls                 int
	err                   error
}

func (f *meaningRouteFixture) ReadProjectMeanings(_ context.Context, actor, space, project string) (datatug.ProjectMeaningsCatalog, error) {
	f.actor, f.space, f.project = actor, space, project
	f.calls++
	return datatug.ProjectMeaningsCatalog{Version: 1, Revision: "revision", Entities: []datatug.MeaningEntity{}}, f.err
}
func (f *meaningRouteFixture) ChangeProjectMeanings(ctx context.Context, actor, space, project string, request datatug.ProjectMeaningWrite) (datatug.ProjectMeaningAck, error) {
	_, err := f.ReadProjectMeanings(ctx, actor, space, project)
	return datatug.ProjectMeaningAck{Receipt: request.OperationID}, err
}
func TestProjectMeaningsHTTPAuthenticatedStrictScope(t *testing.T) {
	assetRouteAuth(t)
	f := &meaningRouteFixture{}
	options := SharedProjectMeaningRouteOptions{Service: f}
	read := httpGetProjectMeanings(options)
	w := httptest.NewRecorder()
	read(w, httptest.NewRequest("GET", "/?storage=firestore&spaceID=space&project=project", nil))
	if w.Code != 200 || f.actor != "verified-actor" || f.space != "space" || f.project != "project" || w.Header().Get("Cache-Control") != "no-store, no-transform" {
		t.Fatalf("read: %d %s %+v", w.Code, w.Body, f)
	}
	for _, q := range []string{"storage=github.com&spaceID=space&project=project", "storage=firestore&spaceID=space&project=project&environment=secret", "storage=firestore&spaceID=space&project=project&project=other", "storage=firestore&spaceID=space&project=project&actor=forged"} {
		before := f.calls
		w = httptest.NewRecorder()
		read(w, httptest.NewRequest("GET", "/?"+q, nil))
		if w.Code != 400 || f.calls != before {
			t.Fatalf("scope accepted %s: %d", q, w.Code)
		}
	}
	valid := `{"storage":"firestore","spaceID":"space","project":"project","operationId":"operation-1","ifMatch":"revision","change":{"action":"add-entity","conceptId":"person","name":"Person","description":"Person"}}`
	write := httpPostProjectMeanings(options)
	for _, tc := range []struct {
		body, contentType, path string
		want                    int
	}{{valid, "application/json", "/", 200}, {valid, "text/plain", "/", 400}, {valid, "application/json", "/?actor=forged", 400}, {valid + `{}`, "application/json", "/", 400}, {strings.Replace(valid, `"project":"project"`, `"project":"project","project":"other"`, 1), "application/json", "/", 400}, {strings.Replace(valid, `"operationId"`, `"actor":"forged","operationId"`, 1), "application/json", "/", 400}, {strings.Replace(valid, `"storage":"firestore"`, `"storage":"github.com"`, 1), "application/json", "/", 400}} {
		before := f.calls
		r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", tc.contentType)
		w = httptest.NewRecorder()
		write(w, r)
		if w.Code != tc.want || tc.want != 200 && f.calls != before {
			t.Fatalf("write: %s %d %s", tc.body, w.Code, w.Body)
		}
	}
	for _, err := range []error{facade4datatug.ErrSharedProjectUnauthorized, datatug.ErrMeaningReadOnly, datatug.ErrMeaningReferenced, datatug.ErrMeaningConflict, datatug.ErrMeaningOperationConflict, datatug.ErrMeaningIncomplete, errors.New("sensitive source details")} {
		f.err = err
		w = httptest.NewRecorder()
		read(w, httptest.NewRequest("GET", "/?storage=firestore&spaceID=space&project=project", nil))
		if w.Code == 200 || strings.Contains(w.Body.String(), "sensitive source") {
			t.Fatalf("error exposed: %d %s", w.Code, w.Body)
		}
	}
	for _, handler := range []http.HandlerFunc{httpGetProjectMeanings(SharedProjectMeaningRouteOptions{}), httpPostProjectMeanings(SharedProjectMeaningRouteOptions{})} {
		w = httptest.NewRecorder()
		handler(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != 503 {
			t.Fatal(w.Code)
		}
	}
}
func TestProjectMeaningsRoutesRegistered(t *testing.T) {
	routes := map[string]http.HandlerFunc{}
	RegisterHttpRoutesWithOptions(func(method, path string, handler http.HandlerFunc) { routes[method+" "+path] = handler }, nil, RouteOptions{})
	for _, route := range []string{"GET /v0/datatug/meanings/catalog", "POST /v0/datatug/meanings/change"} {
		if routes[route] == nil {
			t.Fatalf("missing %s", route)
		}
	}
}

func TestProjectMeaningsHTTPAuthenticationAndMutationFailure(t *testing.T) {
	f := &meaningRouteFixture{}
	opts := SharedProjectMeaningRouteOptions{Service: f}
	valid := `{"storage":"firestore","spaceID":"space","project":"project","operationId":"operation-1","ifMatch":"revision","change":{"action":"delete-entity","entity":{"documentId":"project","conceptId":"person"}}}`
	for _, actorFailure := range []bool{false, true} {
		setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
			if actorFailure {
				return nil, nil
			}
			return nil, errors.New("denied")
		})
		for _, write := range []bool{false, true} {
			r := httptest.NewRequest("GET", "/?storage=firestore&spaceID=space&project=project", nil)
			h := httpGetProjectMeanings(opts)
			if write {
				r = httptest.NewRequest("POST", "/", strings.NewReader(valid))
				r.Header.Set("Content-Type", "application/json")
				h = httpPostProjectMeanings(opts)
			}
			before := f.calls
			w := httptest.NewRecorder()
			h(w, r)
			if f.calls != before {
				t.Fatal("auth bypass")
			}
			if actorFailure && w.Code != http.StatusUnauthorized {
				t.Fatalf("actor status %d", w.Code)
			}
		}
	}
	assetRouteAuth(t)
	f.err = datatug.ErrMeaningReferenced
	r := httptest.NewRequest("POST", "/", strings.NewReader(valid))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	httpPostProjectMeanings(opts)(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("write failure %d %s", w.Code, w.Body)
	}
}
