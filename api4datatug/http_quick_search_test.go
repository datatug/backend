package api4datatug

import (
	"context"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type quickSearchTestAuthority struct{ calls int }

func (a *quickSearchTestAuthority) Resolve(_ context.Context, actor string, scope qs.Scope) (qs.Access, error) {
	a.calls++
	return qs.Access{}, qs.ErrDenied
}
func (a *quickSearchTestAuthority) Admit(context.Context, string, qs.Access, qs.Document) error {
	return qs.ErrDenied
}

type unusedSearchProvider struct{ calls int }

func (p *unusedSearchProvider) Replace(context.Context, string, []qs.ProviderDocument) error {
	p.calls++
	return nil
}
func (p *unusedSearchProvider) Search(context.Context, string, qs.ProviderSearchRequest) ([]qs.ProviderDocument, error) {
	p.calls++
	return nil, nil
}
func (p *unusedSearchProvider) Read(context.Context, string) ([]qs.ProviderDocument, error) {
	p.calls++
	return nil, nil
}
func (p *unusedSearchProvider) Delete(context.Context, string) error { p.calls++; return nil }
func TestQuickSearchHTTPStrictMetadataAndDeniedBeforeProvider(t *testing.T) {
	a := new(quickSearchTestAuthority)
	p := new(unusedSearchProvider)
	s, e := qs.NewService(qs.DALStore{DB: sneatcoretesting.NewMemoryDB()}, p, a)
	if e != nil {
		t.Fatal(e)
	}
	setAIEligibilityRequestVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("actor")), nil
	})
	for _, body := range []string{`{"consent":true,"consent":false}`, `{"sql":"secret"}`, `{"consent":true} {}`} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/quick?storage=firestore&spaceID=space&project=project", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		quickSearchHTTP(QuickSearchRouteOptions{Service: s}, "enable")(w, r)
		if w.Code != 400 || strings.Contains(w.Body.String(), "secret") || a.calls != 0 || p.calls != 0 {
			t.Fatal(w.Code, w.Body, a.calls, p.calls)
		}
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/quick?storage=firestore&spaceID=space&project=project", strings.NewReader(`{"q":"Customers"}`))
	r.Header.Set("Content-Type", "application/json")
	quickSearchHTTP(QuickSearchRouteOptions{Service: s}, "search")(w, r)
	if w.Code != 403 || p.calls != 0 || w.Header().Get("Cache-Control") == "" {
		t.Fatal(w.Code, w.Body, p.calls)
	}
}
func TestQuickSearchHTTPRoutesAlwaysFailClosedWhenUnconfigured(t *testing.T) {
	routes := map[string]http.HandlerFunc{}
	RegisterQuickSearchRoutes(func(method, path string, h http.HandlerFunc) { routes[method+" "+path] = h }, QuickSearchRouteOptions{})
	if len(routes) != 6 {
		t.Fatal(routes)
	}
	for key, h := range routes {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(strings.Split(key, " ")[0], "/", nil))
		if w.Code != 503 {
			t.Fatal(key, w.Code)
		}
	}
}
