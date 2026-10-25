package api4datatug_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/google/uuid"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// Keep real DAL transactions and current admission; inject only a read failure
// after the fixture has been seeded, so transport classification is exercised.
type summaryScopeFailureDB struct {
	dal.DB
	failure error
}
type summaryScopeFailureRead struct {
	dal.ReadTransaction
	db *summaryScopeFailureDB
}
type summaryScopeFailureWrite struct {
	dal.ReadwriteTransaction
	read summaryScopeFailureRead
}

func (tx summaryScopeFailureRead) Get(ctx context.Context, r record.Record) error {
	if tx.db.failure != nil {
		return tx.db.failure
	}
	return tx.ReadTransaction.Get(ctx, r)
}
func (tx summaryScopeFailureWrite) Get(ctx context.Context, r record.Record) error {
	return tx.read.Get(ctx, r)
}
func (db *summaryScopeFailureDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, summaryScopeFailureRead{ReadTransaction: tx, db: db})
	}, options...)
}
func (db *summaryScopeFailureDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, summaryScopeFailureWrite{ReadwriteTransaction: tx, read: summaryScopeFailureRead{ReadTransaction: tx, db: db}})
	}, options...)
}

func TestCheckSummaryHTTPMissingAndInaccessibleScopesHaveIdenticalDenials(t *testing.T) {
	probe := &summaryScopeFailureDB{DB: sneatcoretesting.NewMemoryDB()}
	_, _, _, service, ref, _ := shippingNativeFixture(t, probe)
	original := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = original })
	apicore.GetAuthTokenFromHttpRequest = func(*http.Request, bool) (*sneatauth.Token, error) {
		return &sneatauth.Token{UID: "existing-inaccessible-actor"}, nil
	}
	handlers := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, nil, api4datatug.RouteOptions{Shipping: api4datatug.ShippingRouteOptions{Service: service}, CheckSummaries: api4datatug.CheckSummaryRouteOptions{Enabled: true}})
	issued := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	var operation uuid.UUID
	binary.BigEndian.PutUint64(operation[:8], uint64(issued.UnixMilli())<<16)
	operation[6], operation[8] = 0x70, 0x80
	call := func(method, space, project string) *httptest.ResponseRecorder {
		t.Helper()
		path := "/v0/datatug/shipping/check-summary"
		var raw []byte
		if method == http.MethodPost {
			var err error
			raw, err = json.Marshal(models4datatug.CheckSummaryRequest{SchemaVersion: models4datatug.CheckSummarySchema, SpaceID: space, Project: project, Environment: "demo", OperationID: operation.String(), ExecutedAt: issued, Checks: []models4datatug.ReportedCheckResult{{CheckID: "pass", CheckVersion: 1, ExecutionStatus: "completed", Outcome: "pass"}}})
			if err != nil {
				t.Fatal(err)
			}
		} else {
			query := url.Values{"spaceID": {space}, "project": {project}, "environment": {"demo"}, "summaryId": {strings.Repeat("A", 43)}}
			path += "?" + query.Encode()
		}
		r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer verified-test-identity")
		w := httptest.NewRecorder()
		handlers[method+" /v0/datatug/shipping/check-summary"](w, r)
		return w
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			inaccessible := call(method, ref.SpaceID, ref.ProjectID)
			if inaccessible.Code != http.StatusForbidden || inaccessible.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("existing scope was not denied safely: %d %s", inaccessible.Code, inaccessible.Body)
			}
			for _, scope := range [][2]string{{ref.SpaceID, "nonexistent-project"}, {"nonexistent-space", ref.ProjectID}} {
				missing := call(method, scope[0], scope[1])
				if missing.Code != inaccessible.Code || missing.Body.String() != inaccessible.Body.String() || missing.Header().Get("Cache-Control") != inaccessible.Header().Get("Cache-Control") {
					t.Fatalf("missing scope disclosed existence: %d %s versus %d %s", missing.Code, missing.Body, inaccessible.Code, inaccessible.Body)
				}
			}
			for _, failure := range []struct {
				err    error
				status int
			}{{fmt.Errorf("private wrapped scope: %w", record.ErrRecordNotFound), http.StatusForbidden}, {errors.New("private owning storage outage"), http.StatusServiceUnavailable}, {context.Canceled, http.StatusRequestTimeout}, {context.DeadlineExceeded, http.StatusRequestTimeout}} {
				probe.failure = failure.err
				response := call(method, ref.SpaceID, ref.ProjectID)
				probe.failure = nil
				if response.Code != failure.status || response.Header().Get("Cache-Control") != "no-store" || strings.Contains(response.Body.String(), "private") {
					t.Fatalf("real store failure classification changed: %d %s", response.Code, response.Body)
				}
				if failure.status == http.StatusForbidden && response.Body.String() != inaccessible.Body.String() {
					t.Fatal("wrapped missing scope changed the safe denial body")
				}
			}
		})
	}
}

func TestCheckSummaryActualCheckHTTPReportAndReopen(t *testing.T) {
	testCheckSummaryActualCheckHTTPReportAndReopen(t)
}

