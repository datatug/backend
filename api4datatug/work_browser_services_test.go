//go:build integration

package api4datatug

import (
	"cloud.google.com/go/firestore"
	"context"
	"encoding/json"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	firebase "firebase.google.com/go/v4"
	firebaseauth "firebase.google.com/go/v4/auth"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	detectivecore "github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/briefs4contactus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/strongo/strongoapp/person"
	"github.com/strongo/strongoapp/with"

	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"google.golang.org/api/option"
)

// This is an explicit host declaration for an owned emulator project, not an
// execution substitute. The existing Shipping service owns the actual SQLite
// revisions, publication, query execution, evidence manifests and permissions.
type workBrowserEnvironments struct{}

func (workBrowserEnvironments) ReadProjectEnvironments(_ context.Context, _ dal.ReadTransaction, space, project string) ([]facade4datatug.HostedProjectEnvironmentBinding, error) {
	if space != "space" || project != "project" {
		return nil, facade4datatug.ErrDetectiveUnauthorized
	}
	return []facade4datatug.HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "uat", NativeSources: []string{m.ShippingSourceID}}}, nil
}

// Call before binding Work handlers: this replaces f.service with the final
// composed source-aware Work service. Firebase verification remains installed by
// TestWorkBrowserHost; every registered endpoint is a production HTTP handler.
func registerWorkBrowserServices(t *testing.T, f *workFirestoreFixture, mux *http.ServeMux) {
	t.Helper()
	workRequireEmulator(t, "FIREBASE_AUTH_EMULATOR_HOST")
	db := f.mounted.DB()
	shared := workPaidAdmissionService(t, db, f.now)
	repairWorkBrowserDiscovery(t, f, shared)
	detective, err := facade4datatug.NewDetectiveService(shared, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigurePaidEnvironments(workBrowserEnvironments{}); err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigureShippingSQL(); err != nil {
		t.Fatal(err)
	}
	store, err := facade4datatug.NewHostedIncidentStore(shared, "firestore")
	if err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigureIncidents(store, "firestore"); err != nil {
		t.Fatal(err)
	}
	actorContext := facade.NewContextWithUser(f.ctx, facade.NewUserContext("alice"))
	t.Log("WORK_BROWSER_CONFIG initializing actual Shipping source")
	_, err = detective.ShippingAction(actorContext, "alice", m.ShippingAction{SpaceID: "space", ProjectID: "project", SourceID: m.ShippingSourceID, OperationID: "work-browser-initialize", Action: "initialize"})
	if err != nil {
		t.Fatal(err)
	}
	t.Log("WORK_BROWSER_CONFIG publishing actual Shipping source")
	_, err = detective.PublishShippingSource(actorContext, "alice", m.ShippingPublicationRequest{SpaceID: "space", ProjectID: "project", SourceID: m.ShippingSourceID, Environment: "uat", OperationID: "work-browser-publish", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	sourceScope, subject, err := detective.ShippingContextScope(actorContext, "alice", "space", "project", "uat")
	if err != nil {
		t.Fatal(err)
	}
	// Create the actual project environment through its normal revision API.
	space := "space"
	t.Log("WORK_BROWSER_CONFIG reading native environment metadata")
	envState, err := shared.ReadEnvironmentState(actorContext, "alice", dto.EnvironmentScope{StoreID: "firestore", SpaceID: &space, ProjectID: "project"})
	if err != nil {
		t.Fatalf("native environment metadata: %v", err)
	}
	found := false
	for _, env := range envState.Environments {
		if env.ID == "uat" {
			found = true
		}
	}
	if !found {
		_, err = shared.CreateEnvironment(actorContext, "alice", dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: envState.Scope, IfRevision: envState.Revision, OperationID: envState.ScopeBinding + ".4cc08689-cce2-4386-8192-a2085a534d21"}, Name: "uat"})
		if err != nil {
			t.Fatalf("native environment creation: %v", err)
		}
	}
	// Native authoring rechecks the real Auth emulator and durable account status.
	app, err := firebase.NewApp(f.ctx, &firebase.Config{ProjectID: f.projectID}, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	auth, err := app.Auth(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alice", "bob", "viewer", "outsider"} {
		if _, err = auth.GetUser(f.ctx, id); firebaseauth.IsUserNotFound(err) {
			_, err = auth.CreateUser(f.ctx, (&firebaseauth.UserToCreate{}).UID(id).Email(id+"@work.example.test").Password("work-emulator-only-2026").EmailVerified(true))
		}
		if err != nil {
			t.Fatal(err)
		}
		entry := dbo4userus.NewUserEntry(id)
		snapshot, e := f.client.Doc(entry.Key.String()).Get(f.ctx)
		if e != nil {
			// Only an absent account is seeded; disabled/merged accounts stay disabled.
			if status.Code(e) != codes.NotFound || (snapshot != nil && snapshot.Exists()) {
				t.Fatal(e)
			}
			entry.Data.Status = dbmodels.StatusActive
			if _, e = f.client.Doc(entry.Key.String()).Create(f.ctx, entry.Data); e != nil {
				t.Fatal(e)
			}
		}
	}
	activeAccount := func(ctx context.Context, actor string) error {
		if facade.GetUserContext(ctx).GetUserID() != actor {
			return facade4datatug.ErrDetectiveUnauthorized
		}
		user, e := auth.GetUser(ctx, actor)
		if e != nil {
			return e
		}
		if user.Disabled {
			return facade4datatug.ErrDetectiveUnauthorized
		}
		read := func(ctx context.Context, tx dal.ReadTransaction) error {
			entry := dbo4userus.NewUserEntry(actor)
			if e := tx.Get(ctx, entry.Record); e != nil {
				if record.IsNotFound(e) {
					return facade4datatug.ErrDetectiveUnauthorized
				}
				return e
			}
			if entry.Data.Status != dbmodels.StatusActive || entry.Data.MergedIntoUserID != "" {
				return facade4datatug.ErrDetectiveUnauthorized
			}
			return nil
		}
		if tx, ok := facade4datatug.NativeSessionAccountReader(ctx, actor, db); ok {
			return read(ctx, tx)
		}
		return db.RunReadonlyTransaction(ctx, read)
	}
	base := NewSessionContextRouteOptions(f.mounted, shared, GitHubProjectRouteOptions{}, func(_ context.Context, p SessionContextProject) ([]SessionContextEnvironment, error) {
		if p.Storage != "firestore" || p.SpaceID != "space" || p.Project != "project" {
			return nil, sessioncontext.ErrForbidden
		}
		return []SessionContextEnvironment{{EnvironmentID: sourceScope.EnvironmentID, IdentityDomain: sourceScope.IdentityDomain, Title: "UAT shipping"}}, nil
	})
	options, err := WithHostedShippingSessionContext(base, f.mounted, detective, activeAccount)
	if err != nil {
		t.Fatalf("shipping session context composition: %v", err)
	}
	// The wrapper adds Shipping metadata to the base scope. Collapse the identical
	// initial placeholder so Work and native pickers expose one real source scope.
	resolved := options.Resolve
	options.Resolve = func(ctx context.Context, actor string, p SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		service, principal, caps, e := resolved(ctx, actor, p)
		if e != nil {
			return service, principal, caps, e
		}
		envs := make([]SessionContextEnvironment, 0, len(caps.Environments))
		for _, env := range caps.Environments {
			if len(env.Subjects) > 0 {
				envs = append(envs, env)
			}
		}
		caps.Environments = envs
		return service, principal, caps, nil
	}
	options.refreshWorkService()
	var ok bool
	f.service, ok = options.Work.(*facade4datatug.WorkService)
	if !ok {
		t.Fatal("source-aware Work service unavailable")
	}
	if path := os.Getenv("DATATUG_WORK_WATCH_CONFIG"); path != "" {
		if err = f.service.ConfigureWatchFile(path); err != nil {
			t.Fatal("Work Watch bridge configuration invalid")
		}
		if err = f.service.PublishWatchCoordination(actorContext, "alice", "space", "project"); err != nil {
			t.Fatal(err)
		}
		t.Log("WORK_WATCH_BRIDGE_READY private runtime mappings validated; credential-free coordinator descriptor published")
	}
	f.environments = []m.WorkEnvironment{{EnvironmentID: sourceScope.EnvironmentID, IdentityDomain: sourceScope.IdentityDomain, Title: "UAT shipping", Subjects: []m.WorkSubject{{ID: "shipping-order-id", Label: "Order ID", Subject: subject, Type: "integer", Shape: "scalar"}}}}
	query := datatug.QueryDefWithFolderPath{FolderPath: "shipping"}
	query.ID, query.Title, query.CreatedAt = "order-receipt", "Order receipt evidence", f.now.Format(time.RFC3339)
	query.Type, query.ConnectionID, query.Text = datatug.QueryTypeSQL, m.ShippingSourceID, "SELECT r.request_id AS row_key,w.generation AS source_generation,NULL AS evidence_ref FROM requests r JOIN receipts rc ON rc.request_id=r.request_id AND rc.message_id=r.message_id CROSS JOIN workspace_state w WHERE r.order_id=@order_id"
	query.Parameters = datatug.Parameters{{ID: "order_id", Type: "integer", IsRequired: true}}
	query.Recordsets = []datatug.RecordsetDefinition{{Type: "recordset", Columns: datatug.RecordsetColumnDefs{{Name: "row_key", Type: "string"}, {Name: "source_generation", Type: "string"}, {Name: "evidence_ref", Type: "string"}}}}
	existing, e := shared.ReadSharedProjectQuery(actorContext, "alice", "space", "project", "shipping", query.ID)
	if e != nil && !record.IsNotFound(e) {
		t.Fatal(e)
	}
	upgradeQuery := false
	if existing != nil {
		var previous datatug.QueryDefWithFolderPath
		if json.Unmarshal(existing.Query, &previous) != nil {
			t.Fatal("invalid existing fixture query")
		}
		upgradeQuery = previous.Text == "SELECT count(*) AS n FROM requests WHERE order_id=@order_id" && previous.ConnectionID == m.ShippingSourceID
	}
	if existing == nil || upgradeQuery {
		request := dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: "project"}, OperationID: "work-browser-order-query", IfNoneMatch: true, Query: query}
		if upgradeQuery {
			request.IfNoneMatch = false
			request.IfMatch = existing.Revision
			request.OperationID = "work-browser-order-query-v2"
		}
		if e := request.Validate(); e != nil {
			t.Fatalf("browser query definition: %v", e)
		}
		_, err = shared.SaveSharedProjectQuery(actorContext, "alice", "space", request)
		if err != nil {
			t.Fatalf("browser fixture query save: %v", err)
		}
	}
	state, err := detective.State(actorContext, "alice", "space", "project", "")
	if err != nil {
		t.Fatalf("browser detective state: %v", err)
	}
	checkFound := false
	for _, check := range state.Checks {
		if check.ID == "shipping-request-received" {
			checkFound = true
		}
	}
	if !checkFound {
		one := apicontract.NewIntegerValue("1")
		check := detectivecore.Check{ID: "shipping-request-received", Title: "Shipping request received", Inputs: []detectivecore.Input{{Name: "order_id", Type: apicontract.ValueTypeInteger, Cardinality: "scalar", Required: true}}, Steps: []detectivecore.Step{{ID: "receipt", Kind: "query", QueryID: "shipping/order-receipt", Bindings: []detectivecore.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detectivecore.Validator{{ID: "one-receipt", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}}}}}
		if _, err = detective.Action(actorContext, "alice", facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: "space", OperationID: "work-browser-check", ActionRequest: detectivecore.ActionRequest{Type: "save-check", Project: "project", Check: &check}}); err != nil {
			t.Fatalf("browser check save: %v", err)
		}
	}
	routeOptions := RouteOptions{SessionContext: options, Detective: DetectiveRouteOptions{Service: detective}, Shipping: ShippingRouteOptions{Service: workWatchBrowserSource(t, actorContext, detective)}, SharedProjectQueries: SharedProjectQueryRouteOptions{Service: shared}, Environments: EnvironmentRouteOptions{Service: shared}}
	RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) {
		if strings.HasPrefix(path, "/v0/datatug/work/") {
			return
		}
		if strings.HasPrefix(path, "/v0/datatug/session-") || strings.HasPrefix(path, "/v0/datatug/detective/") || strings.HasPrefix(path, "/v0/datatug/shipping/") || strings.HasPrefix(path, "/v0/datatug/queries/") || strings.HasPrefix(path, "/v0/datatug/environments/") || strings.HasPrefix(path, "/v0/datatug/environment/") || path == "/v0/datatug/projects/query_activity_context" || path == "/v0/datatug/projects/capabilities" || path == "/v0/datatug/projects/project_summary" {
			// The production router uses :parameter segments; Go ServeMux uses
			// {parameter}. Preserve the actual request path for native handlers.
			segments := strings.Split(path, "/")
			for n, segment := range segments {
				if strings.HasPrefix(segment, ":") {
					segments[n] = "{" + strings.TrimPrefix(segment, ":") + "}"
				}
			}
			mux.HandleFunc(method+" "+strings.Join(segments, "/"), h)
		}
	}, fakeIDs{next: "unused"}, routeOptions)
	registerPostmortemBrowserServices(t, f, mux, detective)
	t.Logf("WORK_BROWSER_SOURCE_READY environment=%s identity=%s subject=%+v query=shipping/order-receipt", sourceScope.EnvironmentID, sourceScope.IdentityDomain, subject)
}

