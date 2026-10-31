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

func TestHttpPostDeleteProject_preservesUnverifiedEmptyProject(t *testing.T) {
	db := newCloudProject(t)
	w := lifecycleCall(httpPostDeleteProject(CloudProjectLifecycleRouteOptions{}), "?store=firestore", `{"project":"p1"}`)
	if w.Code != http.StatusServiceUnavailable || errorCode(t, w) != "references_incomplete" {
		t.Fatalf("got %d %s, want 503 references_incomplete", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	r, _ := models4datatug.NewProjectRecord("p1")
	if err := db.Get(context.Background(), r); err != nil {
		t.Errorf("unverified project was removed: %v", err)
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
	if w.Code != http.StatusServiceUnavailable || errorCode(t, w) != "references_incomplete" {
		t.Fatalf("got %d %s, want 503 references_incomplete", w.Code, w.Body.String())
	}
}

func TestHttpPostDeleteProject_unverifiedPersonalPathNeverResolvesDatabase(t *testing.T) {
	for _, body := range []string{`{"project":"p1"}`, `{"project":"p1","spaceID":""}`, `{"project":"p1","archived":true,"confirmTitle":"P1"}`} {
		t.Run(body, func(t *testing.T) {
			original := verifyAuthenticatedRequestAndDecodeBody
			t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = original })
			databaseCalls := 0
			verifyAuthenticatedRequestAndDecodeBody = func(w http.ResponseWriter, r *http.Request, _ verify.RequestOptions, request facade.Request) (facade.ContextWithUser, error) {
				if err := json.NewDecoder(r.Body).Decode(request); err != nil {
					t.Fatal(err)
				}
				if err := request.Validate(); err != nil {
					t.Fatal(err)
				}
				ctx := facade.WithSneatDBProvider(r.Context(), func(context.Context) (dal.DB, error) {
					databaseCalls++
					return nil, errors.New("personal deletion must not access storage")
				})
				return facade.NewContextWithUser(ctx, facade.NewUserContext("user1")), nil
			}
			w := lifecycleCall(httpPostDeleteProject(CloudProjectLifecycleRouteOptions{}), "?store=firestore", body)
			if w.Code != http.StatusServiceUnavailable || errorCode(t, w) != "references_incomplete" || databaseCalls != 0 {
				t.Fatalf("got status=%d body=%s databaseCalls=%d", w.Code, w.Body.String(), databaseCalls)
			}
		})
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
				if handlerName == "delete" && name == "missing project" {
					if w.Code != http.StatusServiceUnavailable || errorCode(t, w) != "references_incomplete" {
						t.Fatalf("got %d %s, want 503 references_incomplete", w.Code, w.Body.String())
					}
					return
				}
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
		if w := lifecycleCall(httpPostArchiveProject(CloudProjectLifecycleRouteOptions{}), "?store=firestore", `{"project":"p1","archived":true}`); w.Code < 500 {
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

func TestHttpPostArchiveProject_GitHubOnlyChangesExistingOwnIndex(t *testing.T) {
	db := newCloudProject(t)
	ctx := context.Background()
	indexRecord, _ := models4datatug.NewUserExtRecord("user1", const4datatug.ExtensionID)
	const project = "demo@datatug@demo-project-1"
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, indexRecord.Key(), []update.Update{update.ByFieldPath([]string{"stores", models4datatug.GithubStoreID}, &models4datatug.StoreBrief{Type: "github", Projects: map[string]*models4datatug.ProjectBrief{project: {Title: "Demo", Storage: models4datatug.GithubStoreID, Branch: "main", Access: "public"}}})})
	}); err != nil {
		t.Fatal(err)
	}
	handler := httpPostArchiveProject(CloudProjectLifecycleRouteOptions{})
	for _, archived := range []bool{true, true, false} {
		body, _ := json.Marshal(map[string]any{"project": project, "branch": "main", "archived": archived})
		w := lifecycleCall(handler, "?store=github.com", string(body))
		if w.Code != http.StatusNoContent {
			t.Fatalf("%v: %d %s", archived, w.Code, w.Body.String())
		}
		record, index := models4datatug.NewUserExtRecord("user1", const4datatug.ExtensionID)
		if err := db.Get(ctx, record); err != nil {
			t.Fatal(err)
		}
		brief := index.Stores[models4datatug.GithubStoreID].Projects[project]
		if brief.Archived != archived || brief.Branch != "main" || brief.Access != "public" {
			t.Fatalf("unexpected brief: %+v", brief)
		}
	}
	for _, tc := range []struct {
		project, branch string
		status          int
	}{{project, "other", 409}, {project, "", 409}, {"unknown@datatug@demo-project-1", "main", 404}} {
		body, _ := json.Marshal(map[string]any{"project": tc.project, "branch": tc.branch, "archived": true})
		w := lifecycleCall(handler, "?store=github.com", string(body))
		if w.Code != tc.status {
			t.Fatalf("%+v: %d %s", tc, w.Code, w.Body.String())
		}
	}
}
