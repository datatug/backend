package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func watchHTTPRequest(service *facade4datatug.CloudWatchService, method, path, body, bearer string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		r.Header.Set("Authorization", bearer)
	}
	httpCloudWatch(CloudWatchRouteOptions{Service: service})(w, r)
	return w
}

func TestCloudWatchHTTPBoundsAndPrivateErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{watch.ErrForbidden, 403, "FORBIDDEN"}, {watch.ErrNotFound, 404, "NOT_FOUND"}, {watch.ErrInvalid, 400, "INVALID_REQUEST"},
		{watch.ErrConflict, 409, "CONFLICT"}, {watch.ErrStaleLease, 409, "CONFLICT"}, {watch.ErrCapacity, 429, "CAPACITY"}, {errors.New("private source credential"), 503, "UNAVAILABLE"},
	} {
		w := httptest.NewRecorder()
		watchError(w, fmt.Errorf("private wrapper: %w", tc.err))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || strings.Contains(w.Body.String(), "private") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unsafe error envelope: %d %s", w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/v0/datatug/watch/short", "/v0/datatug/watch/space/project/demo/wrong/watch/identity", "/v0/datatug/watch/space/../demo/v1/watch/identity"} {
		if _, _, err := watchRequestScope(httptest.NewRequest(http.MethodGet, path, nil)); !errors.Is(err, watch.ErrInvalid) {
			t.Fatalf("invalid scope accepted: %s %v", path, err)
		}
	}
	for _, body := range []string{"{", `{"recipient":"arbitrary"}`, `{} {}`, `{} trailing`, strings.Repeat("x", 256<<10+1)} {
		var input facade4datatug.WatchEnrollmentMutation
		if err := decodeWatchRequest(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), &input); !errors.Is(err, watch.ErrInvalid) {
			t.Fatal("invalid or oversized body accepted")
		}
	}
	for header, want := range map[string]string{"": "", "Basic secret": "", "Bearer": "", "Bearer  secret": "", "Bearer secret ": "", "bEaReR credential": "credential"} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", header)
		if got := watchBearer(r); got != want {
			t.Fatal("invalid bearer extraction", got)
		}
	}
	if w := watchHTTPRequest(nil, http.MethodGet, "/", "", ""); w.Code != 503 {
		t.Fatal("disabled Watch should be unavailable")
	}
}

// The real service executes against a unit DALGO database. This fixture proves
// HTTP authority/envelope behavior, not Firestore contention or provider sends.
type watchHTTPDatabase struct{ dal.DB }

func (watchHTTPDatabase) Adapter() dal.Adapter {
	return dal.NewAdapter("firestore", "unit-http-contract")
}

type watchHTTPContactPort struct {
	ref contract4linkage.RelationshipEntityRef
}

