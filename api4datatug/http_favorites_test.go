package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestFavoritesHTTPPersistsOnlyVerifiedActor(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	stubVerification(t, db)
	body := `{"expectedActor":"user1","userID":"victim","project":{"storeId":"github.com","projectId":"repo@org@demo"},"type":"board","id":"northwind","selected":true}`
	for _, write := range []bool{true, false} {
		w := httptest.NewRecorder()
		httpFavorites(write, func(ctx context.Context, _ dal.ReadwriteTransaction, actor string, project m.FavoriteProject, item m.Favorite) (func() error, error) {
			if actor != "user1" || project.ProjectID != "repo@org@demo" || item.ID != "northwind" {
				t.Fatal("incorrect admission scope")
			}
			return func() error { return ctx.Err() }, nil
		})(w, httptest.NewRequest(http.MethodPost, "/v0/datatug/favorites/set", strings.NewReader(body)))
		if w.Code != 200 {
			t.Fatalf("response %d %s", w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("private response cacheable")
		}
		if strings.Contains(w.Body.String(), "referenceVersion") || strings.Contains(w.Body.String(), "referenceKeys") {
			t.Fatal("private storage metadata leaked")
		}
		var response struct {
			Items []m.Favorite `json:"items"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Items) != 1 {
			t.Fatalf("response %s: %v", w.Body.String(), err)
		}
	}
	p := m.FavoriteProject{StoreID: "github.com", ProjectID: "repo@org@demo"}
	owner, _ := m.NewFavoritesRecord("user1", p)
	if err := db.Get(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	victim, _ := m.NewFavoritesRecord("victim", p)
	if err := db.Get(context.Background(), victim); err == nil {
		t.Fatal("body selected owner")
	}
}

type favoritesFailedDB struct{ dal.DB }

func (favoritesFailedDB) Get(context.Context, record.Record) error {
	return errors.New("private storage details")
}
func (favoritesFailedDB) RunReadwriteTransaction(context.Context, dal.RWTxWorker, ...dal.TransactionOption) error {
	return errors.New("private transaction details")
}

func TestFavoritesHTTPFailureBoundaries(t *testing.T) {
	body := `{"expectedActor":"user1","project":{"storeId":"github.com","projectId":"p"},"type":"board","id":"b","selected":true}`
	for _, test := range []struct {
		name        string
		actor       string
		unavailable bool
		failed      bool
		write       bool
		expected    int
	}{
		{"missing actor", "", false, false, false, 401},
		{"database unavailable", "user1", true, false, false, 503},
		{"read unavailable", "user1", false, true, false, 503},
		{"write unavailable", "user1", false, true, true, 503},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := verifyAuthenticatedRequestAndDecodeBody
			t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = original })
			verifyAuthenticatedRequestAndDecodeBody = func(w http.ResponseWriter, r *http.Request, _ verify.RequestOptions, request facade.Request) (facade.ContextWithUser, error) {
				if err := json.NewDecoder(r.Body).Decode(request); err != nil {
					return nil, err
				}
				db := sneatcoretesting.NewMemoryDB()
				if test.failed {
					db = favoritesFailedDB{db}
				}
				ctx := facade.WithSneatDB(context.Background(), db)
				if test.unavailable {
					ctx = facade.WithSneatDBProvider(context.Background(), func(context.Context) (dal.DB, error) { return nil, errors.New("private provider details") })
				}
				return facade.NewContextWithUser(ctx, userWithID{id: test.actor}), nil
			}
			w := httptest.NewRecorder()
			httpFavorites(test.write)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
			if w.Code != test.expected || strings.Contains(w.Body.String(), "private") {
				t.Fatalf("response %d %s", w.Code, w.Body.String())
			}
		})
	}
	t.Run("capacity", func(t *testing.T) {
		db := sneatcoretesting.NewMemoryDB()
		stubVerification(t, db)
		r, data := m.NewFavoritesRecord("user1", m.FavoriteProject{StoreID: "github.com", ProjectID: "p"})
		for i := 0; i < facade4datatug.MaxProjectFavorites; i++ {
			item := m.Favorite{Type: "board", ID: fmt.Sprint(i)}
			data.Items[item.Key()] = item
		}
		if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		httpFavorites(true)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != 409 || !strings.Contains(w.Body.String(), "favorites_limit") {
			t.Fatalf("response %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("required actor", func(t *testing.T) {
		if err := (&favoritesRequest{}).Validate(); err == nil {
			t.Fatal("missing expected actor accepted")
		}
	})
}

func TestFavoritesHTTPRejectsInvalidItem(t *testing.T) {
	stubVerification(t, sneatcoretesting.NewMemoryDB())
	for _, body := range []string{
		`{"expectedActor":"user1","project":{"storeId":"github","projectId":"p"},"type":"board","id":"x"}`,
		`{"expectedActor":"user1","project":{"storeId":"github","projectId":"p"},"type":"bad","id":"x","selected":true}`,
		`{"expectedActor":"user1","project":{"storeId":"agent","projectId":"p"},"type":"board","id":"x","selected":true}`,
	} {
		w := httptest.NewRecorder()
		httpFavorites(true)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != 400 {
			t.Fatalf("accepted invalid request %d %s", w.Code, body)
		}
	}
}

func TestFavoritesHTTPRejectsAnIntentFromAnotherAccount(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	stubVerification(t, db)
	w := httptest.NewRecorder()
	body := `{"expectedActor":"previous-account","project":{"storeId":"github.com","projectId":"p"},"type":"board","id":"b","selected":true}`
	httpFavorites(true)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "actor_changed") {
		t.Fatalf("response %d %s", w.Code, w.Body.String())
	}
	record, _ := m.NewFavoritesRecord("user1", m.FavoriteProject{StoreID: "github.com", ProjectID: "p"})
	if err := db.Get(context.Background(), record); err == nil {
		t.Fatal("old intent mutated new actor")
	}
}
