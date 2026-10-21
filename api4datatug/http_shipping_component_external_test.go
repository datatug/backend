package api4datatug_test

import (
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestShippingComponentActualHTTPInstallAndOrdinaryReopen(t *testing.T) {
	testShippingComponentActualHTTPInstallAndOrdinaryReopen(t)
}
func testShippingComponentActualHTTPInstallAndOrdinaryReopen(t *testing.T, databases ...dal.DB) {
	_, _, project, service, ref, _ := shippingNativeFixture(t, databases...)
	original := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = original })
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, required bool) (*sneatauth.Token, error) {
		if !required || r.Header.Get("Authorization") != "Bearer verified" {
			return nil, errors.New("unauthenticated")
		}
		return &sneatauth.Token{UID: projectActorTestID}, nil
	}
	handlers := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, nil, api4datatug.RouteOptions{Shipping: api4datatug.ShippingRouteOptions{Service: service}, SharedProjectAssets: api4datatug.SharedProjectAssetRouteOptions{Service: service}, SharedProjectQueries: api4datatug.SharedProjectQueryRouteOptions{Service: project}, Detective: api4datatug.DetectiveRouteOptions{Service: service}})
	call := func(method, path string, query url.Values, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if body != nil {
			var err error
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		address := path
		if len(query) > 0 {
			address += "?" + query.Encode()
		}
		r := httptest.NewRequest(method, address, strings.NewReader(string(raw)))
		r.Header.Set("Authorization", "Bearer verified")
		r.Header.Set("Content-Type", "application/json")
		if body != nil && r.ContentLength <= 0 {
			t.Fatal("actual positive Content-Length required")
		}
		w := httptest.NewRecorder()
		handler := handlers[method+" "+path]
		if handler == nil {
			t.Fatal("missing canonical route")
		}
		handler(w, r)
		if w.Code != want {
			t.Fatalf("%s %s status%d: %s", method, path, w.Code, w.Body)
		}
		return w
	}
	scope := url.Values{"storage": {"firestore"}, "spaceID": {ref.SpaceID}, "project": {ref.ProjectID}}
	componentScope := scope.Clone()
	componentScope.Set("sourceId", models4datatug.ShippingSourceID)
	componentScope.Set("environment", "demo")
	call("GET", "/v0/datatug/shipping/component", componentScope, nil, 403)
	publication := models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "http-component-publish", Enabled: true}
	call("POST", "/v0/datatug/shipping/publication", nil, publication, 200)
	absent := call("GET", "/v0/datatug/shipping/component", componentScope, nil, 200)
	var state models4datatug.ShippingComponentState
	if json.Unmarshal(absent.Body.Bytes(), &state) != nil || state.Exists || state.Installation != nil {
		t.Fatal("authorized absence lost")
	}
	request := models4datatug.ShippingComponentInstallRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "http-component-install", ComponentID: state.Available.ComponentID, Version: state.Available.Version, ComponentDigest: state.Available.Digest}
	ack := call("POST", "/v0/datatug/shipping/component", nil, request, 200)
	var installed models4datatug.ShippingComponentInstallation
	if json.Unmarshal(ack.Body.Bytes(), &installed) != nil || installed.ActorID != projectActorTestID || installed.OperationID != request.OperationID || len(installed.QueryIDs) != 8 {
		t.Fatal("actual actor/operation or definitions lost")
	}
	current := call("GET", "/v0/datatug/shipping/component", componentScope, nil, 200)
	if json.Unmarshal(current.Body.Bytes(), &state) != nil || !state.Exists || state.Installation == nil || state.Installation.Digest != request.ComponentDigest {
		t.Fatal("current install metadata lost")
	}
	assetScope := scope.Clone()
	assetScope.Set("environment", "demo")
	assetScope.Set("id", "shipping")
	boardResponse := call("GET", "/v0/datatug/boards/board", assetScope, nil, 200)
	var board datatug.Board
	if json.Unmarshal(boardResponse.Body.Bytes(), &board) != nil || board.ID != "shipping" || boardResponse.Header().Get("X-Datatug-Asset-Revision") == "" {
		t.Fatal("canonical Board acknowledgement missing")
	}
	for _, id := range installed.EntityIDs {
		assetScope.Set("id", id)
		response := call("GET", "/v0/datatug/entities/entity", assetScope, nil, 200)
		var entity datatug.Entity
		if json.Unmarshal(response.Body.Bytes(), &entity) != nil || len(entity.Fields) != 1 {
			t.Fatal("semantic fields lost")
		}
	}
	for _, id := range installed.QueryIDs {
		queryScope := scope.Clone()
		queryScope.Set("id", id)
		response := call("GET", "/v0/datatug/queries/query_revision", queryScope, nil, 200)
		var query facade4datatug.SharedProjectQueryReadResult
		if json.Unmarshal(response.Body.Bytes(), &query) != nil || query.Revision == "" || len(query.Query) == 0 {
			t.Fatal("canonical saved query missing")
		}
	}
	detectiveResponse := call("GET", "/v0/datatug/detective/state", scope, nil, 200)
	var detectiveState detective.State
	if json.Unmarshal(detectiveResponse.Body.Bytes(), &detectiveState) != nil || len(detectiveState.Cases) != 0 {
		t.Fatal("installer created hidden Case")
	}
	found := false
	for _, check := range detectiveState.Checks {
		if check.ID == "shipping-request-received" {
			found = true
		}
		if check.ID == "shipping-carrier-assignment" {
			t.Fatal("later Check installed")
		}
	}
	if !found {
		t.Fatal("initial Check missing")
	}
	call("POST", "/v0/datatug/shipping/component", nil, request, 200)
	publication.OperationID = "http-component-disable"
	publication.ExpectedRevision = 1
	publication.Enabled = false
	call("POST", "/v0/datatug/shipping/publication", nil, publication, 200)
	call("POST", "/v0/datatug/shipping/component", nil, request, 403)
	call("GET", "/v0/datatug/shipping/component", componentScope, nil, 403)
}
