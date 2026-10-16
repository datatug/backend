package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestSessionDetectiveTransportStrictSharedContract(t *testing.T) {
	valid := `{"operationId":"op","sessionId":"session","expectedVersion":2,"expectedContextSetId":"context","scope":{"environmentId":"demo","identityDomain":"embedded"},"checkId":"check","caseId":"case","attachments":[{"entryId":"entry","revisionId":"revision"}],"bindings":[{"inputName":"invoice_id","entryId":"entry","revisionId":"revision"}],"inputs":{"customer_id":{"type":"integer","value":"1"}}}`
	var request facade4datatug.SessionDetectiveRequest
	if err := apicontract.DecodeStrict([]byte(valid), &request); err != nil {
		t.Fatal(err)
	}
	if request.OpID != "op" || len(request.Bindings) != 1 || len(request.Inputs) != 1 {
		t.Fatal("shared request fields lost")
	}
	for _, field := range []string{`"actorId":"other"`, `"runId":"client-run"`, `"inputSnapshotId":"client-input"`, `"securityContextId":"grant"`, `"storage":"firestore"`, `"privatePin":{}`, `"binding":{"origin":"bag"}`} {
		invalid := strings.TrimSuffix(valid, "}") + "," + field + "}"
		if apicontract.DecodeStrict([]byte(invalid), &request) == nil {
			t.Fatalf("untrusted field accepted: %s", field)
		}
	}
	response := facade4datatug.SessionDetectiveStatus{OperationID: "op", Status: sessioncontext.AcceptedDetectiveStatus{RunID: "run", State: "accepted"}, OperationScope: facade4datatug.SessionOperationScope{Storage: "firestore", Project: "project", SpaceID: "space", DatabaseID: "database", ProjectID: "project", NamespaceID: "namespace"}}
	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var shape map[string]json.RawMessage
	if json.Unmarshal(raw, &shape) != nil || len(shape) != 3 || shape["operationId"] == nil || shape["status"] == nil || shape["operationScope"] == nil {
		t.Fatalf("response schema=%s", raw)
	}
}

