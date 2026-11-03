package api4datatug

import (
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"net/http"
	"testing"
)

type SpaceAccessHTTPTestRequest = spaceAccessHTTP

func InstallSpaceAccessHTTPTestActor(t *testing.T, db dal.DB, actor func() string) {
	t.Helper()
	original := verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = original })
	verifyAuthenticatedRequestAndDecodeBody = func(w http.ResponseWriter, r *http.Request, _ verify.RequestOptions, body facade.Request) (facade.ContextWithUser, error) {
		if err := json.NewDecoder(r.Body).Decode(body); err != nil {
			w.WriteHeader(400)
			return nil, err
		}
		if err := body.Validate(); err != nil {
			w.WriteHeader(400)
			return nil, err
		}
		return facade.NewContextWithUserID(facade.WithSneatDB(r.Context(), db), actor()), nil
	}
}
