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

type assetRouteFixture struct {
	err    error
	calls  int
	actor  string
	board  datatug.Board
	entity datatug.Entity
	card   datatug.Card
}

func (f *assetRouteFixture) ReadProjectBoard(_ context.Context, a, _, _, _, _ string) (dto.SaveBoardResponse, error) {
	f.calls++
	f.actor = a
	return dto.SaveBoardResponse{Board: f.board, Revision: "revision"}, f.err
}
func (f *assetRouteFixture) ListProjectBoards(_ context.Context, a, _, _, _ string) ([]datatug.ProjBoardBrief, error) {
	f.calls++
	f.actor = a
	return []datatug.ProjBoardBrief{}, f.err
}
func (f *assetRouteFixture) ReadProjectCard(_ context.Context, a, _, _, _, _ string) (dto.SaveCardResponse, error) {
	f.calls++
	f.actor = a
	return dto.SaveCardResponse{Card: f.card, Revision: "revision"}, f.err
}
func (f *assetRouteFixture) ListProjectCards(_ context.Context, a, _, _, _ string) ([]datatug.CardBrief, error) {
	f.calls++
	f.actor = a
	return []datatug.CardBrief{}, f.err
}
func (f *assetRouteFixture) SaveProjectCard(_ context.Context, a, _ string, r dto.SaveCardRequest) (dto.SaveCardResponse, error) {
	f.calls++
	f.actor = a
	return dto.SaveCardResponse{Card: r.Card}, f.err
}
func (f *assetRouteFixture) ReadProjectEntity(_ context.Context, a, _, _, _, _ string) (dto.SaveEntityResponse, error) {
	f.calls++
	f.actor = a
	return dto.SaveEntityResponse{Entity: f.entity, Revision: "revision"}, f.err
}
func (f *assetRouteFixture) ListProjectEntities(_ context.Context, a, _, _, _ string) ([]datatug.ProjEntityBrief, error) {
	f.calls++
	f.actor = a
	return []datatug.ProjEntityBrief{}, f.err
}
func (f *assetRouteFixture) SaveProjectBoard(_ context.Context, a, _ string, r dto.SaveBoardRequest) (dto.SaveBoardResponse, error) {
	f.calls++
	f.actor = a
	return dto.SaveBoardResponse{Board: r.Board}, f.err
}
func (f *assetRouteFixture) SaveProjectEntity(_ context.Context, a, _ string, r dto.SaveEntityRequest) (dto.SaveEntityResponse, error) {
	f.calls++
	f.actor = a
	return dto.SaveEntityResponse{Entity: r.Entity}, f.err
}
func assetRouteAuth(t *testing.T) {
	setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	})
}
func TestSharedAssetHTTPReadConditionalRechecksAdmission(t *testing.T) {
	assetRouteAuth(t)
	f := &assetRouteFixture{}
	f.board.ID = "b"
	f.board.Title = "Protected title"
	for _, kind := range []string{"board", "entity", "card"} {
		for _, list := range []bool{false, true} {
			url := "/?storage=firestore&spaceID=space&project=project&environment=demo"
			if !list {
				url += "&id=b"
			}
			handler := sharedAssetRead(SharedProjectAssetRouteOptions{Service: f}, kind, list, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected fallback") })
			r := httptest.NewRequest("GET", url, nil)
			w := httptest.NewRecorder()
			handler(w, r)
			if w.Code != 200 || f.actor != "verified-actor" {
				t.Fatalf("read %d %s", w.Code, w.Body)
			}
			if w.Header().Get("Cache-Control") != "no-store, no-transform" {
				t.Fatalf("%s response permits representation transformation: %q", kind, w.Header().Get("Cache-Control"))
			}
			if !list {
				revision := w.Header().Get("X-Datatug-Asset-Revision")
				if revision == "" || w.Header().Get("ETag") != `"`+revision+`"` {
					t.Fatalf("%s revision lacks matching strong ETag: %q / %q", kind, revision, w.Header().Get("ETag"))
				}
				for _, candidate := range []string{`W/"revision"`, `"different-revision"`} {
					r.Header.Set("If-None-Match", candidate)
					unchanged := httptest.NewRecorder()
					handler(unchanged, r)
					if unchanged.Code != http.StatusOK || unchanged.Header().Get("ETag") != `"`+revision+`"` || unchanged.Header().Get("Cache-Control") != "no-store, no-transform" {
						t.Fatalf("%s weakened strong conditional identity for %q: %d %v", kind, candidate, unchanged.Code, unchanged.Header())
					}
				}
				r.Header.Set("If-None-Match", `"revision"`)
				w = httptest.NewRecorder()
				before := f.calls
				handler(w, r)
				if w.Code != 304 || f.calls != before+1 || w.Header().Get("Cache-Control") != "no-store, no-transform" || w.Header().Get("ETag") != `"revision"` || w.Header().Get("X-Datatug-Asset-Revision") != "revision" {
					t.Fatal("conditional bypass")
				}
			}
			f.err = facade4datatug.ErrDetectiveUnauthorized
			w = httptest.NewRecorder()
			handler(w, r)
			if w.Code != 403 || w.Header().Get("ETag") != "" || strings.Contains(w.Body.String(), "Protected") {
				t.Fatalf("leak %d %s", w.Code, w.Body)
			}
			f.err = nil
		}
	}
}
func TestSharedAssetHTTPReadValidationAndFallback(t *testing.T) {
	assetRouteAuth(t)
	f := &assetRouteFixture{}
	fallback := false
	sharedAssetRead(SharedProjectAssetRouteOptions{}, "board", false, func(http.ResponseWriter, *http.Request) { fallback = true })(httptest.NewRecorder(), httptest.NewRequest("GET", "/?storage=github", nil))
	if !fallback {
		t.Fatal("missing GitHub fallback")
	}
	for _, query := range []string{"storage=firestore&spaceID=s&project=p", "storage=firestore&spaceID=s&project=p&environment=demo&environment=qa&id=b", "storage=firestore&spaceID=s&project=p&environment=demo&id=b&actor=forged"} {
		w := httptest.NewRecorder()
		sharedAssetRead(SharedProjectAssetRouteOptions{Service: f}, "board", false, nil)(w, httptest.NewRequest("GET", "/?"+query, nil))
		if w.Code != 400 {
			t.Fatalf("validation %d", w.Code)
		}
	}
	w := httptest.NewRecorder()
	sharedAssetRead(SharedProjectAssetRouteOptions{}, "board", false, nil)(w, httptest.NewRequest("GET", "/?storage=firestore", nil))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	f.board.Title = strings.Repeat("x", maxProjectAssetResponse+1)
	w = httptest.NewRecorder()
	sharedAssetRead(SharedProjectAssetRouteOptions{Service: f}, "board", false, nil)(w, httptest.NewRequest("GET", "/?storage=firestore&spaceID=s&project=p&environment=demo&id=b", nil))
	if w.Code != 409 {
		t.Fatalf("large %d", w.Code)
	}
}
func TestSharedAssetHTTPWriteStrictEnvelopeAndConflicts(t *testing.T) {
	assetRouteAuth(t)
	f := &assetRouteFixture{}
	for _, kind := range []string{"board", "entity", "card"} {
		handler := httpPostSharedProjectAsset(SharedProjectAssetRouteOptions{Service: f}, kind)
		for _, tc := range []struct {
			body, url, mime string
			status          int
		}{{`{"spaceID":"s","storage":"firestore","project":"p","environment":"demo","operationId":"save","ifNoneMatch":true,"` + kind + `":{"id":"b","title":"Board"}}`, "/", "application/json", 200}, {`{"spaceID":"s","unknown":true}`, "/", "application/json", 400}, {`{} {}`, "/", "application/json", 400}, {`{"spaceID":"s","spaceID":"forged"}`, "/", "application/json", 400}, {`{`, "/", "application/json", 400}, {strings.Repeat("x", 256<<10+1), "/", "application/json", 400}, {`{}`, "/?actor=forged", "application/json", 400}, {`{}`, "/", "text/plain", 400}} {
			r := httptest.NewRequest("POST", tc.url, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.mime)
			w := httptest.NewRecorder()
			handler(w, r)
			if w.Code != tc.status {
				t.Fatalf("%s: got %d %s", tc.body[:min(len(tc.body), 80)], w.Code, w.Body)
			}
		}
		f.err = dto.ErrAssetRevisionConflict
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != 409 {
			t.Fatal(w.Code)
		}
		f.err = nil
	}
	for _, err := range []error{dto.ErrOperationConflict, facade4datatug.ErrDetectiveUnauthorized} {
		w := httptest.NewRecorder()
		assetHTTPError(w, err)
		if w.Code != 409 && w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	w := httptest.NewRecorder()
	httpPostSharedProjectAsset(SharedProjectAssetRouteOptions{}, "board")(w, httptest.NewRequest("POST", "/", nil))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(401)
		return nil, errors.New("unauthorized")
	})

	for _, nilUser := range []bool{false, true} {
		if nilUser {
			setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
				return facade.NewContextWithUser(context.Background(), nil), nil
			})
		}
		get := httptest.NewRequest("GET", "/?storage=firestore&spaceID=s&project=p&environment=demo&id=b", nil)
		post := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
		post.Header.Set("Content-Type", "application/json")
		for i, h := range []http.HandlerFunc{sharedAssetRead(SharedProjectAssetRouteOptions{Service: f}, "board", false, nil), httpPostSharedProjectAsset(SharedProjectAssetRouteOptions{Service: f}, "board")} {
			w := httptest.NewRecorder()
			r := get
			if i == 1 {
				r = post
			}
			h(w, r)
			if w.Code != 401 && w.Code != 403 {
				t.Fatal(w.Code)
			}
		}
	}
}
