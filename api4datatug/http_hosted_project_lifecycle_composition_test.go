package api4datatug_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

type lifecycleHTTPDB struct{ dal.DB }

func (lifecycleHTTPDB) Adapter() dal.Adapter {
	return dal.NewAdapter("firestore", "lifecycle-route-contract")
}

type lifecycleHTTPAuthority struct {
	at   time.Time
	next int
}

func (a *lifecycleHTTPAuthority) NewID(context.Context) (string, error) {
	a.next++
	return fmt.Sprintf("hosted-lifecycle-%d", a.next), nil
}
func (a *lifecycleHTTPAuthority) PrepareSharedProjectCreate(_ context.Context, b facade4datatug.SharedProjectCreateBinding) (facade4datatug.PreparedSharedProjectCreate, error) {
	return facade4datatug.PreparedSharedProjectCreate{Binding: b, IssuedAt: a.at, Validator: a}, nil
}
func (*lifecycleHTTPAuthority) ValidateSharedProjectCreateInTransaction(context.Context, dal.ReadwriteTransaction, facade4datatug.SharedProjectCreateBinding, time.Time) error {
	return nil
}

type lifecycleHTTPSourceRegistry struct{}

func (lifecycleHTTPSourceRegistry) ReadProjectEnvironments(_ context.Context, _ dal.ReadTransaction, space, project string) ([]facade4datatug.HostedProjectEnvironmentBinding, error) {
	return []facade4datatug.HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "prod", Sources: []facade4datatug.HostedProjectSourceBinding{{Origin: "https://source.example/ovdb", Database: "external", Collection: "Customer"}}}}, nil
}

