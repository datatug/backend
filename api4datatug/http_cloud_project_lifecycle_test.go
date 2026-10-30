package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"

	"github.com/datatug/backend/const4datatug"
	"github.com/datatug/backend/models4datatug"
)

// newCloudProject creates user1's personal cloud project "p1" through the real
// create handler, so the lifecycle calls act on records of their real shape.
func newCloudProject(t *testing.T) dal.DB {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	stubVerification(t, db)
	w := httptest.NewRecorder()
	httpPostCreateProject(fakeIDs{next: "p1"})(w, httptest.NewRequest(http.MethodPost,
		"/v0/datatug/projects/create_project?store=firestore", strings.NewReader(`{"title":"P1"}`)))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	return db
}

func lifecycleCall(handler http.HandlerFunc, query, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/v0/datatug/projects/x"+query, strings.NewReader(body)))
	return w
}

func errorCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return body.Error.Code
}

func TestHttpPostDeleteProject_deletesEmptyProject(t *testing.T) {
	db := newCloudProject(t)
	w := lifecycleCall(httpPostDeleteProject(CloudProjectLifecycleRouteOptions{}), "?store=firestore", `{"project":"p1"}`)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	r, _ := models4datatug.NewProjectRecord("p1")
	if err := db.Get(context.Background(), r); !record.IsNotFound(err) {
		t.Errorf("project still readable: %v", err)
	}
}

func TestHttpPostDeleteProject_refusesProjectWithContent(t *testing.T) {
	db := newCloudProject(t)
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, models4datatug.NewProjectKey("p1"), []update.Update{update.ByFieldName("environmentOrder", []string{"dev"})})
	}); err != nil {
		t.Fatal(err)
	}
	w := lifecycleCall(httpPostDeleteProject(CloudProjectLifecycleRouteOptions{}), "?store=firestore", `{"project":"p1"}`)
	if w.Code != http.StatusConflict || errorCode(t, w) != "project_not_empty" {
		t.Fatalf("got %d %s, want 409 project_not_empty", w.Code, w.Body.String())
	}
}

func TestHttpPostArchiveProject_archivesAndRestores(t *testing.T) {
	db := newCloudProject(t)
	brief := func() *models4datatug.ProjectBrief {
		r, ext := models4datatug.NewUserExtRecord("user1", const4datatug.ExtensionID)
		if err := db.Get(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		return ext.Stores[models4datatug.FirestoreStoreID].Projects["p1"]
	}
	if w := lifecycleCall(httpPostArchiveProject(CloudProjectLifecycleRouteOptions{}), "?store=firestore", `{"project":"p1","archived":true}`); w.Code != http.StatusNoContent {
		t.Fatalf("archive: %d %s", w.Code, w.Body.String())
	}
	if !brief().Archived {
		t.Error("brief not archived")
	}
	if w := lifecycleCall(httpPostArchiveProject(CloudProjectLifecycleRouteOptions{}), "?store=firestore", `{"project":"p1","archived":false}`); w.Code != http.StatusNoContent {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	if brief().Archived {
		t.Error("brief still archived")
	}
}

func TestHttpProjectLifecycle_clientErrors(t *testing.T) {
	newCloudProject(t)
	for name, tc := range map[string]struct {
		query, body string
		status      int
		code        string
	}{
		"missing project": {"?store=firestore", `{"project":"nope","archived":true}`, http.StatusNotFound, "not_found"},
		"other store":     {"?store=github.com", `{"project":"p1"}`, http.StatusBadRequest, ""},
		"no store":        {"", `{"project":"p1"}`, http.StatusBadRequest, ""},
		"bad project id":  {"?store=firestore", `{"project":"../p1"}`, http.StatusBadRequest, ""},
	} {
		for handlerName, handler := range map[string]http.HandlerFunc{"delete": httpPostDeleteProject(CloudProjectLifecycleRouteOptions{}), "archive": httpPostArchiveProject(CloudProjectLifecycleRouteOptions{})} {
			t.Run(handlerName+"/"+name, func(t *testing.T) {
				w := lifecycleCall(handler, tc.query, tc.body)
				if w.Code != tc.status {
					t.Fatalf("status = %d, want %d; body: %s", w.Code, tc.status, w.Body.String())
				}
				if tc.code != "" && errorCode(t, w) != tc.code {
					t.Errorf("code = %q, want %q", errorCode(t, w), tc.code)
				}
			})
		}
	}
}

// archive_project without "archived" must not be read as a restore.
func TestHttpPostArchiveProject_requiresArchived(t *testing.T) {
	newCloudProject(t)
	w := lifecycleCall(httpPostArchiveProject(CloudProjectLifecycleRouteOptions{}), "?store=firestore", `{"project":"p1"}`)
	if w.Code != http.StatusBadRequest || errorCode(t, w) != "archived_required" {
		t.Fatalf("got %d %s, want 400 archived_required", w.Code, w.Body.String())
	}
}

type lifecycleBrokenDB struct{ dal.DB }

func (lifecycleBrokenDB) RunReadwriteTransaction(context.Context, dal.RWTxWorker, ...dal.TransactionOption) error {
	return errors.New("database down")
}

func TestHttpProjectLifecycle_serverErrors(t *testing.T) {
	stubWithContext := func(t *testing.T, withDB func(context.Context) context.Context) {
		orig := verifyAuthenticatedRequestAndDecodeBody
		t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = orig })
		verifyAuthenticatedRequestAndDecodeBody = func(
			_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions, body facade.Request,
		) (facade.ContextWithUser, error) {
			if err := json.NewDecoder(r.Body).Decode(body); err != nil {
				return nil, err
			}
			return facade.NewContextWithUser(withDB(r.Context()), facade.NewUserContext("user1")), nil
		}
	}
	t.Run("no database", func(t *testing.T) {
		stubWithContext(t, func(ctx context.Context) context.Context {
			return facade.WithSneatDBProvider(ctx, func(context.Context) (dal.DB, error) { return nil, errors.New("no database") })
		})
		if w := lifecycleCall(httpPostDeleteProject(CloudProjectLifecycleRouteOptions{}), "?store=firestore", `{"project":"p1"}`); w.Code < 500 {
			t.Fatalf("status = %d, want a server error", w.Code)
		}
	})
	t.Run("transaction failure", func(t *testing.T) {
		stubWithContext(t, func(ctx context.Context) context.Context {
			return facade.WithSneatDB(ctx, lifecycleBrokenDB{sneatcoretesting.NewMemoryDB()})
		})
		if w := lifecycleCall(httpPostArchiveProject(CloudProjectLifecycleRouteOptions{}), "?store=firestore", `{"project":"p1","archived":true}`); w.Code < 500 {
			t.Fatalf("status = %d, want a server error", w.Code)
		}
	})
}