func TestSessionDetectiveActiveAccountGatePrecedesAnyMetadataLookup(t *testing.T) {
	verifySharedQueryActor(t)
	calls := 0
	mounted := sessionContextUnitMount{db: sneatcoretesting.NewMemoryDB(), engine: "firestore", id: "datatug-sessions"}
	native, err := facade4datatug.NewHostedSessionDetectiveService(facade4datatug.HostedSessionDetectiveOptions{Mounted: mounted, Detective: &facade4datatug.DetectiveService{}, ActiveAccount: func(context.Context, string) error { calls++; return facade4datatug.ErrDetectiveUnauthorized }, AuthorizeContent: func(context.Context, string, facade4datatug.SessionOperationScope, *sessioncontext.Scope) error {
		t.Fatal("content admission attempted before active account gate")
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	options := SessionContextRouteOptions{Native: native}
	for _, path := range []string{"/v0/datatug/session-context/detective/operations/missing", "/v0/datatug/session-context/detective/operations/bad/path?namespaceId=corrupt"} {
		response := httptest.NewRecorder()
		sessionDetectiveHandler(options, "status")(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusForbidden {
			t.Fatalf("inactive gate status=%d", response.Code)
		}
	}
	if calls != 2 {
		t.Fatalf("active account gates=%d", calls)
	}
}

func TestSessionDetectiveRoutingMetadataIsClosedAndNeverAGrant(t *testing.T) {
	query := url.Values{"storage": {"firestore"}, "project": {"project"}, "spaceID": {"space"}, "databaseId": {"database"}, "projectId": {"project"}, "namespaceId": {"namespace"}}
	if _, err := sessionOperationScope(query); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"actorId", "branch", "securityContextId", "sessionId"} {
		changed := cloneSessionQuery(query)
		changed.Set(field, "grant")
		if _, err := sessionOperationScope(changed); err == nil {
			t.Fatalf("extra selector %s accepted", field)
		}
	}
	changed := cloneSessionQuery(query)
	changed.Add("namespaceId", "another")
	if _, err := sessionOperationScope(changed); err == nil {
		t.Fatal("duplicate namespace accepted")
	}
	for _, mode := range []string{"dispatch", "status", "reconcile"} {
		response := httptest.NewRecorder()
		sessionDetectiveHandler(SessionContextRouteOptions{}, mode)(response, httptest.NewRequest(http.MethodGet, "/missing", nil))
		if response.Code != http.StatusServiceUnavailable {
			t.Fatal("unconfigured native capability is active")
		}
	}
}

func TestSessionDetectiveOversizedValidPrefixCannotDispatch(t *testing.T) {
	verifySharedQueryActor(t)
	mounted := sessionContextUnitMount{db: sneatcoretesting.NewMemoryDB(), engine: "firestore", id: "datatug-sessions"}
	native, err := facade4datatug.NewHostedSessionDetectiveService(facade4datatug.HostedSessionDetectiveOptions{Mounted: mounted, Detective: &facade4datatug.DetectiveService{}, ActiveAccount: func(context.Context, string) error { return nil }, AuthorizeContent: func(context.Context, string, facade4datatug.SessionOperationScope, *sessioncontext.Scope) error {
		t.Fatal("oversized request reached dispatch")
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	query := "?storage=firestore&project=project&spaceID=space&databaseId=datatug-sessions&projectId=project&namespaceId=namespace"
	for _, mode := range []string{"dispatch", "reconcile"} {
		limit := 128 << 10
		if mode == "reconcile" {
			limit = 4096
		}
		for _, suffix := range []string{"", `{"another":"value"}`} {
			body := `{"operationId":"op"}` + strings.Repeat(" ", limit) + suffix
			response := httptest.NewRecorder()
			sessionDetectiveHandler(SessionContextRouteOptions{Native: native}, mode)(response, httptest.NewRequest(http.MethodPost, "/v0/datatug/session-context/detective"+query, strings.NewReader(body)))
			if response.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("%s oversized status=%d", mode, response.Code)
			}
		}
	}
}

func TestSessionDetectiveRequiresExactEmbeddedProfileAdmission(t *testing.T) {
	scope := facade4datatug.SessionOperationScope{Storage: "firestore", SpaceID: "space", ProjectID: "private-demo"}
	contextScope, subject, err := facade4datatug.EmbeddedDemoSessionScope(scope.SpaceID, scope.ProjectID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	environment := SessionContextEnvironment{EnvironmentID: "demo", IdentityDomain: contextScope.IdentityDomain, Subjects: []SessionContextSubject{{Scope: contextScope, Subject: subject}}, QuerySources: []SessionContextQuerySource{{Kind: "hosted-embedded", Origin: facade4datatug.HostedEmbeddedDemoOrigin, DatabaseID: "invoices-db", FixtureSHA256: "5723af1dacdb00392e96d04945b99a96f9a9a764cf9410b5a42d2775c9bec320", CatalogRevision: subject.ModelRevision}}}
	if !supportedSessionDetectiveEnvironment(scope, environment) {
		t.Fatal("verified profile unavailable")
	}
	for _, ordinary := range []SessionContextEnvironment{{EnvironmentID: "demo", IdentityDomain: "configured-domain"}, {EnvironmentID: "demo", IdentityDomain: contextScope.IdentityDomain, Subjects: environment.Subjects}} {
		if supportedSessionDetectiveEnvironment(scope, ordinary) {
			t.Fatal("ordinary configured Firestore profile advertised")
		}
	}
	environment.QuerySources[0].FixtureSHA256 = "changed"
	if supportedSessionDetectiveEnvironment(scope, environment) {
		t.Fatal("changed fixture advertised")
	}
}

func TestSessionDetectiveErrorClassificationDoesNotHideUnavailableAsDenied(t *testing.T) {
	for _, test := range []struct {
		err    error
		status int
	}{{facade4datatug.ErrDetectiveUnauthorized, 403}, {facade4datatug.ErrDetectiveUnavailable, 503}, {sessioncontext.ErrConflict, 409}, {sessioncontext.ErrNotFound, 404}, {errors.New("private provider detail"), 503}} {
		response := httptest.NewRecorder()
		sessionDetectiveError(response, test.err)
		if response.Code != test.status || strings.Contains(response.Body.String(), "private provider detail") {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
	}
}

func cloneSessionQuery(query url.Values) url.Values {
	out := url.Values{}
	for key, values := range query {
		out[key] = append([]string(nil), values...)
	}
	return out
}
