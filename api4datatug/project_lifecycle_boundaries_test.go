package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type lifecycleBoundaryStore struct {
	lifecycleRouteFixture
	review datatug.ProjectLifecycleReview
}

func (s *lifecycleBoundaryStore) ReviewProjectLifecycle(context.Context, datatug.ProjectLifecycleScope, datatug.ProjectObjectRef) (datatug.ProjectLifecycleReview, error) {
	s.calls++
	return s.review, s.err
}
func TestProjectLifecycleCatalogueAndProviderBoundaryPrivacy(t *testing.T) {
	assetRouteAuth(t)
	store := &lifecycleRouteFixture{}
	options := ProjectLifecycleRouteOptions{Service: store}
	scope := "/?storage=firestore&spaceID=space&project=project"
	for _, mode := range []string{"live", "archived", "invalid archived", "provider failure"} {
		t.Run(mode, func(t *testing.T) {
			store.err = nil
			query := scope
			status := 200
			switch mode {
			case "archived":
				query += "&archived=true"
			case "invalid archived":
				query += "&archived=future"
				status = 400
			case "provider failure":
				store.err = errors.New("private source SQL other actor")
				status = 503
			}
			before := store.calls
			w := httptest.NewRecorder()
			httpGetProjectLifecycle(options, true)(w, httptest.NewRequest("GET", query, nil))
			if w.Code != status || strings.Contains(w.Body.String(), "other actor") || w.Header().Get("Cache-Control") != "no-store, no-transform" {
				t.Fatal("catalogue boundary leaked or accepted invalid source", mode, w.Code, w.Body)
			}
			if mode == "invalid archived" && store.calls != before {
				t.Fatal("invalid archived selector reached provider")
			}
		})
	}
	store.err = errors.New("private source SQL other actor")
	w := httptest.NewRecorder()
	httpGetProjectLifecycle(options, false)(w, httptest.NewRequest("GET", scope+"&kind=query&id=q", nil))
	if w.Code != 503 || strings.Contains(w.Body.String(), "SQL") {
		t.Fatal("review provider failure leaked", w.Code, w.Body)
	}
	for _, environment := range []string{" prod", "prod/other", "..", strings.Repeat("x", 129)} {
		w = httptest.NewRecorder()
		httpGetProjectLifecycle(options, false)(w, httptest.NewRequest("GET", scope+"&kind=query&id=q&environment="+url.QueryEscape(environment), nil))
		if w.Code != 400 {
			t.Fatal("invalid environment accepted", environment, w.Code)
		}
	}
	for _, mode := range []string{"wrong target", "empty revision", "oversized revision", "oversized incoming"} {
		t.Run(mode, func(t *testing.T) {
			response := datatug.ProjectLifecycleReview{Revision: "r1", Complete: true, Target: datatug.ProjectUsageItem{Ref: datatug.ProjectObjectRef{Kind: "query", ID: "q"}}}
			switch mode {
			case "wrong target":
				response.Target.Ref.ID = "other"
			case "empty revision":
				response.Revision = ""
			case "oversized revision":
				response.Revision = strings.Repeat("x", 513)
			case "oversized incoming":
				response.Incoming = make([]datatug.ProjectUsageItem, 10001)
			}
			service := &lifecycleBoundaryStore{review: response}
			w := httptest.NewRecorder()
			httpGetProjectLifecycle(ProjectLifecycleRouteOptions{Service: service}, false)(w, httptest.NewRequest("GET", scope+"&kind=query&id=q", nil))
			if w.Code != 503 || !strings.Contains(w.Body.String(), "references_incomplete") {
				t.Fatal("unconfirmed provider review accepted", w.Code, w.Body)
			}
		})
	}
}
func TestProjectLifecycleAuthenticationAndBodyResponseBounds(t *testing.T) {
	store := &lifecycleRouteFixture{}
	options := ProjectLifecycleRouteOptions{Service: store}
	setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, errors.New("token rejected")
	})
	for _, method := range []string{"GET", "POST"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/", strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		if method == "GET" {
			httpGetProjectLifecycle(options, false)(w, r)
		} else {
			httpPostProjectLifecycle(options)(w, r)
		}
		if w.Code != 401 || store.calls != 0 {
			t.Fatal("authentication failure reached provider", method, w.Code, store.calls)
		}
	}
	assetRouteAuth(t)
	body := `{"storage":"local","project":"project","operationId":"scope-error","expectedRevision":"r1","change":{"object":{"kind":"query","id":"q"},"action":"archive"}}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	httpPostProjectLifecycle(options)(w, r)
	if w.Code != 400 || store.calls != 0 {
		t.Fatal("invalid typed write scope reached provider", w.Code, w.Body)
	}
	store.err = errors.New("private provider write detail")
	validBody := strings.Replace(body, `"storage":"local"`, `"storage":"firestore","spaceID":"space"`, 1)
	failed := httptest.NewRecorder()
	request := httptest.NewRequest("POST", "/", strings.NewReader(validBody))
	request.Header.Set("Content-Type", "application/json")
	httpPostProjectLifecycle(options)(failed, request)
	if failed.Code != 503 || strings.Contains(failed.Body.String(), "private provider") {
		t.Fatal("lifecycle write provider failure leaked", failed.Code, failed.Body)
	}
	for _, result := range []any{make(chan int), strings.Repeat("x", 4<<20)} {
		w = httptest.NewRecorder()
		writeProjectLifecycleJSON(w, result)
		if w.Code != 503 || strings.Contains(w.Body.String(), "xxxx") {
			t.Fatal("unbounded/unencodable response accepted", w.Code, w.Body)
		}
	}
	w = httptest.NewRecorder()
	projectLifecycleHTTPError(w, facade4datatug.ErrSharedProjectQueryUnavailable)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "lifecycle_unavailable") {
		t.Fatal("unavailable owning query provider misclassified", w.Code, w.Body)
	}
}

func TestMeaningMutationUsesLifecycleFailurePrivacy(t *testing.T) {
	for _, err := range []error{datatug.ErrProjectUsageIncomplete, datatug.ErrProjectObjectReferenced} {
		w := httptest.NewRecorder()
		meaningHTTPError(w, err)
		if w.Code != http.StatusConflict && w.Code != http.StatusServiceUnavailable {
			t.Fatal("lifecycle protection lost typed HTTP status", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "private") {
			t.Fatal("private failure leaked")
		}
	}
}