func TestWorkBrowserServicesActualShippingRoutes(t *testing.T) {
	workRequireEmulator(t, "FIREBASE_AUTH_EMULATOR_HOST")
	// Exercise the exact optional adapter used by the Watch runtime, rather
	// than testing only the unwrapped underlying production service.
	t.Setenv("DATATUG_WORK_WATCH_NATIVE_SQLITE", filepath.Join(t.TempDir(), "shipping.sqlite"))
	t.Setenv("DATATUG_WORK_WATCH_CONFIG", "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := newWorkFirestoreFixture(t, ctx, false)
	// Reproduce the prior browser scaffolding without discarding Work data.
	if _, e := f.client.Doc("users/alice").Set(ctx, map[string]any{"title": "Team Lead", "email": "alice@work.example.test", "emailIsVerified": true, "spaces": map[string]any{"space": map[string]any{"title": "Work team", "type": "team", "roles": []string{"owner"}}}, "spaceIDs": []string{"space"}}); e != nil {
		t.Fatal(e)
	}
	mux := http.NewServeMux()
	registerWorkBrowserServices(t, f, mux)
	f.installAttestationSeam()
	f.actor = "bob"
	for _, path := range []string{
		"/v0/datatug/shipping/revision?storage=firestore&spaceID=space&project=project&sourceId=shipping-working-copy",
		"/v0/datatug/shipping/context-scope?storage=firestore&spaceID=space&project=project&environment=uat",
		"/v0/datatug/detective/state?storage=firestore&spaceID=space&project=project",
		"/v0/datatug/queries/all_queries?storage=firestore&spaceID=space&project=project",
		"/v0/datatug/environments/state?storage=firestore&spaceID=space&project=project",
	} {
		response := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer verified-test-transport")
		mux.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body.String())
		}
	}
	retained := httptest.NewRecorder()
	mux.ServeHTTP(retained, httptest.NewRequest(http.MethodGet, "/v0/datatug/shipping/check-run?storage=firestore&spaceID=space&project=project&environment=uat&checkId=shipping-request-received&checkVersion=1&runId=missing-run", nil))
	if retained.Code != http.StatusConflict || !strings.Contains(retained.Body.String(), "execution_unavailable") {
		t.Fatalf("retained Shipping reader port hidden or invalid: %d %s", retained.Code, retained.Body.String())
	}
	// Business usage attribution is optional and this personal paid fixture has
	// no business ledger runtime. Keep the real unavailable contract visible;
	// do not substitute attribution or silently omit the production route.
	activity := httptest.NewRecorder()
	mux.ServeHTTP(activity, httptest.NewRequest(http.MethodGet, "/v0/datatug/projects/query_activity_context?storage=firestore&spaceID=space&project=project", nil))
	if activity.Code != http.StatusServiceUnavailable || !strings.Contains(activity.Body.String(), "activity_unavailable") || activity.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("optional native query activity contract: %d %s", activity.Code, activity.Body.String())
	}
	runBody, e := json.Marshal(facade4datatug.HostedQueryRunRequest{Storage: "firestore", SpaceID: "space", Project: "project", OperationID: "browser-actual-query", QueryID: "shipping/order-receipt", Environment: "uat", Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))}})
	if e != nil {
		t.Fatal(e)
	}
	runRequest := httptest.NewRequest(http.MethodPost, "/v0/datatug/queries/run_query", strings.NewReader(string(runBody)))
	runRequest.Header.Set("Content-Type", "application/json")
	runResponse := httptest.NewRecorder()
	mux.ServeHTTP(runResponse, runRequest)
	if runResponse.Code != http.StatusOK {
		t.Fatalf("actual Shipping query=%d %s", runResponse.Code, runResponse.Body.String())
	}
	var result facade4datatug.HostedQueryRunResponse
	if json.Unmarshal(runResponse.Body.Bytes(), &result) != nil || result.SourcePin == nil || result.Receipt == "" {
		t.Fatalf("missing real source execution provenance: %s", runResponse.Body.String())
	}
	if len(f.environments) != 1 || len(f.environments[0].Subjects) != 1 || f.environments[0].IdentityDomain == "configured-uat" {
		t.Fatal("source catalog is not derived from real publication")
	}
	command := workCreateCommand("native-source-incident", "incident")
	command.Draft.AssigneeIDs = []string{"alice", "bob"}
	command.Draft.PrimaryAssigneeID = "alice"
	command.ContextScope = &sessioncontext.Scope{EnvironmentID: f.environments[0].EnvironmentID, IdentityDomain: f.environments[0].IdentityDomain}
	f.actor = "alice"
	item := f.action(command, http.StatusOK)
	if item.Item.ContextSessionID == "" {
		t.Fatal("missing Work source context")
	}
	// Traverse Work -> private snapshot -> the actual native dynamic HTTP route.
	// A literal :id ServeMux registration would silently return plaintext 404.
	snapshot := f.context(item.Item.ID)
	value := apicontract.NewIntegerValue("11045")
	put := sessioncontext.Command{Action: "putEntry", OpID: "native-context", SessionID: snapshot.Session.ID, ExpectedVersion: snapshot.Session.Version, BagID: snapshot.Bags[0].ID, ExpectedBagVersion: snapshot.Bags[0].Version, EntryID: "native-order", RevisionID: "native-order-v1", Alias: "Order", Subject: &f.environments[0].Subjects[0].Subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}}
	item = f.action(m.WorkAction{Action: "context", OperationID: "native-context", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, ContextCommand: &put}, http.StatusOK)
	snapshot = f.context(item.Item.ID)
	executed := f.action(m.WorkAction{Action: "execution-snapshot", OperationID: "native-execution", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, SourceSessionVersion: snapshot.Session.Version, Selection: []sessioncontext.EntryRef{{EntryID: "native-order", RevisionID: "native-order-v1"}}}, http.StatusOK)
	const scope = "storage=firestore&spaceID=space&project=project"
	capResponse := httptest.NewRecorder()
	mux.ServeHTTP(capResponse, httptest.NewRequest(http.MethodGet, "/v0/datatug/session-context/capabilities?"+scope, nil))
	var caps SessionContextCapabilities
	if capResponse.Code != http.StatusOK || json.Unmarshal(capResponse.Body.Bytes(), &caps) != nil {
		t.Fatal("native capabilities unavailable", capResponse.Code, capResponse.Body.String())
	}
	path := "/v0/datatug/session-context/sessions/" + executed.ExecutionSessionID + "?" + scope + "&databaseId=" + caps.DatabaseID + "&projectId=" + caps.ProjectID
	read := httptest.NewRecorder()
	mux.ServeHTTP(read, httptest.NewRequest(http.MethodGet, path, nil))
	var private sessioncontext.Snapshot
	if read.Code != http.StatusOK || json.Unmarshal(read.Body.Bytes(), &private) != nil || private.Session.Owner != "alice" || len(private.Entries) != 1 {
		t.Fatalf("native private snapshot: %d %s", read.Code, read.Body.String())
	}
	f.actor = "bob"
	denied := httptest.NewRecorder()
	mux.ServeHTTP(denied, httptest.NewRequest(http.MethodGet, path, nil))
	if denied.Code != http.StatusForbidden {
		t.Fatalf("private snapshot leaked: %d %s", denied.Code, denied.Body.String())
	}
	// The evidence picker discovers copied execution contexts through LIST,
	// not direct GET. Exercise Bob's actual private index and exclude Work
	// sessions and Alice's private session from that ordinary-session catalog.
	current := f.detail(item.Item.ID)
	shared := f.context(item.Item.ID)
	bobExecution := f.action(m.WorkAction{Action: "execution-snapshot", OperationID: "bob-native-execution", ItemID: current.Item.ID, ExpectedVersion: current.Item.Version, SourceSessionVersion: shared.Session.Version, Selection: contextSelectionForBrowser(shared)}, http.StatusOK)
	listed := httptest.NewRecorder()
	mux.ServeHTTP(listed, httptest.NewRequest(http.MethodGet, "/v0/datatug/session-context/sessions?"+scope+"&databaseId="+caps.DatabaseID+"&projectId="+caps.ProjectID+"&limit=50", nil))
	var sessions sessioncontext.Page[sessioncontext.Session]
	if listed.Code != http.StatusOK || json.Unmarshal(listed.Body.Bytes(), &sessions) != nil {
		t.Fatalf("native private Session discovery failed: %d %s", listed.Code, listed.Body.String())
	}
	found := false
	for _, session := range sessions.Items {
		if session.Owner != "bob" || session.WorkItemID != "" || session.ID == executed.ExecutionSessionID || session.ID == item.Item.ContextSessionID {
			t.Fatal("ordinary Session list leaked another authority")
		}
		found = found || session.ID == bobExecution.ExecutionSessionID
	}
	if !found {
		t.Fatal("Bob's private execution copy is not discoverable by evidence picker")
	}
}

