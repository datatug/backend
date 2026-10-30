package api4datatug

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// This port records the HTTP contract; Firestore tests prove storage and admission.
type workRouteRecorder struct {
	calls                                           int
	actor, space, project, id, cursor, kind, folder string
	filter                                          facade4datatug.WorkFilter
	action                                          m.WorkAction
	err                                             error
}

func (f *workRouteRecorder) capture(a, s, p, id string) {
	f.calls++
	f.actor, f.space, f.project, f.id = a, s, p, id
}
func (f *workRouteRecorder) List(_ context.Context, a, s, p string, q facade4datatug.WorkFilter) (m.WorkPage, error) {
	f.capture(a, s, p, "")
	f.filter = q
	return m.WorkPage{}, f.err
}
func (f *workRouteRecorder) Get(_ context.Context, a, s, p, id string) (m.WorkDetail, error) {
	f.capture(a, s, p, id)
	return m.WorkDetail{}, f.err
}
func (f *workRouteRecorder) Context(_ context.Context, a, s, p, id string) (sessioncontext.Snapshot, error) {
	f.capture(a, s, p, id)
	return sessioncontext.Snapshot{}, f.err
}
func (f *workRouteRecorder) Action(_ context.Context, a string, r m.WorkAction) (m.WorkDetail, error) {
	f.capture(a, r.SpaceID, r.ProjectID, r.ItemID)
	f.action = r
	return m.WorkDetail{}, f.err
}

type workRouteOptional struct{ *workRouteRecorder }