func testCheckSummaryActualCheckHTTPReportAndReopen(t *testing.T, databases ...dal.DB) {
	testCheckSummaryActualCheckHTTPReportAndReopenWithAuth(t, nil, databases...)
}

func testCheckSummaryActualCheckHTTPReportAndReopenWithAuth(t *testing.T, configureAuth func(*testing.T) map[string]string, databases ...dal.DB) {
	_, ctx, _, service, ref, _ := shippingNativeFixture(t, databases...)
	_, e := service.PublishShippingSource(ctx, projectActorTestID, models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "summary-publish", Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	installed, e := service.InstallShippingComponent(ctx, projectActorTestID, models4datatug.ShippingComponentInstallRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "summary-install", ComponentID: template4datatug.ShippingComponentID, Version: template4datatug.ShippingComponentVersion, ComponentDigest: template4datatug.ShippingComponentDigest})
	if e != nil {
		t.Fatal(e)
	}
	order := apicontract.NewIntegerValue("11045")
	ran, e := service.Action(ctx, projectActorTestID, facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "summary-real-check", ActionRequest: detective.ActionRequest{Type: "run-check", Project: ref.ProjectID, CheckID: installed.CheckIDs[0], Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: &order}}}})
	if e != nil || ran.Run == nil || ran.Run.ExecutionStatus != "completed" {
		t.Fatalf("real Check execution: %+v %v", ran, e)
	}
	original := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = original })
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, _ bool) (*sneatauth.Token, error) {
		switch r.Header.Get("Authorization") {
		case "Bearer verified":
			return &sneatauth.Token{UID: projectActorTestID}, nil
		case "Bearer foreign":
			return &sneatauth.Token{UID: "foreign"}, nil
		default:
			return nil, errors.New("unauthenticated")
		}
	}
	var bearerTokens map[string]string
	if configureAuth != nil {
		bearerTokens = configureAuth(t)
	}
	handlers := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, nil, api4datatug.RouteOptions{Shipping: api4datatug.ShippingRouteOptions{Service: service}, CheckSummaries: api4datatug.CheckSummaryRouteOptions{Enabled: true}})
	var operation uuid.UUID
	binary.BigEndian.PutUint64(operation[:8], uint64(ran.Run.StartedAt.UnixMilli())<<16)
	operation[6], operation[8] = 0x70, 0x80
	request := models4datatug.CheckSummaryRequest{SchemaVersion: models4datatug.CheckSummarySchema, SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: operation.String(), ExecutedAt: ran.Run.StartedAt, Checks: []models4datatug.ReportedCheckResult{{CheckID: ran.Run.CheckID, CheckVersion: int64(ran.Run.Definition.Version), ExecutionStatus: ran.Run.ExecutionStatus, Outcome: ran.Run.Outcome, Severity: ran.Run.Severity, DurationMs: ran.Run.DurationMs}}}
	body, e := json.Marshal(request)
	if e != nil {
		t.Fatal(e)
	}
	call := func(method, address, actor string, body []byte, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, address, strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		if actor != "" {
			token := actor
			if bearerTokens != nil && bearerTokens[actor] != "" {
				token = bearerTokens[actor]
			}
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handlers[method+" /v0/datatug/shipping/check-summary"](w, r)
		if w.Code != want {
			t.Fatalf("%s status %d: %s", method, w.Code, w.Body)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cacheable report")
		}
		return w
	}
	path := "/v0/datatug/shipping/check-summary"
	w := call("POST", path, "verified", body, 200)
	var first models4datatug.CheckSummary
	if e = json.Unmarshal(w.Body.Bytes(), &first); e != nil {
		t.Fatal(e)
	}
	if first.Provenance != "client-reported" || first.ExpiresAt.Sub(first.CreatedAt) != 7*24*time.Hour || len(first.Checks) != 1 || first.Checks[0].Outcome != ran.Run.Outcome {
		t.Fatal("minimal reported result lost")
	}
	for _, forbidden := range []string{"SELECT ", "order_id", "inputs", "definition", "recordset", "steps", "actor", "operationId"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Fatalf("sensitive field escaped: %s", forbidden)
		}
	}
	query := url.Values{"spaceID": {ref.SpaceID}, "project": {ref.ProjectID}, "environment": {"demo"}, "summaryId": {first.SummaryID}}
	opened := call("GET", path+"?"+query.Encode(), "verified", nil, 200)
	if opened.Body.String() != w.Body.String() {
		t.Fatal("read/retry contract drift")
	}
	retry := call("POST", path, "verified", body, 200)
	if retry.Body.String() != w.Body.String() {
		t.Fatal("retry changed reference or expiry")
	}
	call("GET", path+"?"+query.Encode(), "", nil, 401)
	call("GET", path+"?"+query.Encode(), "foreign", nil, 403)
	query.Set("environment", "foreign")
	call("GET", path+"?"+query.Encode(), "verified", nil, 403)
	request.Checks[0].Outcome = "unknown"
	body, e = json.Marshal(request)
	if e != nil {
		t.Fatal(e)
	}
	call("POST", path, "verified", body, 409)
}