func (p watchHTTPContactPort) ResolveProjectOwnerContact(context.Context, dal.ReadTransaction, facade4datatug.SharedProjectCreateBinding) (contract4linkage.RelationshipEntityRef, error) {
	return p.ref, nil
}
func (p watchHTTPContactPort) ReadCurrentProjectContact(_ context.Context, _ dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (facade4datatug.ProjectContactState, error) {
	return facade4datatug.ProjectContactState{Ref: ref, Exists: ref == p.ref, Active: ref == p.ref, UserID: "alice"}, nil
}

func cloudWatchHTTPFixture(t *testing.T) (*facade4datatug.CloudWatchService, facade4datatug.WatchCloudScope) {
	t.Helper()
	db := watchHTTPDatabase{sneatcoretesting.NewMemoryDB()}
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	scope := facade4datatug.WatchCloudScope{SpaceID: "space", ProjectID: "project", Environment: "demo"}
	contact := contract4linkage.RelationshipEntityRef{SpaceID: "space", ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: "alice-contact"}}
	ports := watchHTTPContactPort{ref: contact}
	shared, err := facade4datatug.NewDetectiveSharedProjectService(db, fakeIDs{}, func() time.Time { return now }, &facade4datatug.PaidProjectOwnerLinksOptions{Roles: facade4datatug.ProjectRoleCatalog{Version: "http-test-1", Roles: []string{"owner", "viewer"}, OwnerRole: "owner"}, Owner: ports, Contacts: ports})
	if err != nil {
		t.Fatal(err)
	}
	detectiveService, err := facade4datatug.NewDetectiveService(shared, nil)
	if err != nil {
		t.Fatal(err)
	}
	pr, project := models4datatug.NewSharedLinkedProjectRecord(scope.SpaceID, scope.ProjectID)
	project.Project = models4datatug.Project{Access: models4datatug.AccessProtected, Storage: "firestore", Created: &models4datatug.Created{At: now}}
	project.WithRelatedAndIDs = contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}
	if _, err = project.ApplyDirectedRelationshipAndID(now, "alice", "space", contract4linkage.RelationshipItemRolesCommand{ItemRef: contact.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{"owner"}}}); err != nil {
		t.Fatal(err)
	}
	cr, graph := models4datatug.NewProjectContactLinkageRecord(contact)
	graph.WithRelatedIDs = contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}
	if _, err = graph.ApplyDirectedRelationshipAndID(now, "alice", "space", contract4linkage.RelationshipItemRolesCommand{ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: "project"}, Add: &contract4linkage.RolesCommand{RolesToItem: []string{"owner"}}}); err != nil {
		t.Fatal(err)
	}
	ar, admission := models4datatug.NewDetectiveDemoAdmissionRecord(scope.SpaceID, scope.ProjectID)
	*admission = models4datatug.DetectiveDemoAdmission{Version: 1, ActorID: "alice", SpaceID: "space", ProjectID: "project", TemplateCommit: template4datatug.DemoProjectCommit, Environments: []string{"demo"}, CreatedAt: now}
	if err = db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for _, row := range []record.Record{pr, cr, ar} {
			if e := tx.Set(ctx, row); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	query := datatug.QueryDefWithFolderPath{FolderPath: "http"}
	if err = json.Unmarshal([]byte(`{"id":"query","title":"HTTP bundle query","type":"TugQL","text":"from chinook.Customer","createdAt":"2026-10-24T12:00:00Z","federation":{"ovdbBaseUrl":"https://demodb.dev/ovdb","tables":[{"database":"chinook","name":"Customer"}]}}`), &query.QueryDef); err != nil {
		t.Fatal(err)
	}
	qr, q := models4datatug.NewSharedProjectQueryRecord("space", "project", "http", "query")
	*q = models4datatug.SharedProjectQuery{Version: 1, SpaceID: "space", ProjectID: "project", FolderPath: "http", QueryID: "query", Query: query, Revision: models4datatug.SharedProjectQueryRevision(query), UpdatedAt: now}
	if err = db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, qr) }); err != nil {
		t.Fatal(err)
	}
	check := detective.Check{ID: "http-check", Title: "HTTP source bundle", Steps: []detective.Step{{ID: "query", Kind: "query", QueryID: "http/query"}}}
	if _, err = detectiveServiceAction(detectiveService, check); err != nil {
		t.Fatal(err)
	}
	service, err := facade4datatug.NewCloudWatchService(facade4datatug.CloudWatchOptions{DB: db, Detective: detectiveService, Now: func() time.Time { return now }, Identity: func(_ context.Context, _ dal.ReadTransaction, user string) (watch.RecipientAuthority, error) {
		if user != "alice" {
			return watch.RecipientAuthority{}, watch.ErrForbidden
		}
		return watch.RecipientAuthority{AccountID: "personal-account", Email: "alice@example.test"}, nil
	}, AllowedOrigins: []string{"https://datatug.app"}, ProjectUIBase: func(facade4datatug.WatchCloudScope) string {
		return "https://datatug.app/space/space/store/firestore/project/project"
	}, Enqueue: func(context.Context, string, time.Duration) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return service, scope
}

func detectiveServiceAction(service *facade4datatug.DetectiveService, check detective.Check) (facade4datatug.HostedDetectiveResponse, error) {
	return service.Action(context.Background(), "alice", facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: "space", OperationID: "http-check", ActionRequest: detective.ActionRequest{Type: "save-check", Project: "project", Check: &check}})
}

