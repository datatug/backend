package api4datatug

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type favoriteAdmissionPort struct {
	SharedProjectQueryRouteService
	allow bool
	calls int
}

func (p *favoriteAdmissionPort) PrepareFavoriteTarget(ctx context.Context, tx dal.ReadwriteTransaction, actor string, project m.FavoriteProject, item m.Favorite) (func() error, error) {
	p.calls++
	if tx == nil || actor != "user1" || project != (m.FavoriteProject{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "project"}) || item.Type != "query" || item.ID != "reference/query" || !p.allow {
		return nil, facade4datatug.ErrFavoriteTargetUnavailable
	}
	return func() error { return ctx.Err() }, nil
}

func TestRegisteredFavoritesRouteUsesOwningTargetAuthority(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	stubVerification(t, db)
	port := &favoriteAdmissionPort{}
	handlers := map[string]http.HandlerFunc{}
	RegisterHttpRoutesWithOptions(func(method, path string, handler http.HandlerFunc) { handlers[method+" "+path] = handler }, nil,
		RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: port}})
	handler := handlers["POST /v0/datatug/favorites/set"]
	if handler == nil {
		t.Fatal("favorite mutation route missing")
	}
	request := func(selected bool) *httptest.ResponseRecorder {
		value := "false"
		if selected {
			value = "true"
		}
		body := `{"expectedActor":"user1","project":{"storeId":"firestore","spaceID":"space","projectId":"project"},"type":"query","id":"reference/query","selected":` + value + `}`
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, "/v0/datatug/favorites/set", strings.NewReader(body)))
		return w
	}
	if denied := request(true); denied.Code != http.StatusConflict || !strings.Contains(denied.Body.String(), "favorite_target_unavailable") || port.calls != 1 {
		t.Fatalf("unverified target accepted: %d %s calls=%d", denied.Code, denied.Body.String(), port.calls)
	}
	port.allow = true
	if added := request(true); added.Code != http.StatusOK || port.calls != 2 || !strings.Contains(added.Body.String(), "reference/query") {
		t.Fatalf("verified target not admitted: %d %s calls=%d", added.Code, added.Body.String(), port.calls)
	}
	port.allow = false
	if removed := request(false); removed.Code != http.StatusOK || port.calls != 2 || strings.Contains(removed.Body.String(), "reference/query") {
		t.Fatalf("removal required lost target authority: %d %s calls=%d", removed.Code, removed.Body.String(), port.calls)
	}
}

func TestFavoriteAdmissionWithoutOwningServiceFailsClosed(t *testing.T) {
	admit := favoriteAdmissionForOptions(RouteOptions{})
	if persist, err := admit(context.Background(), nil, "actor", m.FavoriteProject{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "project"}, m.Favorite{Type: "board", ID: "board"}); persist != nil || err != facade4datatug.ErrFavoriteTargetUnavailable {
		t.Fatalf("unconfigured target authority admitted: persist=%t error=%v", persist != nil, err)
	}
}
