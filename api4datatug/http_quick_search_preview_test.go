package api4datatug

import (
	"context"
	"errors"
	"fmt"
	"github.com/datatug/backend/githubauth4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQuickSearchPreviewAuthenticatedSourceSnapshot(t *testing.T) {
	options, p, svc := routeOptions(t, githubauth4datatug.RepositoryRead)
	a := quickSearchAuthority{github: options}
	access := qs.Access{Scope: qs.Scope{Storage: "github.com", Project: "datatug", Branch: "work", RepositoryID: 91}, Audience: "private", GitHubOwner: "owner", GitHubName: "repo", Eligible: true}
	out, e := a.ReadMetadata(context.Background(), "firebase-actor", access, "")
	if e != nil || len(out.Documents) == 0 || p.authorized < 2 {
		t.Fatal(e, len(out.Documents), p.authorized)
	}
	foundEnvironment := false
	for _, d := range out.Documents {
		if d.Kind == "environment" {
			foundEnvironment = true
			if _, e := a.ReadMetadata(context.Background(), "firebase-actor", access, d.Reference.EnvironmentID); e != nil {
				t.Fatal("existing selected environment", e)
			}
			break
		}
	}
	if !foundEnvironment {
		t.Fatal("fixture environment inventory missing")
	}
	access.Audience = "public"
	svc.readErr = errors.New("not registered")
	before := svc.readCalls
	if _, e = a.ReadMetadata(context.Background(), "firebase-actor", access, ""); e != nil || svc.readCalls != before {
		t.Fatal("public read wrongly needs registration", e)
	}
	for _, mutation := range []func(){func() { p.resolveErr = errors.New("revoked") }, func() { p.authErr = errors.New("revoked") }, func() { p.repo.refErr = errors.New("missing branch") }, func() { p.listedRepos = []githubauth4datatug.GitHubRepository{{ID: 92, Owner: "owner", Name: "repo"}} }} {
		mutation()
		if _, e = a.ReadMetadata(context.Background(), "firebase-actor", access, ""); e == nil {
			t.Fatal("revoked or changed repository admitted")
		}
		p.resolveErr = nil
		p.authErr = nil
		p.repo.refErr = nil
		p.listedRepos = nil
	}
	if _, e = a.ReadMetadata(context.Background(), "", access, ""); !errors.Is(e, qs.ErrDenied) {
		t.Fatal(e)
	}
	if _, e = a.ReadMetadata(context.Background(), "firebase-actor", access, "env"); !errors.Is(e, qs.ErrDenied) {
		t.Fatal(e)
	}
	access.Audience = "private"
	if _, e = a.ReadMetadata(context.Background(), "firebase-actor", access, ""); !errors.Is(e, qs.ErrDenied) {
		t.Fatal(e)
	}
	if _, e = (quickSearchAuthority{}).openMetadataSnapshot(context.Background(), "actor", access); !errors.Is(e, qs.ErrDenied) {
		t.Fatal(e)
	}
	access.Scope.Storage = "firestore"
	if _, e = a.ReadMetadata(context.Background(), "firebase-actor", access, ""); !errors.Is(e, qs.ErrDenied) {
		t.Fatal(e)
	}
}
func TestQuickSearchPreviewRouteStrictAndPrivate(t *testing.T) {
	a := new(quickSearchTestAuthority)
	p := new(unusedSearchProvider)
	s, _ := qs.NewService(qs.DALStore{DB: sneatcoretesting.NewMemoryDB()}, p, a)
	setAIEligibilityRequestVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("actor")), nil
	})
	for _, body := range []string{`{"environmentId":"demo","sql":"secret"}`, `{"environmentId":"demo","environmentId":"other"}`, `{} {}`, `{"consent":true}`} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/?storage=github.com&project=repo@owner@demo&branch=HEAD", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		quickSearchHTTP(QuickSearchRouteOptions{Service: s}, "preview")(w, r)
		if w.Code != 400 || a.calls != 0 || p.calls != 0 {
			t.Fatal(w.Code, w.Body, a.calls, p.calls)
		}
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/?storage=github.com&project=repo@owner@demo&branch=HEAD", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	quickSearchHTTP(QuickSearchRouteOptions{Service: s}, "preview")(w, r)
	if w.Code != 403 || p.calls != 0 {
		t.Fatal(w.Code, w.Body, p.calls)
	}
}

