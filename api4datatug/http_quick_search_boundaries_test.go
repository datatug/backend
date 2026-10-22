package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/datatug/backend/facade4datatug"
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

type allowedSearchAuthority struct{}

func (allowedSearchAuthority) Resolve(_ context.Context, _ string, s qs.Scope) (qs.Access, error) {
	s.RepositoryID, s.Project = 1, "project"
	return qs.Access{Scope: s, Audience: "private", CanManage: true, Eligible: true}, nil
}
func (allowedSearchAuthority) ResolveCleanup(_ context.Context, _ string, s qs.Scope) (qs.Scope, error) {
	return qs.Scope{Storage: "github.com", RepositoryID: 1, Project: "project"}, nil
}
func (allowedSearchAuthority) Admit(context.Context, string, qs.Access, qs.Document) error {
	return nil
}
func TestQuickSearchHTTPConsentLifecycleAndInvalidBoundaries(t *testing.T) {
	provider := &quickSearchMemoryProvider{data: map[string][]qs.ProviderDocument{}}
	service, _ := qs.NewService(qs.DALStore{DB: sneatcoretesting.NewMemoryDB()}, provider, allowedSearchAuthority{})
	options := QuickSearchRouteOptions{Service: service}
	setAIEligibilityRequestVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("actor")), nil
	})
	call := func(op, target, body, media string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", target, strings.NewReader(body))
		r.Header.Set("Content-Type", media)
		r.Header.Set("Authorization", "Bearer test")
		quickSearchHTTP(options, op)(w, r)
		return w
	}
	target := "/?storage=github.com&project=repo@owner@project&branch=main"
	snap := qs.Snapshot{Consent: true, ConsentVersion: qs.ConsentVersion, Documents: []qs.Document{qs.NamedDocument("query", "q", "Customers", nil, qs.Reference{ObjectID: "q"})}, SourceCoverage: []qs.Coverage{{Kind: "query", Status: "complete", Count: 1}}}
	raw, _ := json.Marshal(snap)
	for _, op := range []string{"status", "enable", "refresh", "search", "disable"} {
		body := string(raw)
		if op == "search" {
			body = `{"q":"Customers"}`
		}
		if op == "disable" {
			body = "{}"
		}
		w := call(op, target, body, "application/json")
		if w.Code != 200 {
			t.Fatal(op, w.Code, w.Body.String())
		}
	}
	for _, op := range []string{"disable", "search"} {
		if w := call(op, target, "broken", "application/json"); w.Code != 400 {
			t.Fatal(op, w.Code)
		}
	}
	for _, test := range []struct{ target, body, media string }{{"/?storage=other&project=p", "{}", "application/json"}, {"/?storage=firestore&project=p&project=q", "{}", "application/json"}, {target, "{}", "text/plain"}, {target, `{"q":"Customers","extra":true}`, "application/json"}} {
		if w := call("search", test.target, test.body, test.media); w.Code != 400 {
			t.Fatal(test, w.Code)
		}
	}
	for _, err := range []error{qs.ErrConsent, qs.ErrConflict, qs.ErrCapacity, qs.ErrProvider, qs.ErrReindexRequired, qs.ErrUnsupportedStorage, qs.ErrRateLimited, qs.ErrUnavailable} {
		w := httptest.NewRecorder()
		quickSearchError(w, err)
		if w.Code < 400 {
			t.Fatal(err, w.Code)
		}
	}
	setAIEligibilityRequestVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(401)
		return nil, errors.New("no auth")
	})
	if w := call("status", target, "", "application/json"); w.Code != 401 {
		t.Fatal(w.Code)
	}
	setAIEligibilityRequestVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), nil), nil
	})
	if w := call("status", target, "", "application/json"); w.Code != 403 {
		t.Fatal(w.Code)
	}
}
func TestQuickSearchAuthorityLocatorAndPrivateProviderBoundaries(t *testing.T) {
	ctx := context.Background()
	public := qs.NewPublicGitHubVerifier(&http.Client{Transport: quickSearchRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
	})})
	if _, err := NewQuickSearchAuthority(nil, nil, GitHubProjectRouteOptions{}, public); err != qs.ErrUnavailable {
		t.Fatal(err)
	}
	if _, err := NewQuickSearchAuthority(&facade4datatug.SharedProjectService{}, &facade4datatug.DetectiveService{}, GitHubProjectRouteOptions{}, public); err != nil {
		t.Fatal(err)
	}
	a := quickSearchAuthority{public: public}
	for _, scope := range []qs.Scope{{Storage: "firestore", Project: "p", Branch: "main"}, {Storage: "firestore", Project: "p", SpaceID: "s"}, {Storage: "other"}, {Storage: "github.com", Project: "invalid", Branch: "main"}, {Storage: "github.com", Project: "repo@owner@datatug", Branch: "main"}} {
		_, _ = a.Resolve(ctx, "actor", scope)
	}
	options, provider, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
	a.github = options
	scope := qs.Scope{Storage: "github.com", Project: "repo@owner@datatug", Branch: "HEAD"}
	if _, err := a.Resolve(ctx, "firebase-actor", scope); err != qs.ErrDenied {
		t.Fatal(err)
	}
	provider.listedRepos = []githubauth4datatug.GitHubRepository{{ID: 91, Owner: "owner", Name: "repo"}}
	if _, err := a.Resolve(ctx, "firebase-actor", scope); err != qs.ErrDenied {
		t.Fatal(err)
	}
	provider.resolveErr = qs.ErrDenied
	if _, err := a.Resolve(ctx, "firebase-actor", scope); err != qs.ErrDenied {
		t.Fatal(err)
	}
	if err := a.Admit(ctx, "actor", qs.Access{Scope: qs.Scope{Storage: "firestore"}}, qs.Document{}); err != qs.ErrDenied {
		t.Fatal(err)
	}
}