func TestCloudWatchHTTPAuthenticationAndScopeFailures(t *testing.T) {
	service, _ := cloudWatchHTTPFixture(t)
	base := "/v0/datatug/watch/space/project/demo/v1/watch/"
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(401)
		return nil, errors.New("private authentication detail")
	}
	if w := watchHTTPRequest(service, http.MethodGet, base+"identity", "", ""); w.Code != 401 || strings.Contains(w.Body.String(), "private") {
		t.Fatal("authentication failure reached Watch")
	}
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return nil, nil
	}
	if w := watchHTTPRequest(service, http.MethodGet, base+"identity", "", ""); w.Code != 403 {
		t.Fatal("missing typed identity admitted")
	}
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(r.Context(), facade.NewUserContext("outsider")), nil
	}
	if w := watchHTTPRequest(service, http.MethodGet, base+"identity", "", ""); w.Code != 403 {
		t.Fatalf("outsider admitted: %d %s", w.Code, w.Body.String())
	}
	if w := watchHTTPRequest(service, http.MethodGet, "/v0/datatug/watch/broken", "", ""); w.Code != 400 {
		t.Fatal("malformed scope admitted")
	}
	if w := watchHTTPRequest(service, http.MethodOptions, base+"identity", "", ""); w.Code != 204 {
		t.Fatalf("preflight unavailable: %d %s", w.Code, w.Body.String())
	}
	for _, tc := range []struct {
		method, path, body, token string
		status                    int
	}{
		{"POST", "runner/register", `{}`, "", 401}, {"GET", "runner/bundle", `{}`, "Bearer invalid", 400},
		{"POST", "runner/bundle", `{broken`, "Bearer invalid", 400}, {"POST", "runner/bundle", `{}`, "Bearer invalid", 400},
		{"POST", "runner/register", `{}`, "Bearer invalid", 403},
	} {
		w := watchHTTPRequest(service, tc.method, base+tc.path, tc.body, tc.token)
		if w.Code != tc.status {
			t.Fatalf("runner admission %s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
}

func TestCloudWatchHTTPEnrollmentAndDelegatedProtocol(t *testing.T) {
	service, _ := cloudWatchHTTPFixture(t)
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(r.Context(), facade.NewUserContext("alice")), nil
	}
	base := "/v0/datatug/watch/space/project/demo/v1/watch/"
	sources := watchHTTPRequest(service, "GET", base+"sources", "", "")
	var inventory struct {
		Sources []facade4datatug.WatchSource `json:"sources"`
	}
	if sources.Code != 200 || json.Unmarshal(sources.Body.Bytes(), &inventory) != nil || len(inventory.Sources) == 0 {
		t.Fatalf("source inventory: %d %s", sources.Code, sources.Body.String())
	}
	ids := []string{}
	for _, source := range inventory.Sources {
		ids = append(ids, source.ID)
	}
	body, err := json.Marshal(facade4datatug.WatchEnrollmentRequest{OperationID: "enroll-http", SourceIDs: ids, Capabilities: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	created := watchHTTPRequest(service, "POST", base+"enrollments", string(body), "")
	var result facade4datatug.WatchEnrollmentResult
	if created.Code != 200 || json.Unmarshal(created.Body.Bytes(), &result) != nil || result.Token == "" {
		t.Fatalf("create enrollment: %d %s", created.Code, created.Body.String())
	}
	for _, path := range []string{"enrollments", "identity", "definitions"} {
		w := watchHTTPRequest(service, "GET", base+path, "", "")
		if w.Code != 200 || strings.Contains(w.Body.String(), result.Token) || strings.Contains(w.Body.String(), "tokenHash") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("private GET %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	mutation, _ := json.Marshal(facade4datatug.WatchEnrollmentMutation{ID: result.Enrollment.ID, ExpectedRevision: result.Enrollment.Revision})
	rotated := watchHTTPRequest(service, "POST", base+"enrollments/rotate", string(mutation), "")
	var next facade4datatug.WatchEnrollmentResult
	if rotated.Code != 200 || json.Unmarshal(rotated.Body.Bytes(), &next) != nil || next.Token == "" || next.Token == result.Token {
		t.Fatalf("rotate: %d %s", rotated.Code, rotated.Body.String())
	}
	if w := watchHTTPRequest(service, "POST", base+"runner/register", `{}`, "Bearer "+next.Token); w.Code != 200 {
		t.Fatalf("runner route: %d %s", w.Code, w.Body.String())
	}
	d := watch.Definition{Scope: watch.Scope{Namespace: "space", Project: "project", Environment: "demo"}, ID: "http-watch", Title: "HTTP Watch", CheckID: "http-check", CheckVersion: "1", Visibility: "personal", Schedule: watch.Schedule{IntervalSeconds: 5}, Trigger: "becomes_true", InitialObservation: "baseline", Mode: "continuous"}
	definitionBody, _ := json.Marshal(map[string]any{"definition": d, "operationId": "http-watch-create", "expectedVersion": 0})
	if w := watchHTTPRequest(service, "POST", base+"definition", string(definitionBody), ""); w.Code != 200 {
		t.Fatalf("Watch creation: %d %s", w.Code, w.Body.String())
	}
	server, _, err := service.ForRunner(context.Background(), next.Token, facade4datatug.WatchCloudScope{SpaceID: "space", ProjectID: "project", Environment: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if err = server.Store.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	claimed := watchHTTPRequest(service, "POST", base+"runner/claim", `{}`, "Bearer "+next.Token)
	var lease struct {
		Claim *watch.Claim `json:"claim"`
	}
	if claimed.Code != 200 || json.Unmarshal(claimed.Body.Bytes(), &lease) != nil || lease.Claim == nil {
		t.Fatalf("claim: %d %s", claimed.Code, claimed.Body.String())
	}
	bundleBody, _ := json.Marshal(facade4datatug.WatchBundleRequest{ClaimID: lease.Claim.ClaimID, Fence: lease.Claim.Fence})
	bundled := watchHTTPRequest(service, "POST", base+"runner/bundle", string(bundleBody), "Bearer "+next.Token)
	if bundled.Code != 200 || !strings.Contains(bundled.Body.String(), `"checkId":"http-check"`) || strings.Contains(bundled.Body.String(), next.Token) {
		t.Fatalf("immutable scoped bundle: %d %s", bundled.Code, bundled.Body.String())
	}

	catalogBody, err := json.Marshal(map[string]any{"claimId": lease.Claim.ClaimID, "fence": lease.Claim.Fence, "serviceRead": map[string]any{"contract": "watch-service-read/1", "phase": "catalog"}})
	if err != nil {
		t.Fatal("catalog request encoding")
	}
	catalog := watchHTTPRequest(service, "POST", base+"runner/bundle", string(catalogBody), "Bearer "+next.Token)
	if catalog.Code != http.StatusOK || strings.Contains(catalog.Body.String(), `"resolution"`) || strings.Contains(catalog.Body.String(), next.Token) {
		t.Fatalf("legacy catalog envelope status: %d", catalog.Code)
	}
	badBody, err := json.Marshal(map[string]any{"claimId": lease.Claim.ClaimID, "fence": lease.Claim.Fence, "serviceRead": map[string]any{"contract": "watch-service-read/1", "phase": "catalog", "subject": "forged"}})
	if err != nil {
		t.Fatal("invalid catalog request encoding")
	}
	if rejected := watchHTTPRequest(service, "POST", base+"runner/bundle", string(badBody), "Bearer "+next.Token); rejected.Code != http.StatusBadRequest {
		t.Fatalf("closed service request status: %d", rejected.Code)
	}
	mutation, _ = json.Marshal(facade4datatug.WatchEnrollmentMutation{ID: next.Enrollment.ID, ExpectedRevision: next.Enrollment.Revision})
	revoked := watchHTTPRequest(service, "POST", base+"enrollments/revoke", string(mutation), "")
	if revoked.Code != 200 || !strings.Contains(revoked.Body.String(), `"revoked":true`) {
		t.Fatalf("revoke: %d %s", revoked.Code, revoked.Body.String())
	}
	if w := watchHTTPRequest(service, "POST", base+"runner/register", `{}`, "Bearer "+next.Token); w.Code != 403 {
		t.Fatal("revoked runner credential admitted")
	}
	// Even a rejected domain mutation executes the same post-response bounded
	// publication path; no request body can choose the publication scope.
	if w := watchHTTPRequest(service, "POST", base+"read", `{"id":"missing"}`, ""); w.Code != 404 {
		t.Fatalf("delegated mutation: %d %s", w.Code, w.Body.String())
	}
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "sources", `{}`}, {"PUT", "enrollments", `{}`}, {"POST", "enrollments", `{"actorId":"outsider"}`},
		{"POST", "enrollments", `{}`}, {"GET", "enrollments/revoke", `{}`}, {"POST", "enrollments/revoke", `{broken`},
		{"POST", "enrollments/revoke", `{}`}, {"POST", "enrollments/rotate", `{}`},
	} {
		w := watchHTTPRequest(service, tc.method, base+tc.path, tc.body, "")
		if w.Code != 400 {
			t.Fatalf("invalid enrollment contract %s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"sources", "enrollments"} {
		verifyAuthenticatedRequest = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
			return facade.NewContextWithUser(r.Context(), facade.NewUserContext("outsider")), nil
		}
		if w := watchHTTPRequest(service, "GET", base+path, "", ""); w.Code != 403 {
			t.Fatal("outsider private inventory admitted")
		}
	}
}

// DALGO memory serializes JSON; Firestore serializes firestore tags and int64.
// Keep the private enrollment fields and scalar engine metadata in the explicit
// provider shape without changing production models to satisfy a test adapter.
type watchHTTPEnrollmentWire struct {
	facade4datatug.WatchRunnerEnrollment
	Environment string `json:"environment"`
	TokenHash   string `json:"tokenHash"`
	RequestHash string `json:"requestHash"`
}

func watchHTTPWire(r record.Record) record.Record {
	if g, ok := r.Data().(*facade4datatug.WatchRunnerEnrollment); ok {
		return record.NewRecordWithData(r.Key(), &watchHTTPEnrollmentWire{*g, g.Environment, g.TokenHash, g.RequestHash})
	}
	return r
}
func watchHTTPNormalize(r record.Record) {
	if m, ok := r.Data().(map[string]any); ok {
		for _, field := range []string{"revision", "pendingOutbox", "ready", "updated"} {
			if v, ok := m[field].(float64); ok {
				m[field] = int64(v)
			}
		}
	}
}

type watchHTTPCodecRead struct{ dal.ReadTransaction }

func (tx watchHTTPCodecRead) Get(ctx context.Context, r record.Record) error {
	if g, ok := r.Data().(*facade4datatug.WatchRunnerEnrollment); ok {
		wire := watchHTTPEnrollmentWire{}
		raw := record.NewRecordWithData(r.Key(), &wire)
		e := tx.ReadTransaction.Get(ctx, raw)
		r.SetError(e)
		if e == nil {
			*g = wire.WatchRunnerEnrollment
			g.Environment = wire.Environment
			g.TokenHash = wire.TokenHash
			g.RequestHash = wire.RequestHash
		}
		return e
	}
	if m, ok := r.Data().(map[string]any); ok {
		value := map[string]any{}
		e := tx.ReadTransaction.Get(ctx, record.NewRecordWithData(r.Key(), &value))
		r.SetError(e)
		if e == nil {
			for k := range m {
				delete(m, k)
			}
			for k, v := range value {
				m[k] = v
			}
			watchHTTPNormalize(r)
		}
		return e
	}
	e := tx.ReadTransaction.Get(ctx, r)
	if e == nil {
		watchHTTPNormalize(r)
	}
	return e
}
func (tx watchHTTPCodecRead) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	q := query.(dal.StructuredQuery)
	from := q.From().Base().(dal.CollectionRef)
	enrollment := from.Name() == "watchRunnerEnrollments"
	maps := strings.HasPrefix(from.Name(), "dt_watch_")
	if enrollment || maps {
		builder := dal.From(from).NewQuery().Where(watchHTTPCondition(q.Where())).Limit(q.Limit())
		if len(q.OrderBy()) > 0 {
			builder = builder.OrderBy(q.OrderBy()...)
		}
		if q.StartAfter() != "" {
			builder = builder.StartAfter(q.StartAfter())
		}
		query = builder.SelectIntoRecord(func() record.Record {
			var data any = new(watchHTTPEnrollmentWire)
			if maps {
				data = new(map[string]any)
			}
			return record.NewRecordWithData(record.NewIncompleteKey(from.Name(), reflect.String, from.Parent()), data)
		})
	}
	r, e := tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, query)
	if e != nil {
		return nil, e
	}
	return watchHTTPCodecReader{r, enrollment, maps}, nil
}

type watchHTTPCodecReader struct {
	dal.RecordsReader
	enrollment, maps bool
}

func (r watchHTTPCodecReader) Next() (record.Record, error) {
	row, e := r.RecordsReader.Next()
	if e != nil {
		return row, e
	}
	if r.enrollment {
		w := row.Data().(*watchHTTPEnrollmentWire)
		g := w.WatchRunnerEnrollment
		g.Environment = w.Environment
		g.TokenHash = w.TokenHash
		g.RequestHash = w.RequestHash
		return record.NewRecordWithData(row.Key(), &g), nil
	}
	if r.maps {
		row = record.NewRecordWithData(row.Key(), *row.Data().(*map[string]any))
	}
	watchHTTPNormalize(row)
	return row, nil
}

type watchHTTPCodecWrite struct{ dal.ReadwriteTransaction }

func (tx watchHTTPCodecWrite) Get(ctx context.Context, r record.Record) error {
	return (watchHTTPCodecRead{tx.ReadwriteTransaction}).Get(ctx, r)
}
func (tx watchHTTPCodecWrite) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	return (watchHTTPCodecRead{tx.ReadwriteTransaction}).ExecuteQueryToRecordsReader(ctx, q)
}
func (tx watchHTTPCodecWrite) Set(ctx context.Context, r record.Record) error {
	return tx.ReadwriteTransaction.Set(ctx, watchHTTPWire(r))
}
func (tx watchHTTPCodecWrite) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	return tx.ReadwriteTransaction.Insert(ctx, watchHTTPWire(r), o...)
}
func (db watchHTTPDatabase) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error { return fn(ctx, watchHTTPCodecRead{tx}) }, o...)
}
func (db watchHTTPDatabase) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return fn(ctx, watchHTTPCodecWrite{tx}) }, o...)
}
func (db watchHTTPDatabase) Get(ctx context.Context, r record.Record) error {
	return db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error { return tx.Get(ctx, r) })
}

// The memory adapter's predicate evaluator does not implement its typed ID
// sentinel. Enrollment payload IDs are checked against the immutable row key by
// production; map this one provider query to that exact stored field in tests.
func watchHTTPCondition(c dal.Condition) dal.Condition {
	switch v := c.(type) {
	case dal.Comparison:
		if f, ok := v.Left.(dal.FieldRef); ok && f.IsID() {
			v.Left = dal.Field("id")
		}
		return v
	case dal.GroupCondition:
		items := v.Conditions()
		mapped := make([]dal.Condition, len(items))
		for i, item := range items {
			mapped[i] = watchHTTPCondition(item)
		}
		return dal.NewGroupCondition(v.Operator(), mapped...)
	}
	return c
}