func contextSelectionForBrowser(snapshot sessioncontext.Snapshot) []sessioncontext.EntryRef {
	refs := make([]sessioncontext.EntryRef, 0, len(snapshot.Entries))
	for _, entry := range snapshot.Entries {
		refs = append(refs, sessioncontext.EntryRef{EntryID: entry.ID, RevisionID: entry.CurrentRevisionID})
	}
	return refs
}

// Thin adapters use the released native ownership verifiers and Paymentus store.
// The fixture seeds their actual documents; no runtime permission result is mocked.
type workPaidPorts struct{ db dal.DB }

func (p workPaidPorts) PersonalAccount(ctx context.Context, actor string) (facade4datatug.PersonalAccount, error) {
	user := dbo4userus.NewUserEntry(actor)
	if e := p.db.Get(ctx, user.Record); e != nil {
		return facade4datatug.PersonalAccount{}, e
	}
	for id, space := range user.Data.Spaces {
		if space != nil && coretypes.CanonicalSpaceType(space.Type) == coretypes.SpaceTypePersonal {
			return facade4datatug.PersonalAccount{ID: id}, nil
		}
	}
	return facade4datatug.PersonalAccount{}, facade4datatug.ErrSharedProjectUnauthorized
}
func (p workPaidPorts) ReadPersonalAccount(ctx context.Context, _ dal.ReadTransaction, actor string) (facade4datatug.PersonalAccount, error) {
	return p.PersonalAccount(ctx, actor)
}
func (p workPaidPorts) VerifyPersonalOwner(ctx context.Context, tx dal.ReadTransaction, actor, account string) error {
	return facade4spaceus.VerifyPersonalSpaceOwner(ctx, tx, actor, coretypes.SpaceID(account))
}
func (p workPaidPorts) ReadOwner(ctx context.Context, tx dal.ReadTransaction, mode, family, account string) (facade4datatug.PlanOwnerFence, error) {
	var sub m.ProSubscription
	err := tx.Get(ctx, record.NewRecordWithData(m.NewProSubscriptionKey(account, mode == "live"), &sub))
	if record.IsNotFound(err) {
		return facade4datatug.PlanOwnerFence{Mode: mode, Family: family, AccountID: account}, nil
	}
	if err != nil {
		return facade4datatug.PlanOwnerFence{}, err
	}
	return facade4datatug.PlanOwnerFence{Mode: mode, Family: family, AccountID: account, OwnerSubscriptionID: sub.SubscriptionID, OwnerGeneration: sub.Generation, SubscriptionRevision: sub.Revision}, nil
}