func TestHostedLifecycleRegisteredRoutesUseConcreteWholeProjectProvider(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	db := lifecycleHTTPDB{fixture.DB}
	authority := &lifecycleHTTPAuthority{at: time.Now().UTC()}
	project, err := facade4datatug.NewBusinessSharedProjectService(db, authority, authority, func() time.Time { return authority.at }, fixture.Business)
	if err != nil {
		t.Fatal(err)
	}
	detective, err := facade4datatug.NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigurePaidEnvironments(lifecycleHTTPSourceRegistry{}); err != nil {
		t.Fatal(err)
	}
	services, err := facade4datatug.NewHostedProjectLifecycleServices(facade4datatug.HostedProjectLifecycleOptions{Project: project, Sessions: securityRouteMount{db}, Detective: detective})
	if err != nil {
		t.Fatal(err)
	}
	handlers := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, authority, api4datatug.RouteOptions{SharedProjects: api4datatug.SharedProjectRouteOptions{Service: services.Project}, SharedProjectQueries: api4datatug.SharedProjectQueryRouteOptions{Service: services.Project}, SharedProjectAssets: api4datatug.SharedProjectAssetRouteOptions{Service: services.Detective}, ProjectLifecycle: api4datatug.ProjectLifecycleRouteOptions{Service: services.Lifecycle}})
	previous := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = previous })
	apicore.GetAuthTokenFromHttpRequest = func(*http.Request, bool) (*sneatauth.Token, error) {
		return &sneatauth.Token{UID: testsupport4datatug.OwnerUID}, nil
	}
	call := func(method, path string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		text := ""
		if body != nil {
			raw, e := json.Marshal(body)
			if e != nil {
				t.Fatal(e)
			}
			text = string(raw)
		}
		request := httptest.NewRequest(method, path, strings.NewReader(text))
		request = request.WithContext(facade.WithSneatDB(request.Context(), db))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler := handlers[method+" "+strings.Split(path, "?")[0]]
		if handler == nil {
			t.Fatal("route absent", method, path)
		}
		handler(response, request)
		if response.Code != want {
			t.Fatalf("%s %s status=%d want=%d: %s", method, path, response.Code, want, response.Body.String())
		}
		return response
	}
	response := call("POST", "/v0/datatug/projects/create_shared_project", map[string]any{"spaceID": testsupport4datatug.SpaceID, "commandID": "create-lifecycle", "title": "Lifecycle", "billingIntent": "space_business"}, 201)
	var created m.SharedProjectRef
	if err = json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	query := datatug.QueryDefWithFolderPath{FolderPath: "~", QueryDef: datatug.QueryDef{ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "customers", Title: "Customers"}}, Type: datatug.QueryTypeTugQL, StructuredBody: true, Text: "from: {database: external, name: Customer}\ncolumns: [{field: customer_id}]\nlimit: 20\n", Federation: &datatug.QueryFederation{OVDBBaseURL: "https://source.example/ovdb", Tables: []datatug.QueryFederationTable{{Database: "external", Name: "Customer", Fields: []string{"customer_id"}}}}}}
	call("POST", "/v0/datatug/queries/save_query", struct {
		SpaceID string `json:"spaceID"`
		dto.SaveQueryRequest
	}{created.SpaceID, dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: created.ProjectID}, OperationID: "save-query", IfNoneMatch: true, Query: query}}, 200)
	condition := dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: created.ProjectID}, Environment: "prod", OperationID: "save-board", IfNoneMatch: true}
	board := datatug.Board{ProjItemBrief: datatug.ProjItemBrief{ID: "dashboard", Title: "Dashboard"}, Rows: datatug.BoardRows{{Cards: datatug.BoardCards{{ID: "customers-widget", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "customers"}}}}}}}}
	call("POST", "/v0/datatug/boards/save_board", struct {
		SpaceID string `json:"spaceID"`
		dto.SaveBoardRequest
	}{created.SpaceID, dto.SaveBoardRequest{AssetWriteCondition: condition, Board: board}}, 200)
	scope := "storage=firestore&spaceID=" + created.SpaceID + "&project=" + created.ProjectID + "&environment=prod"
	review := func(kind, id string) datatug.ProjectLifecycleReview {
		t.Helper()
		w := call("GET", "/v0/datatug/projects/lifecycle/review?"+scope+"&kind="+kind+"&id="+id, nil, 200)
		var r datatug.ProjectLifecycleReview
		if e := json.Unmarshal(w.Body.Bytes(), &r); e != nil {
			t.Fatal(e)
		}
		return r
	}
	change := func(kind, id, action, operation string, want int) {
		t.Helper()
		r := review(kind, id)
		call("POST", "/v0/datatug/projects/lifecycle/change", map[string]any{"storage": "firestore", "spaceID": created.SpaceID, "project": created.ProjectID, "environment": "prod", "operationId": operation, "expectedRevision": r.Revision, "change": datatug.ProjectLifecycleChange{Object: datatug.ProjectObjectRef{Kind: kind, ID: id}, Action: action}}, want)
	}
	r := review("query", "customers")
	if !r.Complete || !r.CanArchive || r.CanDelete {
		t.Fatalf("real incoming graph missing: %+v", r)
	}
	change("query", "customers", "archive", "referenced-archive", 200)
	change("query", "customers", "restore", "referenced-restore", 200)
	change("board", "dashboard", "archive", "archive-board", 200)
	call("GET", "/v0/datatug/boards/board?"+scope+"&id=dashboard", nil, 200)
	if !review("query", "customers").CanArchive {
		t.Fatal("archived board should permit query archive")
	}
	change("query", "customers", "archive", "archive-query", 200)
	call("GET", "/v0/datatug/queries/query_revision?storage=firestore&spaceID="+created.SpaceID+"&project="+created.ProjectID+"&id=customers", nil, 200)
	change("query", "customers", "restore", "restore-query", 200)
	change("board", "dashboard", "restore", "restore-board", 200)
	condition.OperationID = "unknown-entity"
	entity := datatug.Entity{ProjectItem: datatug.ProjectItem{ID: "unsupported", Title: "Unsupported"}}
	call("POST", "/v0/datatug/entities/save_entity", struct {
		SpaceID string `json:"spaceID"`
		dto.SaveEntityRequest
	}{created.SpaceID, dto.SaveEntityRequest{AssetWriteCondition: condition, Entity: entity}}, 200)
	r = review("query", "customers")
	if r.Complete || r.CanArchive || r.CanDelete {
		t.Fatal("unsupported family did not disable actions", r)
	}
	change("query", "customers", "archive", "unknown-blocked", 503)
}
