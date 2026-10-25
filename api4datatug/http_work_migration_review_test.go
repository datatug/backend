package api4datatug

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

func TestWorkMigrationReviewRejectsMissingOrFailedAuthentication(t *testing.T) {
	service := &migrationRouteFake{}
	setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("expired token")
	})
	w := httptest.NewRecorder()
	workMigrationHandler(service, true)(w, httptest.NewRequest(http.MethodGet, "/?spaceID=s&projectID=p", nil))
	if w.Code != 401 || service.calls != 0 {
		t.Fatal("authentication failure reached migration")
	}
	setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return nil, nil
	})
	w = httptest.NewRecorder()
	workMigrationHandler(service, true)(w, httptest.NewRequest(http.MethodGet, "/?spaceID=s&projectID=p", nil))
	if w.Code != 403 || service.calls != 0 {
		t.Fatal("absent verified actor reached migration")
	}
}
