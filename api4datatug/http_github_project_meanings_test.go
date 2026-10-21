package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type githubMeaningRouteRepository struct {
	routeQueryRepository
	err   error
	calls int
}

func (r *githubMeaningRouteRepository) ChangeMeanings(_ context.Context, _, _, _, _ string, w datatug.ProjectMeaningWrite, admit func() error) (datatug.ProjectMeaningAck, error) {
	r.calls++
	if err := admit(); err != nil {
		return datatug.ProjectMeaningAck{}, err
	}
	return datatug.ProjectMeaningAck{Receipt: w.OperationID}, r.err
}
func TestGitHubMeaningsPrivateCatalogAndDurableDispatch(t *testing.T) {
	stubRoutePrincipal(t)
	options, _, service := routeOptions(t, githubauth4datatug.RepositoryWrite)
	repo := &githubMeaningRouteRepository{}
	options.queryRepositoryOverride = func(context.Context, string, int64, string, string) (facade4datatug.GitHubQueryRepository, error) {
		return repo, nil
	}
	read := httpGetProjectMeanings(SharedProjectMeaningRouteOptions{}, options)
	w := httptest.NewRecorder()
	read(w, httptest.NewRequest("GET", "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"writable":true`) || !strings.Contains(w.Body.String(), `"branch":"work"`) || service.readCalls != 1 {
		t.Fatalf("private catalog %d %s", w.Code, w.Body)
	}
	service.writeErr = facade4datatug.ErrSharedProjectUnauthorized
	w = httptest.NewRecorder()
	read(w, httptest.NewRequest("GET", "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"writable":false`) {
		t.Fatalf("read-only catalog %d %s", w.Code, w.Body)
	}
	service.writeErr = nil
	body := `{"storage":"github.com","project":"repo@owner@datatug","branch":"work","operationId":"operation-1","ifMatch":"revision","change":{"action":"add-entity","conceptId":"person","name":"Person","description":"Person"}}`
	request := httptest.NewRequest("POST", "/", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	httpPostProjectMeanings(SharedProjectMeaningRouteOptions{}, options)(w, request)
	if w.Code != 200 || repo.calls != 1 || !strings.Contains(w.Body.String(), `"receipt":"operation-1"`) {
		t.Fatalf("private write %d %s", w.Code, w.Body)
	}
	service.readErr = facade4datatug.ErrSharedProjectUnauthorized
	w = httptest.NewRecorder()
	read(w, httptest.NewRequest("GET", "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
	if w.Code != 403 {
		t.Fatalf("private auth %d", w.Code)
	}
}
func TestGitHubMeaningScopeValidationAndErrors(t *testing.T) {
	stubRoutePrincipal(t)
	options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
	read := httpGetGitHubProjectMeanings(options)
	for _, query := range []string{"storage=github.com&project=repo@owner@datatug", "storage=github.com&project=repo@owner@datatug&branch=work&branch=other", "storage=github.com&project=repo@owner@datatug&branch=work&actor=forged", "storage=github.com&project=invalid&branch=work"} {
		w := httptest.NewRecorder()
		read(w, httptest.NewRequest("GET", "/?"+query, nil))
		if w.Code != 400 {
			t.Fatalf("invalid scope %d %s", w.Code, w.Body)
		}
	}
	provider.resolveErr = githubauth4datatug.ErrGitHubPermissionDenied
	w := httptest.NewRecorder()
	read(w, httptest.NewRequest("GET", "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	provider.resolveErr = nil
	service.readErr = errors.New("private token detail")
	w = httptest.NewRecorder()
	read(w, httptest.NewRequest("GET", "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
	if w.Code == 200 || strings.Contains(w.Body.String(), "token detail") {
		t.Fatalf("error leak %d %s", w.Code, w.Body)
	}
	for _, err := range []error{datatug.ErrMeaningConflict, datatug.ErrMeaningReferenced, facade4datatug.ErrGitHubQueryInvalid, facade4datatug.ErrSharedProjectUnauthorized} {
		w = httptest.NewRecorder()
		meaningGitHubWriteError(w, err)
		if w.Code == 200 {
			t.Fatal(err)
		}
	}
}

func TestGitHubMeaningHTTPFailureBoundaries(t *testing.T) {
	stubRoutePrincipal(t)
	options, provider, _ := routeOptions(t, githubauth4datatug.RepositoryWrite)
	valid := sharedProjectMeaningWrite{Storage: "github.com", Project: "repo@owner@datatug", Branch: "work", ProjectMeaningWrite: datatug.ProjectMeaningWrite{OperationID: "operation-1", IfMatch: "revision", Change: datatug.ProjectMeaningAction{Action: "add-entity", ConceptID: "person", Name: "Person"}}}
	request := httptest.NewRequest("POST", "/", nil)
	for _, tc := range []struct {
		name      string
		configure func(*GitHubProjectRouteOptions, *routeProvider)
		body      sharedProjectMeaningWrite
	}{
		{"unbound", func(o *GitHubProjectRouteOptions, _ *routeProvider) { *o = GitHubProjectRouteOptions{} }, valid},
		{"missing-branch", func(*GitHubProjectRouteOptions, *routeProvider) {}, func() sharedProjectMeaningWrite { v := valid; v.Branch = ""; return v }()},
		{"resolve-denied", func(_ *GitHubProjectRouteOptions, p *routeProvider) {
			p.resolveErr = githubauth4datatug.ErrGitHubPermissionDenied
		}, valid},
		{"write-denied", func(o *GitHubProjectRouteOptions, _ *routeProvider) {
			o.queryRepositoryOverride = func(context.Context, string, int64, string, string) (facade4datatug.GitHubQueryRepository, error) {
				return nil, githubauth4datatug.ErrGitHubPermissionDenied
			}
		}, valid},
		{"unsupported", func(*GitHubProjectRouteOptions, *routeProvider) {}, valid},
		{"mutation-refused", func(o *GitHubProjectRouteOptions, _ *routeProvider) {
			o.queryRepositoryOverride = func(context.Context, string, int64, string, string) (facade4datatug.GitHubQueryRepository, error) {
				return &githubMeaningRouteRepository{err: datatug.ErrMeaningReferenced}, nil
			}
		}, valid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, p, _ := routeOptions(t, githubauth4datatug.RepositoryWrite)
			tc.configure(&o, p)
			w := httptest.NewRecorder()
			postGitHubProjectMeanings(w, request, o, "firebase-actor", tc.body)
			if w.Code == 200 {
				t.Fatalf("failure acknowledged %s", tc.name)
			}
		})
	}
	for _, mode := range []string{"unbound", "snapshot", "manifest", "catalog"} {
		t.Run("read-"+mode, func(t *testing.T) {
			o, p, _ := routeOptions(t, githubauth4datatug.RepositoryWrite)
			switch mode {
			case "unbound":
				o = GitHubProjectRouteOptions{}
			case "snapshot":
				p.repo.refErr = errors.New("snapshot unavailable")
			case "manifest":
				for id := range p.repo.blobs {
					delete(p.repo.blobs, id)
				}
			case "catalog":
				for i, entry := range p.repo.tree {
					if strings.HasSuffix(entry.Path, ".query.json") {
						body := []byte("{")
						entry.OID = routeBlobOID(body)
						entry.Size = int64(len(body))
						p.repo.tree[i] = entry
						p.repo.blobs[entry.OID] = body
						break
					}
				}
			}
			w := httptest.NewRecorder()
			httpGetGitHubProjectMeanings(o)(w, httptest.NewRequest("GET", "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
			if w.Code == 200 {
				t.Fatalf("read failure %s", mode)
			}
		})
	}
	for _, actorFailure := range []bool{false, true} {
		setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
			if actorFailure {
				return nil, nil
			}
			return nil, errors.New("denied")
		})
		w := httptest.NewRecorder()
		before := provider.resolved
		httpGetGitHubProjectMeanings(options)(w, httptest.NewRequest("GET", "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
		if provider.resolved != before {
			t.Fatal("unauthorized private read")
		}
	}
	stubRoutePrincipal(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"storage":"firestore","spaceID":"space","project":"project","operationId":"operation-1","ifMatch":"revision","change":{"action":"delete-entity"}}`))
	r.Header.Set("Content-Type", "application/json")
	httpPostProjectMeanings(SharedProjectMeaningRouteOptions{}, options)(w, r)
	if w.Code != 503 {
		t.Fatalf("absent Firestore service %d", w.Code)
	}
}