type headChangingPreviewRepo struct {
	githubProjectReadRepository
	reads int
}

func (r *headChangingPreviewRepo) GetRef(ctx context.Context, branch string) (githubauth4datatug.GitHubRef, error) {
	r.reads++
	ref, e := r.githubProjectReadRepository.GetRef(ctx, branch)
	if r.reads > 1 {
		ref.OID = strings.Repeat("c", 40)
	}
	return ref, e
}
func (r *headChangingPreviewRepo) GetCommit(ctx context.Context, head string) (githubauth4datatug.GitHubCommit, error) {
	commit, e := r.githubProjectReadRepository.GetCommit(ctx, routeHead)
	commit.OID = head
	return commit, e
}

type previewSourceProvider struct {
	*routeProvider
	reader githubProjectReadRepository
	onRead func()
}

func (p *previewSourceProvider) AuthorizeReadRepository(context.Context, string, githubauth4datatug.RepositoryRef) (githubProjectReadRepository, error) {
	if p.onRead != nil {
		p.onRead()
	}
	return p.reader, nil
}
func TestQuickSearchPreviewRejectsHeadOrAccessChangingDuringRead(t *testing.T) {
	options, p, svc := routeOptions(t, githubauth4datatug.RepositoryRead)
	source := &headChangingPreviewRepo{githubProjectReadRepository: p.repo}
	provider := &previewSourceProvider{routeProvider: p, reader: source}
	options.providerOverride = provider
	a := quickSearchAuthority{github: options}
	access := qs.Access{Scope: qs.Scope{Storage: "github.com", Project: "datatug", Branch: "work", RepositoryID: 91}, Audience: "private", GitHubOwner: "owner", GitHubName: "repo"}
	if _, e := a.ReadMetadata(context.Background(), "firebase-actor", access, ""); !errors.Is(e, qs.ErrConflict) {
		t.Fatal("moving head", e)
	}
	provider.reader = p.repo
	readCount := 0
	provider.onRead = func() {
		readCount++
		if readCount == 2 {
			svc.readErr = errors.New("revoked current registration")
		}
	}
	if _, e := a.ReadMetadata(context.Background(), "firebase-actor", access, ""); e == nil {
		t.Fatal("source revoked during inventory")
	}
	svc.readErr = nil
	provider.onRead = nil
	access.Scope.RepositoryID = 92
	if _, e := a.ReadMetadata(context.Background(), "firebase-actor", access, ""); !errors.Is(e, qs.ErrDenied) {
		t.Fatal("immutable repository mismatch", e)
	}
}
func TestQuickSearchPreviewRejectsInvalidCanonicalInventory(t *testing.T) {
	options, p, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
	p.repo.tree = nil
	p.repo.blobs = map[string][]byte{}
	add := func(name, body string) {
		b := []byte(body)
		oid := routeBlobOID(b)
		p.repo.blobs[oid] = b
		p.repo.tree = append(p.repo.tree, githubauth4datatug.GitHubTreeEntry{Path: "datatug/" + name, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(b))})
	}
	add("datatug-project.json", `{"id":"shared-project","title":"Owned","access":"private"}`)
	for i := 0; i < 1001; i++ {
		add(fmt.Sprintf("queries/q%d.query.json", i), `{"title":"Query"}`)
	}
	a := quickSearchAuthority{github: options}
	access := qs.Access{Scope: qs.Scope{Storage: "github.com", Project: "datatug", Branch: "main", RepositoryID: 91}, Audience: "public", GitHubOwner: "owner", GitHubName: "repo"}
	if _, e := a.ReadMetadata(context.Background(), "firebase-actor", access, ""); !errors.Is(e, qs.ErrCapacity) {
		t.Fatal(e)
	}
	p.repo.tree = nil
	p.repo.blobs = map[string][]byte{}
	add("datatug-project.json", `{"id":"shared-project"}`)
	if _, e := a.ReadMetadata(context.Background(), "firebase-actor", access, ""); !errors.Is(e, qs.ErrDenied) {
		t.Fatal(e)
	}
}