func (f workRouteOptional) Activity(_ context.Context, a, s, p, id, cursor string) (m.WorkActivityPage, error) {
	f.capture(a, s, p, id)
	f.cursor = cursor
	return m.WorkActivityPage{Items: []m.WorkActivity{}}, f.err
}
func (f workRouteOptional) ArtifactLinks(_ context.Context, a, s, p, kind, id, folder string) (m.WorkArtifactLinks, error) {
	f.capture(a, s, p, id)
	f.kind, f.folder = kind, folder
	return m.WorkArtifactLinks{Items: []m.WorkItem{}, Links: []m.WorkLink{}}, f.err
}
func workRouteRequest(service WorkRouteService, mode, path, body string) *httptest.ResponseRecorder {
	method := http.MethodGet
	if mode == "actions" {
		method = http.MethodPost
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	workHandler(service, mode)(w, r)
	return w
}
func TestWorkHTTPStrictEnvelopeAndVerifiedIdentity(t *testing.T) {
	verifySharedQueryActor(t)
	f := &workRouteRecorder{}
	for _, tc := range []struct {
		mode, path, body string
		want             int
	}{
		{"items", "/?spaceID=s&projectID=p&type=case&owner=lead&assignee=dev&status=active&priority=high&due=overdue&search=shipment&parent=w-1&postmortem=none&cursor=cursor&limit=17", "", 200},
		{"item", "/?spaceID=s&projectID=p&id=item", "", 200},
		{"context", "/?spaceID=s&projectID=p&id=item", "", 200},
		{"actions", "/", `{"spaceID":"s","projectID":"p","operationId":"op","action":"comment","itemId":"item","expectedVersion":3,"comment":"Evidence reviewed"}`, 200},
		{"actions", "/?spaceID=foreign", `{}`, 400},
		{"actions", "/", `{"actorId":"admin"}`, 400},
		{"actions", "/", `{"action":"comment","action":"transition"}`, 400},
		{"actions", "/", `{`, 400},
		{"items", "/?spaceID=s&projectID=p&limit=not-a-number", "", 400},
		{"items", "/?spaceID=s&projectID=%zz", "", 400},
		{"items", "/?spaceID=s", "", 400},
		{"items", "/?spaceID=s&projectID=p&spaceID=foreign", "", 400},
		{"items", "/?spaceID=s&projectID=p&id=item", "", 400},
		{"items", "/?spaceID=s&projectID=p&folder=orders", "", 400},
		{"item", "/?spaceID=s&projectID=p&id=item&cursor=cursor", "", 400},
		{"item", "/?spaceID=s&projectID=p&id=item&type=case", "", 400},
		{"item", "/?spaceID=s&projectID=p&id=item&actor=admin", "", 400},
		{"item", "/?spaceID=s&projectID=p", "", 400},
	} {
		before := f.calls
		w := workRouteRequest(f, tc.mode, tc.path, tc.body)
		if w.Code != tc.want {
			t.Fatalf("%s %s %s: %d %s", tc.mode, tc.path, tc.body, w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("private response cacheable")
		}
		if tc.want != 200 && f.calls != before {
			t.Fatal("invalid envelope reached service")
		}
	}
	want := facade4datatug.WorkFilter{Type: "case", Owner: "lead", Assignee: "dev", Status: "active", Priority: "high", Due: "overdue", Search: "shipment", Parent: "w-1", Postmortem: "none", Cursor: "cursor", Limit: 17}
	if f.actor != "verified-actor" || f.space != "s" || f.project != "p" || f.id != "item" || f.filter != want || f.action.ExpectedVersion != 3 || f.action.Comment != "Evidence reviewed" {
		t.Fatalf("lost or forged contract: %+v", f)
	}
	if w := workRouteRequest(f, "items", "/?spaceID=s&projectID=p", ""); w.Code != 200 || f.filter.Limit != 0 {
		t.Fatal("omitted limit must retain service default")
	}
}
func TestWorkHTTPOptionalRoutesAndRegistration(t *testing.T) {
	verifySharedQueryActor(t)
	f := &workRouteRecorder{}
	for _, mode := range []string{"activity", "artifact-links"} {
		if w := workRouteRequest(f, mode, "/?spaceID=s&projectID=p&id=item", ""); w.Code != 503 {
			t.Fatal(w.Code)
		}
	}
	extra := workRouteOptional{f}
	for _, tc := range []struct{ mode, path string }{{"activity", "/?spaceID=s&projectID=p&id=item&cursor=next"}, {"artifact-links", "/?spaceID=s&projectID=p&id=query&kind=query&folder=orders"}} {
		if w := workRouteRequest(extra, tc.mode, tc.path, ""); w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	if f.actor != "verified-actor" || f.cursor != "next" || f.kind != "query" || f.folder != "orders" || f.id != "query" {
		t.Fatalf("optional scope lost: %+v", f)
	}
	routes := map[string]http.HandlerFunc{}
	registerWorkRoutes(func(method, path string, h http.HandlerFunc) { routes[method+" "+path] = h }, extra)
	if len(routes) != 9 || routes["POST /v0/datatug/work/actions"] == nil || routes["GET /v0/datatug/work/artifact-links"] == nil {
		t.Fatalf("routes=%v", routes)
	}
}
func TestWorkHTTPAdmissionAndSafeErrors(t *testing.T) {
	f := &workRouteRecorder{}
	if w := workRouteRequest(nil, "items", "/", ""); w.Code != 503 {
		t.Fatal(w.Code)
	}
	setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(401)
		return nil, errors.New("authentication failed")
	})
	if w := workRouteRequest(f, "items", "/?spaceID=s&projectID=p", ""); w.Code != 401 || f.calls != 0 {
		t.Fatal("unauthenticated service call")
	}
	setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return nil, nil
	})
	if w := workRouteRequest(f, "items", "/?spaceID=s&projectID=p", ""); w.Code != 403 || f.calls != 0 {
		t.Fatal("missing typed principal admitted")
	}
	verifySharedQueryActor(t)
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{m.ErrInvalidWork, 400, "invalid_request"}, {facade4datatug.ErrDetectiveInvalid, 400, "invalid_request"}, {sessioncontext.ErrInvalid, 400, "invalid_request"},
		{facade4datatug.ErrWorkMigrationRequired, 409, "work_migration_required"},
		{m.ErrWorkTransition, 409, "work_conflict"}, {facade4datatug.ErrDetectiveConflict, 409, "work_conflict"}, {sessioncontext.ErrConflict, 409, "work_conflict"}, {sessioncontext.ErrReadOnly, 409, "work_conflict"},
		{facade4datatug.ErrBusinessServiceEnded, 403, "access_denied"}, {facade4datatug.ErrBusinessServiceUnproved, 403, "access_denied"}, {facade4datatug.ErrPlanEffectUnproved, 403, "access_denied"}, {facade4datatug.ErrDetectiveUnauthorized, 403, "access_denied"}, {facade4datatug.ErrSharedProjectUnauthorized, 403, "access_denied"}, {sessioncontext.ErrForbidden, 403, "access_denied"},
		{facade4datatug.ErrWorkNotFound, 404, "work_not_found"}, {sessioncontext.ErrNotFound, 404, "work_not_found"}, {facade4datatug.ErrDetectiveCapacity, 413, "work_capacity"}, {errors.New("database-secret"), 503, "work_unavailable"},
	} {
		f.err = fmt.Errorf("private-detail: %w", tc.err)
		w := workRouteRequest(f, "item", "/?spaceID=s&projectID=p&id=item", "")
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || strings.Contains(w.Body.String(), "private-detail") || strings.Contains(w.Body.String(), "database-secret") {
			t.Fatalf("error leaked or misclassified: %d %s", w.Code, w.Body.String())
		}
	}
}
func TestWorkSessionCatalogWrapperPreservesAdmittedSubjects(t *testing.T) {
	if newSessionWorkService(nil, nil, nil) != nil {
		t.Fatal("unbound service enabled")
	}
	db := sneatcoretesting.NewMemoryDB()
	shared, err := facade4datatug.NewSharedProjectService(db, fakeIDs{}, &sharedHTTPAuthority{}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	subject := sessioncontext.Subject{ConceptID: "order", FieldID: "id"}
	denied := false
	calls := 0
	service := newSessionWorkService(sessionContextUnitMount{db: db, engine: "firestore", id: "mounted"}, shared, func(_ context.Context, actor string, project SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		calls++
		if actor != "alice" || project.Storage != "firestore" || project.SpaceID != "space" || project.Project != "project" {
			t.Fatalf("foreign source scope: %s %+v", actor, project)
		}
		if denied {
			return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, sessioncontext.ErrForbidden
		}
		return nil, sessioncontext.Principal{}, SessionContextCapabilities{Environments: []SessionContextEnvironment{{EnvironmentID: "uat", IdentityDomain: "uat-domain", Title: "UAT", Subjects: []SessionContextSubject{{ID: "order-id", Label: "Order ID", Subject: subject, Type: "integer", Shape: "scalar"}}}}}, nil
	})
	if service == nil {
		t.Fatal("valid binding rejected")
	}
	// The missing project still denies metadata; source catalog projection itself is tested independently of admission.
	page, err := service.List(context.Background(), "alice", "space", "project", facade4datatug.WorkFilter{})
	expected := []m.WorkEnvironment{{EnvironmentID: "uat", IdentityDomain: "uat-domain", Title: "UAT", Subjects: []m.WorkSubject{{ID: "order-id", Label: "Order ID", Subject: subject, Type: "integer", Shape: "scalar"}}}}
	if err == nil || !reflect.DeepEqual(page.Environments, expected) {
		t.Fatalf("catalog/admission=%+v %v", page, err)
	}
	denied = true
	page, err = service.List(context.Background(), "alice", "space", "project", facade4datatug.WorkFilter{})
	if err == nil || len(page.Environments) != 0 || calls != 2 {
		t.Fatal("revoked source retained catalog or project admitted")
	}
}
