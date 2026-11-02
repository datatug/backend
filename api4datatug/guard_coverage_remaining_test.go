// Copyright 2026 Sneat.co
package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	githubauth4datatug "github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type guardRemainingReadFaultDB struct{ dal.DB }

func (db guardRemainingReadFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, guardRemainingReadFaultTx{tx})
	}, options...)
}

type guardRemainingReadFaultTx struct{ dal.ReadTransaction }

func (tx guardRemainingReadFaultTx) Get(ctx context.Context, r record.Record) error {
	return errors.New("guard remaining read fault")
}

func TestGuardCoverageRemainingHTTPBodyTypeErrors(t *testing.T) {
	for _, body := range []string{`{"expectedActor":123}`, `{"expectedActor":"actor","projectRef":"not-an-object"}`} {
		var space spaceAccessHTTP
		if err := space.UnmarshalJSON([]byte(body)); err == nil {
			t.Fatalf("space access accepted typed body %s", body)
		}
		var team teamProjectsRequest
		if err := team.UnmarshalJSON([]byte(body)); err == nil {
			t.Fatalf("team projects accepted typed body %s", body)
		}
	}
}

func TestGuardCoverageRemainingSpaceAccessAuthErrorReturns(t *testing.T) {
	oldGet, oldDecode := verifyAuthenticatedRequest, verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() { verifyAuthenticatedRequest, verifyAuthenticatedRequestAndDecodeBody = oldGet, oldDecode })
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return nil, errors.New("unauthenticated")
	}
	verifyAuthenticatedRequestAndDecodeBody = func(http.ResponseWriter, *http.Request, verify.RequestOptions, facade.Request) (facade.ContextWithUser, error) {
		return nil, errors.New("unauthenticated")
	}
	port := &apiGuardSpaceAccessPort{view: m.SpaceAccessView{}}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		w := httptest.NewRecorder()
		httpSpaceAccess(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: port}}, "read")(w, httptest.NewRequest(method, "/", nil))
	}
	if len(port.calls) != 0 {
		t.Fatalf("auth failure dispatched a port call: %v", port.calls)
	}
}

func TestGuardCoverageRemainingTeamReaderIndexReadError(t *testing.T) {
	db := guardRemainingReadFaultDB{DB: sneatcoretesting.NewMemoryDB()}
	_, err := apiGuardRunTeamProjectReader(db, RouteOptions{}, "user1", m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "project"})
	if err == nil || !strings.Contains(err.Error(), "guard remaining read fault") {
		t.Fatalf("index read error = %v", err)
	}
}

// guardRemainingCorruptManifest returns a snapshot whose project manifest is
// valid enough for ProjectSummary unless corrupt is chosen.
func guardRemainingSnapshot(t *testing.T, manifest string) *githubstore4datatug.ProjectSnapshot {
	t.Helper()
	repo := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	for i, entry := range repo.tree {
		if strings.HasSuffix(entry.Path, "datatug-project.json") {
			content := []byte(manifest)
			oid := routeBlobOID(content)
			repo.blobs[oid] = content
			repo.tree[i].OID = oid
			repo.tree[i].Size = int64(len(content))
			break
		}
	}
	snapshot, err := githubstore4datatug.OpenProjectSnapshotAtHead(context.Background(), repo, "datatug", "main", routeHead)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestGuardCoverageRemainingTeamReaderSnapshotFailures(t *testing.T) {
	old := openPublicTeamProjectSnapshot
	t.Cleanup(func() { openPublicTeamProjectSnapshot = old })
	ref := m.TeamProjectRef{StoreID: m.GithubStoreID, ProjectID: "repo@owner@datatug"}

	t.Run("project summary error", func(t *testing.T) {
		openPublicTeamProjectSnapshot = func(context.Context, dto.EnvironmentScope, string, string, string) (*githubstore4datatug.ProjectSnapshot, dto.EnvironmentScope, error) {
			return guardRemainingSnapshot(t, `{"id":"","title":"","access":""}`), dto.EnvironmentScope{}, nil
		}
		_, err := apiGuardRunTeamProjectReader(sneatcoretesting.NewMemoryDB(), RouteOptions{}, "actor", ref)
		if !errors.Is(err, githubstore4datatug.ErrInvalidProjectSnapshot) {
			t.Fatalf("summary error = %v", err)
		}
	})

	t.Run("archived summary status denies", func(t *testing.T) {
		openPublicTeamProjectSnapshot = func(context.Context, dto.EnvironmentScope, string, string, string) (*githubstore4datatug.ProjectSnapshot, dto.EnvironmentScope, error) {
			return guardRemainingSnapshot(t, `{"id":"project","title":"Title","access":"protected","status":"archived"}`), dto.EnvironmentScope{}, nil
		}
		_, err := apiGuardRunTeamProjectReader(sneatcoretesting.NewMemoryDB(), RouteOptions{}, "actor", ref)
		if !errors.Is(err, facade4datatug.ErrTeamDenied) {
			t.Fatalf("archived status error = %v", err)
		}
	})

	t.Run("summary decode error", func(t *testing.T) {
		openPublicTeamProjectSnapshot = func(context.Context, dto.EnvironmentScope, string, string, string) (*githubstore4datatug.ProjectSnapshot, dto.EnvironmentScope, error) {
			return guardRemainingSnapshot(t, `{"id":"project","title":"Title","access":"protected","status":{}}`), dto.EnvironmentScope{}, nil
		}
		_, err := apiGuardRunTeamProjectReader(sneatcoretesting.NewMemoryDB(), RouteOptions{}, "actor", ref)
		if !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("summary decode error = %v", err)
		}
	})
}

