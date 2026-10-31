package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/datatug/backend/facade4datatug"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type rawEntityRouteFixture struct {
	*assetRouteFixture
	rawErr error
}

func (f *rawEntityRouteFixture) ReadProjectEntityDefinition(_ context.Context, actor, space, project, environment, id string) (facade4datatug.ProjectEntityDefinition, error) {
	if actor != "verified-actor" || space != "space" || project != "project" || environment != "dev" || id != "Country" {
		return facade4datatug.ProjectEntityDefinition{}, facade4datatug.ErrDetectiveUnauthorized
	}
	return facade4datatug.ProjectEntityDefinition{Entity: json.RawMessage(`{"id":"Country","title":"Country","extends":{"def":"pinned-schema"},"readOnly":true,"maximum":9007199254740993}`), Revision: "entity1-raw"}, f.rawErr
}
func TestCloudEntityHTTPRetainsRawDefinitionAndReadOnlyShape(t *testing.T) {
	verifySharedQueryActor(t)
	service := &rawEntityRouteFixture{assetRouteFixture: &assetRouteFixture{}}
	handler := sharedAssetRead(SharedProjectAssetRouteOptions{Service: service}, "entity", false, func(http.ResponseWriter, *http.Request) { t.Fatal("Cloud entity fell through provider") })
	for _, fail := range []bool{false, true} {
		if fail {
			service.rawErr = errors.New("private native body unavailable")
		}
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project&environment=dev&id=Country", nil))
		if fail {
			if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "pinned-schema") {
				t.Fatal(w.Code, w.Body.String())
			}
		} else if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"readOnly":true`) || !strings.Contains(w.Body.String(), `"extends"`) || !strings.Contains(w.Body.String(), "9007199254740993") || w.Header().Get("X-Datatug-Asset-Revision") != "entity1-raw" {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	assetHTTPError(w, facade4datatug.ErrProjectAssetReadOnly)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "asset_read_only") {
		t.Fatal(w.Code, w.Body.String())
	}
}
