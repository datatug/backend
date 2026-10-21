package api4datatug

import (
	"context"
	"errors"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type environmentErrorService struct {
	environmentRouteFake
	err error
}

func (s *environmentErrorService) ReadEnvironmentState(context.Context, string, dto.EnvironmentScope) (*dto.EnvironmentState, error) {
	return nil, s.err
}
func (s *environmentErrorService) CreateEnvironment(context.Context, string, dto.CreateEnvironmentRequest) (*dto.EnvironmentOperationResult, error) {
	return nil, s.err
}
func (s *environmentErrorService) SaveEnvironmentOrder(context.Context, string, dto.SaveEnvironmentOrderRequest) (*dto.EnvironmentOperationResult, error) {
	return nil, s.err
}
func (s *environmentErrorService) EnvironmentOperationStatus(context.Context, string, dto.EnvironmentOperationStatusRequest) (*dto.EnvironmentOperationResult, error) {
	return nil, s.err
}

type publicEnvironmentRouteFake struct {
	environmentRouteFake
	err error
}

func (s *publicEnvironmentRouteFake) ReadPublicEnvironmentState(_ context.Context, scope dto.EnvironmentScope) (*dto.EnvironmentState, error) {
	s.calls++
	return &dto.EnvironmentState{Scope: scope}, s.err
}
func TestEnvironmentHTTPMutationAndErrorContracts(t *testing.T) {
	verifySharedQueryActor(t)
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{facade4datatug.ErrEnvironmentInvalid, 400, "INVALID_REQUEST"}, {facade4datatug.ErrEnvironmentDuplicate, 400, "DUPLICATE_NAME"}, {facade4datatug.ErrEnvironmentConflict, 409, "ENVIRONMENT_REVISION_CONFLICT"}, {facade4datatug.ErrEnvironmentOperationConflict, 409, "OPERATION_CONFLICT"}, {facade4datatug.ErrEnvironmentUncertain, 409, "OUTCOME_UNCERTAIN"}, {facade4datatug.ErrEnvironmentExpired, 410, "OPERATION_EXPIRED"}, {githubauth4datatug.ErrCredentialMissing, 403, "ACCESS_DENIED"}, {errors.New("private detail"), 503, "TEMPORARILY_UNAVAILABLE"},
	} {
		service := &environmentErrorService{err: tc.err}
		for _, h := range []http.HandlerFunc{httpGetEnvironmentState(EnvironmentRouteOptions{Service: service}), httpPostEnvironmentCreate(EnvironmentRouteOptions{Service: service}), httpPostEnvironmentOrder(EnvironmentRouteOptions{Service: service}), httpPostEnvironmentStatus(EnvironmentRouteOptions{Service: service})} {
			w := httptest.NewRecorder()
			h(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)))
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || strings.Contains(w.Body.String(), "private detail") || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("error %d %s", w.Code, w.Body.String())
			}
		}
	}
	for _, h := range []http.HandlerFunc{httpPostEnvironmentOrder(EnvironmentRouteOptions{Service: &environmentRouteFake{}}), httpPostEnvironmentStatus(EnvironmentRouteOptions{Service: &environmentRouteFake{}})} {
		for _, body := range []string{`{}`, `{"unknown":1}`, `{} {}`, strings.Repeat("x", 65<<10)} {
			w := httptest.NewRecorder()
			h(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
			want := 400
			if body == `{}` {
				want = 200
			}
			if w.Code != want {
				t.Fatalf("body %q status%d", body[:min(20, len(body))], w.Code)
			}
		}
	}
	w := httptest.NewRecorder()
	httpGetEnvironmentState(EnvironmentRouteOptions{})(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != 503 {
		t.Fatal("unconfigured handler admitted")
	}
	public := &publicEnvironmentRouteFake{}
	for _, storage := range []string{"github.com", "github", "firestore"} {
		w = httptest.NewRecorder()
		httpGetEnvironmentState(EnvironmentRouteOptions{Service: public})(w, httptest.NewRequest(http.MethodGet, "/?storage="+storage+"&project=repo@owner@folder", nil))
		want := 200
		if storage == "firestore" {
			want = 401
		}
		if w.Code != want {
			t.Fatalf("public %s %d", storage, w.Code)
		}
	}
	public.err = facade4datatug.ErrEnvironmentInvalid
	w = httptest.NewRecorder()
	httpGetEnvironmentState(EnvironmentRouteOptions{Service: public})(w, httptest.NewRequest(http.MethodGet, "/?storage=github&project=p", nil))
	if w.Code != 400 {
		t.Fatal("public error lost")
	}
	old := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = old })
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(401)
		return nil, errors.New("bad auth")
	}
	w = httptest.NewRecorder()
	httpPostEnvironmentOrder(EnvironmentRouteOptions{Service: public})(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)))
	if w.Code != 401 {
		t.Fatal("invalid auth admitted")
	}
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	httpPostEnvironmentStatus(EnvironmentRouteOptions{Service: public})(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)))
	if w.Code != 401 {
		t.Fatal("missing UID admitted")
	}
}
func TestEnvironmentRouteCompositionAndScopeFence(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	hosted, err := facade4datatug.NewSharedProjectService(db, fakeIDs{}, &sharedHTTPAuthority{}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	options, provider, admission := routeOptions(t, githubauth4datatug.RepositoryRead)
	service := NewEnvironmentRouteService(hosted, options).(*environmentRouteService)
	scope := dto.EnvironmentScope{StoreID: "github.com", ProjectID: "repo@owner@datatug"}
	branchScope := scope
	branch := "work"
	branchScope.Branch = &branch
	if _, _, e := service.githubScope(ctx, "firebase-actor", branchScope, false); e != nil {
		t.Fatal(e)
	}
	resolved, _, err := service.githubScope(ctx, "firebase-actor", scope, false)
	if err != nil || resolved.AuthorityID != "datatug-cloud:github/1" {
		t.Fatalf("resolve %+v %v", resolved, err)
	}
	if _, _, e := service.githubScope(ctx, "firebase-actor", resolved, false); e != nil {
		t.Fatal(e)
	}
	state, err := service.ReadEnvironmentState(ctx, "firebase-actor", scope)
	if err != nil || state.Capabilities.CanWriteOrder || len(state.Environments) == 0 {
		t.Fatalf("read %+v %v", state, err)
	}
	for _, mode := range []string{"project", "store", "space", "authority", "branch", "identity", "snapshot", "summary", "admission"} {
		t.Run(mode, func(t *testing.T) {
			bad := scope
			originalBranch := provider.repo.scope.Repository.DefaultBranch
			originalErr := provider.repo.refErr
			originalTree := provider.repo.tree
			originalReadErr := admission.readErr
			t.Cleanup(func() {
				provider.repo.scope.Repository.DefaultBranch = originalBranch
				provider.repo.refErr = originalErr
				provider.repo.tree = originalTree
				admission.readErr = originalReadErr
			})
			switch mode {
			case "project":
				bad.ProjectID = "bad"
			case "store":
				bad.StoreID = "bad"
			case "space":
				v := "foreign"
				bad.SpaceID = &v
			case "authority":
				bad = resolved
				bad.AuthorityID = "foreign"
			case "branch":
				provider.repo.scope.Repository.DefaultBranch = ""
			case "identity":
				for i, e := range provider.repo.tree {
					if strings.HasSuffix(e.Path, "datatug-project.json") {
						data := []byte(`{"id":"foreign","title":"Foreign","access":"protected"}`)
						oid := routeBlobOID(data)
						provider.repo.blobs[oid] = data
						provider.repo.tree = append([]githubauth4datatug.GitHubTreeEntry{}, provider.repo.tree...)
						provider.repo.tree[i].OID = oid
						provider.repo.tree[i].Size = int64(len(data))
					}
				}
			case "snapshot":
				provider.repo.refErr = errors.New("offline")
			case "summary":
				for i, e := range provider.repo.tree {
					if strings.HasSuffix(e.Path, "datatug-project.json") {
						data := []byte(`{}`)
						oid := routeBlobOID(data)
						provider.repo.blobs[oid] = data
						provider.repo.tree = append([]githubauth4datatug.GitHubTreeEntry{}, provider.repo.tree...)
						provider.repo.tree[i].OID = oid
						provider.repo.tree[i].Size = int64(len(data))
					}
				}
			case "admission":
				admission.readErr = errors.New("revoked")
			}
			if _, readErr := service.ReadEnvironmentState(ctx, "firebase-actor", bad); readErr == nil {
				t.Fatal("invalid scope read admitted")
			}
			if _, _, err := service.githubScope(ctx, "firebase-actor", bad, true); err == nil {
				t.Fatalf("%s admitted", mode)
			}
		})
	}
	for _, method := range []func() error{
		func() error {
			_, e := service.CreateEnvironment(ctx, "firebase-actor", dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: scope}})
			return e
		},
		func() error {
			_, e := service.SaveEnvironmentOrder(ctx, "firebase-actor", dto.SaveEnvironmentOrderRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: resolved}})
			return e
		},
		func() error {
			_, e := service.EnvironmentOperationStatus(ctx, "firebase-actor", dto.EnvironmentOperationStatusRequest{Scope: resolved})
			return e
		},
	} {
		if method() == nil {
			t.Fatal("unconfigured mutation admitted")
		}
	}
	if _, e := service.githubEnvironmentProvider(ctx, "actor"); !errors.Is(e, githubauth4datatug.ErrGitHubAppNotConfigured) {
		t.Fatal(e)
	}
	service.github.Provider = &githubauth4datatug.Provider{}
	if p, e := service.githubEnvironmentProvider(ctx, "actor"); e != nil || p == nil {
		t.Fatal(e)
	}
	if _, e := service.EnvironmentOperationStatus(ctx, "firebase-actor", dto.EnvironmentOperationStatusRequest{Scope: resolved}); e == nil {
		t.Fatal("unconnected provider read admitted")
	}
	if _, e := service.CreateEnvironment(ctx, "firebase-actor", dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: resolved}, Name: "QA"}); e == nil {
		t.Fatal("unconnected provider mutation admitted")
	}
	service.github.ProviderSet.OAuthApp = service.github.Provider
	if _, e := service.githubEnvironmentProvider(ctx, "actor"); e == nil {
		t.Fatal("unconnected actor admitted")
	}
	for _, store := range []string{"bad", "github"} {
		if _, e := service.ReadPublicEnvironmentState(ctx, dto.EnvironmentScope{StoreID: store, ProjectID: "bad"}); e == nil {
			t.Fatal("invalid public ref admitted")
		}
	}
	hostedScope := dto.EnvironmentScope{StoreID: "firestore", ProjectID: "missing"}
	if _, err = service.ReadEnvironmentState(ctx, "actor", hostedScope); err == nil {
		t.Fatal("invalid hosted read admitted")
	}
	if _, err = service.CreateEnvironment(ctx, "actor", dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: hostedScope}, Name: "QA"}); err == nil {
		t.Fatal("invalid hosted create admitted")
	}
	if _, err = service.SaveEnvironmentOrder(ctx, "actor", dto.SaveEnvironmentOrderRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: hostedScope}}); err == nil {
		t.Fatal("invalid hosted order admitted")
	}
	if _, err = service.EnvironmentOperationStatus(ctx, "actor", dto.EnvironmentOperationStatusRequest{Scope: hostedScope}); err == nil {
		t.Fatal("invalid hosted status admitted")
	}
}

func TestEnvironmentSessionContextRejectsMalformedDeclaredEnvironment(t *testing.T) {
	options, provider, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
	body := []byte(`{`)
	oid := routeBlobOID(body)
	provider.repo.blobs[oid] = body
	provider.repo.tree = append(provider.repo.tree, githubauth4datatug.GitHubTreeEntry{Path: "datatug/environments/bad/bad.env.json", OID: oid, Type: "blob", Mode: "100644", Size: int64(len(body))})
	mount := sessionContextUnitMount{db: sneatcoretesting.NewMemoryDB(), engine: "firestore", id: "mounted"}
	route := NewSessionContextRouteOptions(mount, nil, options, nil)
	if _, _, _, err := route.Resolve(context.Background(), "firebase-actor", SessionContextProject{Storage: "github.com", Project: "repo@owner@datatug", Branch: "work"}); !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatalf("malformed environment admitted %v", err)
	}
}