// guardRemainingNativeReader records/forwards the native read resolution.
type guardRemainingNativeReader struct {
	*apiGuardNativeTeamService
	err     error
	missing bool
}

func (r *guardRemainingNativeReader) ResolveGitHubProjectInTransaction(ctx context.Context, tx dal.ReadTransaction, actor string, id int64, owner, name, folder string) (facade4datatug.GitHubProjectAccess, error) {
	if r.err != nil {
		return facade4datatug.GitHubProjectAccess{}, r.err
	}
	if r.missing {
		return facade4datatug.GitHubProjectAccess{SpaceID: "space", SharedProjectID: "missing"}, nil
	}
	return r.apiGuardNativeTeamService.ResolveGitHubProjectInTransaction(ctx, tx, actor, id, owner, name, folder)
}

func TestGuardCoverageRemainingTeamReaderAuthorizedFailures(t *testing.T) {
	old := openPublicTeamProjectSnapshot
	t.Cleanup(func() { openPublicTeamProjectSnapshot = old })
	openPublicTeamProjectSnapshot = func(context.Context, dto.EnvironmentScope, string, string, string) (*githubstore4datatug.ProjectSnapshot, dto.EnvironmentScope, error) {
		return nil, dto.EnvironmentScope{}, errors.New("public unavailable")
	}
	ref := m.TeamProjectRef{StoreID: m.GithubStoreID, ProjectID: "repo@owner@datatug"}

	t.Run("authorize failure", func(t *testing.T) {
		options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
		provider.resolveErr = errors.New("repository denied")
		options.serviceOverride = &guardRemainingNativeReader{apiGuardNativeTeamService: &apiGuardNativeTeamService{routeService: service}}
		_, err := apiGuardRunTeamProjectReader(sneatcoretesting.NewMemoryDB(), RouteOptions{GitHubProjects: options}, "firebase-actor", ref)
		if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("authorize failure = %v", err)
		}
	})

	t.Run("authorized snapshot failure", func(t *testing.T) {
		options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
		provider.repo.refErr = errors.New("ref unavailable")
		options.serviceOverride = &guardRemainingNativeReader{apiGuardNativeTeamService: &apiGuardNativeTeamService{routeService: service}}
		_, err := apiGuardRunTeamProjectReader(sneatcoretesting.NewMemoryDB(), RouteOptions{GitHubProjects: options}, "firebase-actor", ref)
		if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("authorized snapshot failure = %v", err)
		}
	})

	t.Run("default branch fallback", func(t *testing.T) {
		options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
		options.serviceOverride = &guardRemainingNativeReader{apiGuardNativeTeamService: &apiGuardNativeTeamService{routeService: service}}
		db := sneatcoretesting.NewMemoryDB()
		linked, project := m.NewSharedLinkedProjectRecord("space", "shared-project")
		project.Title = "linked"
		project.RelatedIDs = []string{contract4linkage.NoRelatedID}
		if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, linked)
		}); err != nil {
			t.Fatal(err)
		}
		title, err := apiGuardRunTeamProjectReader(db, RouteOptions{GitHubProjects: options}, "firebase-actor", ref)
		if err != nil || title != "Owned project" {
			t.Fatalf("default branch title=%q err=%v (ref calls=%d)", title, err, provider.repo.refCalls)
		}
	})

	t.Run("native resolve error", func(t *testing.T) {
		options, _, service := routeOptions(t, githubauth4datatug.RepositoryRead)
		injected := errors.New("native resolve failed")
		options.serviceOverride = &guardRemainingNativeReader{apiGuardNativeTeamService: &apiGuardNativeTeamService{routeService: service}, err: injected}
		_, err := apiGuardRunTeamProjectReader(sneatcoretesting.NewMemoryDB(), RouteOptions{GitHubProjects: options}, "firebase-actor", ref)
		if !errors.Is(err, injected) {
			t.Fatalf("native resolve error = %v", err)
		}
	})

	t.Run("native linked project read error", func(t *testing.T) {
		options, _, service := routeOptions(t, githubauth4datatug.RepositoryRead)
		options.serviceOverride = &guardRemainingNativeReader{apiGuardNativeTeamService: &apiGuardNativeTeamService{routeService: service}, missing: true}
		_, err := apiGuardRunTeamProjectReader(sneatcoretesting.NewMemoryDB(), RouteOptions{GitHubProjects: options}, "firebase-actor", ref)
		if err == nil {
			t.Fatal("missing linked project read did not return its transaction error")
		}
	})
}