func workPaidAdmissionService(t *testing.T, db dal.DB, now time.Time) *facade4datatug.SharedProjectService {
	t.Helper()
	zero, five := int64(0), int64(5)
	free := m.PlanLimits{Contributors: 1, ProjectGuests: 2, ProtectedProjects: &zero, ProtectedProjectUsers: &zero, AIQuestions: 7, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"}
	pro := m.PlanLimits{Contributors: 1, ProjectGuests: 3, ProjectContributors: &five, ProtectedProjects: &five, ProtectedProjectUsers: &five, AIQuestions: 11, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"}
	config := facade4datatug.PlanConfig{FreeFirstMonthLimits: free, FreeLaterMonthLimits: free, ProLimits: pro, FreeModels: []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}}, ProModels: []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}}, DailyLimit: 17, UpgradeURL: "https://example.test/pro"}
	personal := dbo4spaceus.NewSpaceEntry("personal")
	personal.Data.Type, personal.Data.Status = coretypes.SpaceTypePersonal, dbmodels.StatusActive
	personal.Data.UserIDs = []string{"alice"}
	personal.Data.CreatedBy, personal.Data.UpdatedBy = "alice", "alice"
	personal.Data.CreatedAt, personal.Data.UpdatedAt, personal.Data.Version = now, now, 1
	records := []record.Record{personal.Record}
	for _, id := range []string{"alice", "bob", "viewer", "outsider"} {
		user := dbo4userus.NewUserEntry(id)
		user.Data.Type, user.Data.Status = briefs4contactus.ContactTypePerson, dbmodels.StatusActive
		user.Data.Names = &person.NameFields{FirstName: id, LastName: "Work fixture"}
		user.Data.Gender, user.Data.AgeGroup, user.Data.CountryID = "unknown", "unknown", with.UnknownCountryID
		user.Data.CreatedAt, user.Data.CreatedBy = now, id
		user.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "work-emulator", RemoteAddr: "127.0.0.1"}}
		if id != "outsider" {
			role := "member"
			if id == "alice" {
				role = const4contactus.SpaceMemberRoleOwner
			}
			team := dbo4spaceus.SpaceBrief{}
			team.Type, team.Title = coretypes.SpaceTypeTeam, "Work team"
			user.Data.SetSpaceBrief("space", &dbo4userus.UserSpaceBrief{SpaceBrief: team, UserContactID: id + "-contact", Roles: []string{role}})
		}
		if id == "alice" {
			user.Data.SetSpaceBrief(personal.ID, &dbo4userus.UserSpaceBrief{SpaceBrief: personal.Data.SpaceBrief, UserContactID: "alice-contact", Roles: []string{const4contactus.SpaceMemberRoleOwner}})
		}
		if e := user.Data.Validate(); e != nil {
			t.Fatal(e)
		}
		records = append(records, user.Record)
	}
	end := now.Add(24 * time.Hour)
	plan := m.PlanRecord{V: 1, Plan: "pro", Status: "active", Period: "month", PaidUntil: &end, Limits: &pro}
	application := m.PlanApplication{V: 1, Mode: "live", Family: "datatug", AccountID: "personal", OwnerSubscriptionID: "subscription", OwnerGeneration: 1, SubscriptionRevision: 1, EffectDigest: "emulator-accepted-effect", LimitsVersion: "limits-1", LastProSubscriptionID: "subscription", LastProOwnerGeneration: 1, LastProQuoteKey: "emulator-quote", LastProPlanID: "datatug-pro-monthly", LastProPaidServiceProofID: "emulator-paid-invoice", LastProProtectedProjects: 5, LastProProtectedProjectUsers: 5}
	sub := m.ProSubscription{V: 1, SpaceID: "personal", Live: true, SubscriptionID: "subscription", Generation: 1, Revision: 1}
	records = append(records, record.NewRecordWithData(m.NewCurrentPlanKey("personal"), &plan), record.NewRecordWithData(m.NewPlanApplicationKey("live", "datatug", "personal"), &application), record.NewRecordWithData(m.NewProSubscriptionKey("personal", true), &sub))
	// Seed only absent documents; restarting cannot revive revoked ownership or an
	// expired plan. Read all existence checks before the first Firestore write.
	err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		pending := []record.Record{}
		for _, desired := range records {
			probe := record.NewRecordWithData(desired.Key(), new(map[string]any))
			e := tx.Get(ctx, probe)
			if e != nil && !record.IsNotFound(e) {
				return e
			}
			if !probe.Exists() {
				pending = append(pending, desired)
			} else if desired.Key().Collection() == "users" {
				// Migrate only the exact legacy browser scaffolding written by
				// the earlier fixture. Never revive a real disabled/merged account
				// or overwrite any existing native account ownership metadata.
				legacy := *probe.Data().(*map[string]any)
				_, hasSpaces := legacy["spaces"]
				_, hasIDs := legacy["spaceIDs"]
				scaffold := hasSpaces && hasIDs
				for key := range legacy {
					switch key {
					case "spaces", "spaceIDs", "title", "email", "emailIsVerified":
					default:
						scaffold = false
					}
				}
				if email, ok := legacy["email"]; ok && email != desired.Key().ID.(string)+"@work.example.test" {
					scaffold = false
				}
				if scaffold {
					user := desired.Data().(*dbo4userus.UserDbo)
					body, e := json.Marshal(legacy)
					if e != nil {
						return e
					}
					if e = json.Unmarshal(body, user); e != nil {
						return e
					}
					if user.Email != "" && len(user.Emails) == 0 {
						props := &with.CommunicationChannelProps{IsPrimary: true, IsVerified: true}
						props.CreatedAt, props.CreatedBy = now, desired.Key().ID.(string)
						user.Emails = map[string]*with.CommunicationChannelProps{user.Email: props}
					}
					if team := user.Spaces["space"]; team != nil && team.UserContactID == "" {
						team.UserContactID = desired.Key().ID.(string) + "-contact"
					}
					if desired.Key().ID == "alice" {
						user.SetSpaceBrief(personal.ID, &dbo4userus.UserSpaceBrief{SpaceBrief: personal.Data.SpaceBrief, UserContactID: "alice-contact", Roles: []string{const4contactus.SpaceMemberRoleOwner}})
					}
					if e = user.Validate(); e != nil {
						return e
					}
					pending = append(pending, desired)
				}
			}
		}
		for _, r := range pending {
			if e := tx.Set(ctx, r); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ports := workPaidPorts{db: db}
	contacts := sessionContextAdmissionPorts{}
	options := facade4datatug.PaidSharedProjectOptions{Version: "integration-1", Mode: "live", Product: "datatug", Config: config, Directory: ports, Personal: ports, Owner: ports, ContactLinks: &facade4datatug.PaidProjectOwnerLinksOptions{Roles: facade4datatug.ProjectRoleCatalog{Version: "roles-1", Roles: []string{"owner", "contributor", "viewer"}, OwnerRole: "owner"}, Owner: contacts, Contacts: contacts}}
	service, err := facade4datatug.NewPaidSharedProjectService(db, fakeIDs{next: "unused"}, &sharedHTTPAuthority{issuedAt: now}, func() time.Time { return now }, options)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// Repair only discovery metadata for existing admitted emulator accounts. This
// does not grant project access: the production membership reader must admit each
// actor first. Native account ownership/status and all other user fields survive.
func repairWorkBrowserDiscovery(t *testing.T, f *workFirestoreFixture, shared *facade4datatug.SharedProjectService) {
	t.Helper()
	for _, id := range []string{"alice", "bob", "viewer"} {
		if _, err := shared.ReadSharedProjectSummary(f.ctx, id, "space", "project"); err != nil {
			t.Fatal(err)
		}
		ref := f.client.Doc("users/" + id)
		snap, err := ref.Get(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		user := dbo4userus.NewUserEntry(id)
		if err = snap.DataTo(user.Data); err != nil {
			t.Fatal(err)
		}
		if user.Data.Status != dbmodels.StatusActive || user.Data.MergedIntoUserID != "" {
			t.Fatal("discovery repair refuses inactive native account")
		}
		if user.Data.Spaces["space"] != nil {
			continue
		}
		role := "member"
		if id == "alice" {
			role = const4contactus.SpaceMemberRoleOwner
		}
		brief := dbo4spaceus.SpaceBrief{}
		brief.Type, brief.Title = coretypes.SpaceTypeTeam, "Work team"
		_, err = ref.Update(f.ctx, []firestore.Update{{Path: "spaces.space", Value: &dbo4userus.UserSpaceBrief{SpaceBrief: brief, UserContactID: id + "-contact", Roles: []string{role}}}, {Path: "spaceIDs", Value: firestore.ArrayUnion("space")}})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorkBrowserPersistentDiscoveryRepair(t *testing.T) {
	if os.Getenv("DATATUG_WORK_BROWSER_REPAIR_DISCOVERY") != "1" {
		t.Skip("explicit existing owned emulator fixture repair")
	}
	f := newWorkFirestoreFixture(t, context.Background(), true)
	repairWorkBrowserDiscovery(t, f, workPaidAdmissionService(t, f.mounted.DB(), f.now))
}
