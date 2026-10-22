package api4datatug_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

func TestShippingSourceOperationActualRegisteredHTTP(t *testing.T) {
	db, ctx, project, service, ref, checker := shippingNativeFixture(t)
	options := api4datatug.NewSessionContextRouteOptions(shippingNativeMount{db}, project, api4datatug.GitHubProjectRouteOptions{}, nil)
	if _, e := api4datatug.WithHostedShippingSessionContext(options, shippingNativeMount{db}, service, checker); e != nil {
		t.Fatal(e)
	}
	_, err := service.PublishShippingSource(ctx, projectActorTestID, models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "source-open-publish", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	old := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = old })
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, required bool) (*sneatauth.Token, error) {
		if !required || r.Header.Get("Authorization") != "Bearer verified" {
			return nil, errors.New("signed out")
		}
		return &sneatauth.Token{UID: projectActorTestID}, nil
	}
	handlers := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, nil, api4datatug.RouteOptions{Shipping: api4datatug.ShippingRouteOptions{Service: service}})
	call := func(method, path, body, auth string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", auth)
		request.Header.Set("If-None-Match", "old-grant")
		handler := handlers[method+" "+strings.Split(path, "?")[0]]
		if handler == nil {
			t.Fatal("missing registered route")
		}
		response := httptest.NewRecorder()
		handler(response, request)
		return response
	}
	query := url.Values{"storage": {"firestore"}, "spaceID": {ref.SpaceID}, "project": {ref.ProjectID}, "environment": {"demo"}}
	getPath := "/v0/datatug/shipping/source-operations?" + query.Encode()
	listed := call("GET", getPath, "", "Bearer verified")
	if listed.Code != 200 || listed.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("actual list %d %s", listed.Code, listed.Body)
	}
	var list facade4datatug.ShippingSourceOperationsResponse
	if err = json.Unmarshal(listed.Body.Bytes(), &list); err != nil || len(list.Operations) != 1 {
		t.Fatal("actual receipt list", err, listed.Body)
	}
	request := facade4datatug.ShippingSourceOperationOpenRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Environment: "demo", Reference: list.Operations[0].Reference}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	opened := call("POST", "/v0/datatug/shipping/source-operation/open", string(body), "Bearer verified")
	if opened.Code != 200 || opened.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("actual open %d %s", opened.Code, opened.Body)
	}
	var value facade4datatug.ShippingSourceOperationOpenResponse
	if err = json.Unmarshal(opened.Body.Bytes(), &value); err != nil || value.Reference != request.Reference || value.Receipt.OperationID != "initialize" {
		t.Fatal("actual receipt open", err, opened.Body)
	}
	for _, bad := range []string{strings.Replace(string(body), `"reference":`, `"Reference":`, 1), strings.Replace(string(body), `"operationId":"initialize"`, `"operationId":"initialize","operationId":"other"`, 1), strings.Replace(string(body), `"result":{`, `"result":{"extra":1,`, 1), strings.Replace(string(body), `"environment":"demo"`, `"environment":null`, 1), strings.Replace(string(body), `"revision":1`, `"Revision":1`, 1)} {
		denied := call("POST", "/v0/datatug/shipping/source-operation/open", bad, "Bearer verified")
		if denied.Code == 200 || strings.Contains(denied.Body.String(), `"receipt"`) {
			t.Fatal("bad closed envelope escaped", denied.Code, denied.Body)
		}
	}
	if response := call("GET", getPath, "", ""); response.Code == 200 || strings.Contains(response.Body.String(), `"operations"`) {
		t.Fatal("unsigned disclosure", response.Code)
	}
	// Real native-account revocation is re-read even with the same valid token.
	setActive := func(active bool) {
		t.Helper()
		if e := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			user := dbo4userus.NewUserEntry(projectActorTestID)
			if e := tx.Get(ctx, user.Record); e != nil {
				return e
			}
			if active {
				user.Data.Status = dbmodels.StatusActive
			} else {
				user.Data.MergedIntoUserID = "other-user"
			}
			if active {
				user.Data.MergedIntoUserID = ""
			}
			return tx.Set(ctx, user.Record)
		}); e != nil {
			t.Fatal(e)
		}
	}
	setActive(false)
	for _, response := range []*httptest.ResponseRecorder{call("GET", getPath, "", "Bearer verified"), call("POST", "/v0/datatug/shipping/source-operation/open", string(body), "Bearer verified")} {
		if response.Code == 200 || strings.Contains(response.Body.String(), `"operations"`) || strings.Contains(response.Body.String(), `"receipt"`) {
			t.Fatal("inactive account disclosed metadata", response.Code, response.Body)
		}
	}
	setActive(true)
	// Disable via actual source owner; conditional GET and exact old open both
	// reauthorize rather than releasing prior protected metadata.
	_, err = service.PublishShippingSource(ctx, projectActorTestID, models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "source-open-revoke", ExpectedRevision: 1, Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	for _, response := range []*httptest.ResponseRecorder{call("GET", getPath, "", "Bearer verified"), call("POST", "/v0/datatug/shipping/source-operation/open", string(body), "Bearer verified")} {
		if response.Code == 200 || strings.Contains(response.Body.String(), `"operations"`) || strings.Contains(response.Body.String(), `"receipt"`) {
			t.Fatal("revoked metadata disclosed", response.Code, response.Body)
		}
	}
	if path := os.Getenv("DATATUG_SOURCE_OPERATION_HTTP_FIXTURE"); path != "" {
		raw, err := json.MarshalIndent(struct {
			Request   json.RawMessage `json:"request"`
			Discovery json.RawMessage `json:"discovery"`
			Open      json.RawMessage `json:"open"`
		}{body, listed.Body.Bytes(), opened.Body.Bytes()}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
