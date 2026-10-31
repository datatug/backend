package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type visibilityFolderRouteService struct {
	*sharedQueryRouteServiceFake
	folderErr error
}

func (s *visibilityFolderRouteService) ListSharedProjectQueryFolders(_ context.Context, actor, space, project string) ([]string, error) {
	s.capture(actor, space, project)
	return []string{"reports/empty"}, s.folderErr
}
func TestVisibilityFolderProjectionUsesCurrentScopeAndRejectsPartialDiscovery(t *testing.T) {
	verifySharedQueryActor(t)
	service := &visibilityFolderRouteService{sharedQueryRouteServiceFake: &sharedQueryRouteServiceFake{}}
	handler := httpGetSharedProjectAllQueries(SharedProjectQueryRouteOptions{Service: service})
	for _, fail := range []bool{false, true} {
		if fail {
			service.folderErr = datatug.ErrProjectUsageIncomplete
		}
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
		if fail {
			if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), `"folders"`) {
				t.Fatal("failed discovery leaked partial list", w.Code, w.Body.String())
			}
		} else if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"empty"`) {
			t.Fatal("explicit empty folder missing", w.Code, w.Body.String())
		}
		if service.actorID != "verified-actor" || service.spaceID != "space" || service.projectID != "project" {
			t.Fatal("projection used unverified scope")
		}
	}
	w := httptest.NewRecorder()
	writeSharedProjectQueryError(w, datatug.ErrProjectObjectReferenced)
	if w.Code != http.StatusConflict {
		t.Fatal(w.Code, w.Body.String())
	}
}

type visibilityDetectiveRouteService struct {
	*detectiveContractRecorder
	projectionErr error
}

func (s *visibilityDetectiveRouteService) DetectiveStateVisibilityJSON(_ context.Context, actor, space, project string, value detective.State) (json.RawMessage, error) {
	if actor != "verified-actor" || space != "space" || project != "project" {
		return nil, facade4datatug.ErrDetectiveUnauthorized
	}
	return json.RawMessage(`{"checks":[{"id":"retained","archived":true}]}`), s.projectionErr
}
func TestVisibilityDetectiveProjectionFailuresDoNotPublishUnannotatedDefinitions(t *testing.T) {
	verifySharedQueryActor(t)
	service := &visibilityDetectiveRouteService{detectiveContractRecorder: &detectiveContractRecorder{}}
	for _, fail := range []bool{false, true} {
		if fail {
			service.projectionErr = datatug.ErrProjectUsageIncomplete
		}
		w := httptest.NewRecorder()
		httpGetDetectiveState(DetectiveRouteOptions{Service: service})(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
		if fail {
			if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "retained") {
				t.Fatal(w.Code, w.Body.String())
			}
		} else if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"archived":true`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
func TestVisibilityCloudCopyReaderUsesExactPinnedSource(t *testing.T) {
	stubVerification(t, sneatcoretesting.NewMemoryDB())
	source := m.GitHubProjectCloneSource{Kind: "github-project", RepositoryID: 330379815, Owner: "datatug", Name: "datatug-demo-project", Folder: "demo-project-1", Branch: "main", Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40)}
	original := clonePublicCloudDemo
	t.Cleanup(func() { clonePublicCloudDemo = original })
	reads := 0
	clonePublicCloudDemo = func(ctx context.Context, commit, tree string) (map[string][]byte, error) {
		reads++
		if ctx == nil || commit != source.Commit || tree != source.Tree {
			t.Fatal("clone callback lost immutable source identity")
		}
		return map[string][]byte{"datatug-project.json": []byte(`{"version":"1.2.3"}`)}, nil
	}
	service := &cloudProjectRouteFake{}
	body, _ := json.Marshal(map[string]any{"commandID": "copy-reader", "title": "Copied", "source": source})
	w := postShared(httpPostCreateCloudProject(CloudProjectRouteOptions{Service: service}), string(body))
	if w.Code != http.StatusCreated || service.create.Clone == nil {
		t.Fatal(w.Code, w.Body.String())
	}
	files, err := service.create.Clone.ReadFiles(context.Background())
	if err != nil || reads != 1 || !strings.Contains(string(files["datatug-project.json"]), "1.2.3") {
		t.Fatal(files, err)
	}
	if err = (CloudProjectLifecycleRequest{StoreID: m.FirestoreStoreID, Project: "project", Branch: "work"}).Validate(); err == nil {
		t.Fatal("Cloud branch selector accepted")
	}
}
func TestVisibilitySessionProjectionUsesVerifiedSourceAndPreservesPrivateStorage(t *testing.T) {
	verifySharedQueryActor(t)
	mount := sessionContextUnitMount{db: sneatcoretesting.NewMemoryDB(), id: "mounted", engine: "memory"}
	repo, err := sessioncontext.NewDALRepository(mount, nil)
	if err != nil {
		t.Fatal(err)
	}
	service, _ := sessioncontext.NewService(repo, func(context.Context, sessioncontext.Access) error { return nil })
	principal := sessioncontext.Principal{Actor: "verified-actor", DatabaseID: "mounted", ProjectID: "project"}
	_, err = service.Execute(context.Background(), principal, sessioncontext.Command{OpID: "create", Action: "createSession", SessionID: "retained", BagID: "bag", Title: "Private title", DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Scope: &sessioncontext.Scope{EnvironmentID: "dev", IdentityDomain: "source-dev"}})
	if err != nil {
		t.Fatal(err)
	}
	selected := facade4datatug.SessionOperationScope{Storage: m.FirestoreStoreID, Project: "project", SpaceID: "space", ProjectID: "project"}
	fail := false
	calls := 0
	options := SessionContextRouteOptions{Resolve: func(_ context.Context, actor string, source SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		if actor != "verified-actor" || source.Project != "project" {
			t.Fatal("unverified source admission")
		}
		return service, principal, SessionContextCapabilities{OperationScope: &selected}, nil
	}, ActiveSessions: func(_ context.Context, source datatug.ProjectLifecycleScope, owned facade4datatug.SessionOperationScope, items []sessioncontext.Session) ([]sessioncontext.Session, error) {
		calls++
		if source.ActorID != principal.Actor || source.Storage != m.FirestoreStoreID || source.SpaceID != "space" || source.Project != "project" || owned != selected || len(items) != 1 {
			t.Fatal("projection lost source/owning namespace", source, owned, items)
		}
		if fail {
			return nil, errors.New("visibility lookup failed")
		}
		return []sessioncontext.Session{}, nil
	}}
	for _, failure := range []bool{false, true} {
		fail = failure
		w := httptest.NewRecorder()
		sessionContextHandler(options, "/v0/datatug/session-context")(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/session-context/sessions?storage=firestore&spaceID=space&project=project&databaseId=mounted&projectId=project", nil))
		if failure {
			if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "Private title") {
				t.Fatal(w.Code, w.Body.String())
			}
		} else if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"items":[]`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if calls != 2 {
		t.Fatal("source metadata projection was skipped")
	}
	if _, err = service.GetSnapshot(context.Background(), principal, "retained"); err != nil {
		t.Fatal("projection changed private storage", err)
	}
}
