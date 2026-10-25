package api4datatug_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	detectivecore "github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/briefs4contactus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/strongo/strongoapp/person"
	"github.com/strongo/strongoapp/with"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type shippingNativeMount struct{ db dal.DB }

func (m shippingNativeMount) DB() dal.DB   { return m.db }
func (shippingNativeMount) ID() string     { return "shipping-native-context" }
func (shippingNativeMount) Engine() string { return "firestore" }

type shippingNativeFixtureAuthority struct{ at time.Time }

func (a shippingNativeFixtureAuthority) PrepareSharedProjectCreate(_ context.Context, b facade4datatug.SharedProjectCreateBinding) (facade4datatug.PreparedSharedProjectCreate, error) {
	return facade4datatug.PreparedSharedProjectCreate{Binding: b, IssuedAt: a.at, Validator: a}, nil
}
func (shippingNativeFixtureAuthority) ValidateSharedProjectCreateInTransaction(context.Context, dal.ReadwriteTransaction, facade4datatug.SharedProjectCreateBinding, time.Time) error {
	return nil
}
func (shippingNativeFixtureAuthority) NewID(context.Context) (string, error) {
	return "fixture-id", nil
}
func (shippingNativeFixtureAuthority) EnsurePersonalSpace(context.Context, string) (facade4datatug.PersonalAccount, error) {
	return facade4datatug.PersonalAccount{ID: projectSpaceTestID}, nil
}

func (shippingNativeFixtureAuthority) ReadProjectEnvironments(context.Context, dal.ReadTransaction, string, string) ([]facade4datatug.HostedProjectEnvironmentBinding, error) {
	return nil, nil
}

// This fixture explicitly seeds an existing private Demo and account/contact;
// it is host composition proof, not a recording installer or entitlement grant.
func shippingNativeOwners(t *testing.T, db dal.DB, clocks ...func() time.Time) (*facade4datatug.SharedProjectService, *facade4datatug.DetectiveService, func(context.Context, string) error) {
	t.Helper()
	authority := shippingNativeFixtureAuthority{at: time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)}
	now := func() time.Time { return authority.at }
	if len(clocks) > 0 {
		now = clocks[0]
		authority.at = now().UTC()
	}
	links := &facade4datatug.PaidProjectOwnerLinksOptions{Roles: facade4datatug.ProjectRoleCatalog{Version: "native-test-1", Roles: []string{"viewer", "contributor", "owner"}, OwnerRole: "owner"}, Owner: host4datatug.ProjectContacts(), Contacts: host4datatug.ProjectContacts()}
	project, err := facade4datatug.NewDetectiveSharedProjectService(db, authority, now, links)
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := facade4datatug.NewHostedEmbeddedDemoExecutor(now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	detective, err := facade4datatug.NewDetectiveService(project, &facade4datatug.HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigureDemo(authority, authority); err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigureBuiltinDemoAndPaidEnvironments(shippingNativeFixtureAuthority{}); err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigureShippingSQL(); err != nil {
		t.Fatal(err)
	}
	checker, err := host4datatug.NewActiveAccountChecker(db, func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: projectActorTestID}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return project, detective, checker
}

func TestShippingNativeOwnersOptionalClock(t *testing.T) {
	db, _ := projectContactFixture(t)
	shippingNativeOwners(t, db, func() time.Time { return time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC) })
}
func shippingNativeFixture(t *testing.T, databases ...dal.DB) (dal.DB, context.Context, *facade4datatug.SharedProjectService, *facade4datatug.DetectiveService, models4datatug.SharedProjectRef, func(context.Context, string) error) {
	t.Helper()
	db, ctx := projectContactFixture(t, databases...)
	seedProjectOwnerContact(t, db, dbmodels.StatusActive, projectActorTestID)
	project, detective, checker := shippingNativeOwners(t, db)
	ref, err := detective.CreateOrResumeDemo(ctx, projectActorTestID, facade4datatug.DetectiveDemoProjectRequest{OperationID: "native-fixture"})
	if err != nil {
		t.Fatal(err)
	}

	_, err = detective.ShippingAction(ctx, projectActorTestID, models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "initialize", Action: "initialize"})
	if err != nil {
		t.Fatal(err)
	}

	return db, ctx, project, detective, ref, checker
}
func TestShippingNativeContextActualHTTPAuthoringAndRestart(t *testing.T) {
	testShippingNativeContextActualHTTPAuthoringAndRestart(t)
}
func testShippingNativeContextActualHTTPAuthoringAndRestart(t *testing.T, databases ...dal.DB) {
	testShippingNativeContextSelection(t, nil, databases...)
}
func testShippingNativeContextSelection(t *testing.T, selectedEvidence func(context.Context, *facade4datatug.DetectiveService, models4datatug.SharedProjectRef, *models4datatug.ShippingEvidenceRequest, map[string]http.HandlerFunc), databases ...dal.DB) {
	testShippingNativeContextSelectionWithRouteOptions(t, selectedEvidence, nil, databases...)
}

// Configure the actual registrar while keeping existing fixture callers on defaults.
func testShippingNativeContextSelectionWithRouteOptions(t *testing.T, selectedEvidence func(context.Context, *facade4datatug.DetectiveService, models4datatug.SharedProjectRef, *models4datatug.ShippingEvidenceRequest, map[string]http.HandlerFunc), configure func(*api4datatug.RouteOptions), databases ...dal.DB) {
	db, ctx, project, detective, ref, checker := shippingNativeFixture(t, databases...)
	previous := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = previous })
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, required bool) (*sneatauth.Token, error) {
		if !required || r.Header.Get("Authorization") != "Bearer verified" {
			return nil, errors.New("signed out")
		}
		return &sneatauth.Token{UID: projectActorTestID}, nil
	}
	mount := shippingNativeMount{db}
	build := func() api4datatug.SessionContextRouteOptions {
		base := api4datatug.NewSessionContextRouteOptions(mount, project, api4datatug.GitHubProjectRouteOptions{}, nil)
		options, err := api4datatug.WithHostedShippingSessionContext(base, mount, detective, checker)
		if err != nil {
			t.Fatal(err)
		}
		if options.Native != nil {
			t.Fatal("shipping exposed unsupported native dispatch")
		}
		return options
	}

	// Preserve an existing ordinary/invoice session created by the old resolver.
	original := api4datatug.NewSessionContextRouteOptions(mount, project, api4datatug.GitHubProjectRouteOptions{}, nil)
	selectedLegacy := api4datatug.SessionContextProject{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	legacy, legacyPrincipal, legacyCaps, legacyErr := original.Resolve(ctx, projectActorTestID, selectedLegacy)
	if legacyErr != nil {
		t.Fatal(legacyErr)
	}
	legacyScope := sessioncontext.Scope{EnvironmentID: legacyCaps.Environments[0].EnvironmentID, IdentityDomain: legacyCaps.Environments[0].IdentityDomain}
	_, legacyErr = legacy.Execute(ctx, legacyPrincipal, sessioncontext.Command{Action: "createSession", OpID: "legacy-session", SessionID: "legacy-session", BagID: "legacy-bag", DatabaseID: legacyPrincipal.DatabaseID, ProjectID: legacyPrincipal.ProjectID, Scope: &legacyScope, Title: "Existing invoice session"})
	if legacyErr != nil {
		t.Fatal(legacyErr)
	}
	options := build()
	selected := api4datatug.SessionContextProject{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	_, _, before, err := options.Resolve(ctx, projectActorTestID, selected)
	if err != nil {
		t.Fatal(err)
	}

	adapted, adaptedPrincipal, _, adaptedErr := options.Resolve(ctx, projectActorTestID, selected)
	if adaptedErr != nil {
		t.Fatal(adaptedErr)
	}
	legacyRead, adaptedErr := adapted.GetSnapshot(ctx, adaptedPrincipal, "legacy-session")
	if adaptedErr != nil || legacyRead.Session.Title != "Existing invoice session" {
		t.Fatalf("stranded legacy session %+v %v", legacyRead, adaptedErr)
	}
	for _, env := range before.Environments {
		if env.Title == "Shipping orders" {
			t.Fatal("unpublished scope advertised")
		}
	}
	_, err = detective.PublishShippingSource(ctx, projectActorTestID, models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "enable", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	handlers := map[string]http.HandlerFunc{}
	register := func(options api4datatug.SessionContextRouteOptions) {
		routes := api4datatug.RouteOptions{NativeSemantic: api4datatug.NativeSemanticRouteOptions{Service: detective}, SessionContext: options, Detective: api4datatug.DetectiveRouteOptions{Service: detective}, Shipping: api4datatug.ShippingRouteOptions{Service: detective}}
		if configure != nil {
			configure(&routes)
		}
		api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, nil, routes)
	}
	register(options)
	query := url.Values{"storage": {"firestore"}, "spaceID": {ref.SpaceID}, "project": {ref.ProjectID}}
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		request := httptest.NewRequest(method, path+"?"+query.Encode(), strings.NewReader(string(raw)))
		request.Header.Set("Authorization", "Bearer verified")
		request.Header.Set("Content-Type", "application/json")
		if body != nil && request.ContentLength <= 0 {
			t.Fatal("positive real HTTP Content-Length required")
		}
		handler := handlers[method+" "+path]
		if handler == nil && method == "GET" && strings.HasPrefix(path, "/v0/datatug/session-context/sessions/") {
			handler = handlers["GET /v0/datatug/session-context/sessions/:id"]
		}
		if handler == nil {
			t.Fatal("missing registered route")
		}
		w := httptest.NewRecorder()
		handler(w, request)
		return w
	}
	capsResponse := call("GET", "/v0/datatug/session-context/capabilities", nil)
	if capsResponse.Code != 200 {
		t.Fatalf("capabilities %d %s", capsResponse.Code, capsResponse.Body)
	}
	var caps api4datatug.SessionContextCapabilities
	if err = json.Unmarshal(capsResponse.Body.Bytes(), &caps); err != nil {
		t.Fatal(err)
	}
	var shipping api4datatug.SessionContextEnvironment
	invoice := 0
	for _, env := range caps.Environments {
		if env.Title == "Shipping orders" {
			shipping = env
		} else {
			invoice++
		}
	}
	if invoice != len(before.Environments) || shipping.NativeDetective == nil || *shipping.NativeDetective || len(shipping.QuerySources) != 0 || len(shipping.Subjects) != 1 {
		t.Fatalf("combined capabilities %+v", caps)
	}
	scope := sessioncontext.Scope{EnvironmentID: shipping.EnvironmentID, IdentityDomain: shipping.IdentityDomain}
	query.Set("databaseId", caps.DatabaseID)
	query.Set("projectId", caps.ProjectID)
	execute := func(command sessioncontext.Command) sessioncontext.CommandResult {
		w := call("POST", "/v0/datatug/session-context/commands", command)
		if w.Code != 200 {
			t.Fatalf("command %s %d %s", command.Action, w.Code, w.Body)
		}
		var result sessioncontext.CommandResult
		if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	create := execute(sessioncontext.Command{Action: "createSession", OpID: "http-session", SessionID: "shipping-session", BagID: "shipping-bag", DatabaseID: caps.DatabaseID, ProjectID: caps.ProjectID, Scope: &scope, Title: "Private title"})
	value := apicontract.NewIntegerValue("11045")
	subject := shipping.Subjects[0].Subject
	put := execute(sessioncontext.Command{Action: "putEntry", OpID: "http-entry", SessionID: "shipping-session", BagID: "shipping-bag", EntryID: "order", RevisionID: "order-r1", ExpectedVersion: create.Receipt.SessionVersion, ExpectedBagVersion: 1, Scope: &scope, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}})
	service, principal, _, err := options.Resolve(ctx, projectActorTestID, selected)
	if err != nil || principal.Executor {
		t.Fatalf("authoring principal %+v %v", principal, err)
	}
	snap, err := service.GetSnapshot(ctx, principal, "shipping-session")
	if err != nil {
		t.Fatal(err)
	}
	enabled := true
	execute(sessioncontext.Command{Action: "applyContext", OpID: "http-apply", SessionID: "shipping-session", BagID: "shipping-bag", ExpectedVersion: put.Receipt.SessionVersion, ExpectedBagVersion: snap.Bags[0].Version, ExpectedContextSetID: snap.ContextSet.ID, Scope: &scope, Enabled: &enabled, Selection: []sessioncontext.EntryRef{{EntryID: "order", RevisionID: "order-r1"}}})

	// Explicit fixture definitions: only Request received is installed for this
	// host integration test. No hidden Case or recording bootstrap is performed.
	q := datatug.QueryDefWithFolderPath{FolderPath: "shipping"}
	q.CreatedAt = "2026-10-01T00:00:00Z"
	q.ID = "receipt"
	q.Title = "Receipt"
	q.Type = datatug.QueryTypeSQL
	q.ConnectionID = models4datatug.ShippingSourceID
	q.Text = "SELECT r.request_id AS row_key,w.generation AS source_generation,NULL AS evidence_ref FROM requests r JOIN receipts rc ON rc.request_id=r.request_id AND rc.message_id=r.message_id CROSS JOIN workspace_state w WHERE r.order_id=@order_id"
	q.Parameters = datatug.Parameters{{ID: "order_id", Type: "integer", IsRequired: true}}
	q.Recordsets = []datatug.RecordsetDefinition{{Type: "recordset", Columns: datatug.RecordsetColumnDefs{{Name: "row_key", Type: "string"}, {Name: "source_generation", Type: "string"}, {Name: "evidence_ref", Type: "string"}}}}
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, item := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, q.FolderPath, q.ID)
		*item = models4datatug.SharedProjectQuery{Version: 1, SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, FolderPath: q.FolderPath, QueryID: q.ID, Query: q, Revision: models4datatug.SharedProjectQueryRevision(q), UpdatedAt: time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)}
		if e := item.Validate(); e != nil {
			return e
		}
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	store, err := facade4datatug.NewHostedIncidentStore(project, "native-incidents")
	if err != nil {
		t.Fatal(err)
	}
	if err = detective.ConfigureIncidents(store, "native-incidents"); err != nil {
		t.Fatal(err)
	}
	incident, err := detective.IncidentAction(ctx, projectActorTestID, facade4datatug.HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: "create-incident", Type: "create", Title: "Shipping request", Context: map[string]detectivecore.InputValue{"order_id": {Scalar: &value}}})
	if err != nil {
		t.Fatal(err)
	}
	one := apicontract.NewIntegerValue("1")
	check := detectivecore.Check{ID: "request-received", Title: "Request received", Inputs: []detectivecore.Input{{Name: "order_id", Type: apicontract.ValueTypeInteger, Cardinality: "scalar", Required: true}}, Steps: []detectivecore.Step{{ID: "receipt", Kind: "query", QueryID: "shipping/receipt", Bindings: []detectivecore.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detectivecore.Validator{{ID: "received", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}}}}}
	_, err = detective.Action(ctx, projectActorTestID, facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "seed-baseline", ActionRequest: detectivecore.ActionRequest{Type: "save-check", Project: ref.ProjectID, Check: &check}})
	if err != nil {
		t.Fatal(err)
	}
	snap, err = service.GetSnapshot(ctx, principal, "shipping-session")
	if err != nil {
		t.Fatal(err)
	}
	evidence := &models4datatug.ShippingEvidenceRequest{Retention: "project-pinned", IncidentRef: incident.Incident.Ref.String(), Context: models4datatug.ShippingEvidenceContext{SessionID: snap.Session.ID, ExpectedSessionVersion: snap.Session.Version, ExpectedContextSetID: snap.ContextSet.ID, Scope: scope, Bindings: []models4datatug.ShippingEvidenceBinding{{InputName: "order_id", EntryID: "order", RevisionID: "order-r1"}}}}
	if selectedEvidence != nil {
		selectedEvidence(ctx, detective, ref, evidence, handlers)
		return
	}
	testNativeSemanticActualHTTP(t, ctx, detective, ref, evidence, handlers)
	testShippingComparisonActualHTTP(t, ctx, db, ref, evidence, handlers)
	action := facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "baseline", Evidence: evidence, ActionRequest: detectivecore.ActionRequest{Type: "run-check", Project: ref.ProjectID, CheckID: check.ID, Environment: "demo", Inputs: map[string]detectivecore.InputValue{"order_id": {Scalar: &value}}}}
	// Detective actions intentionally have no query selectors.
	actionBody, _ := json.Marshal(action)
	runRequest := httptest.NewRequest("POST", "/v0/datatug/detective/action", strings.NewReader(string(actionBody)))
	runRequest.Header.Set("Authorization", "Bearer verified")
	runRequest.Header.Set("Content-Type", "application/json")
	runResponse := httptest.NewRecorder()
	handlers["POST /v0/datatug/detective/action"](runResponse, runRequest)
	if runResponse.Code != 200 {
		t.Fatalf("actual baseline %d %s", runResponse.Code, runResponse.Body)
	}
	var run facade4datatug.HostedDetectiveResponse
	if err = json.Unmarshal(runResponse.Body.Bytes(), &run); err != nil || run.Run == nil || run.Run.Outcome != "pass" {
		t.Fatalf("baseline %+v %v", run, err)
	}
	runRef := incidents.CheckRunRef{StoreID: "firestore", ProjectID: ref.ProjectID, Environment: "demo", CheckID: run.Run.CheckID, CheckVersion: uint64(run.Run.Definition.Version), RunID: run.Run.ID}
	opened, err := detective.ReadShippingCheckRun(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo", runRef)
	if err != nil || opened.Run.Outcome != "pass" || opened.Manifest.Scope != scope {
		t.Fatalf("cold evidence %+v %v", opened, err)
	}
	events, err := detective.IncidentEvents(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo", incident.Incident.Ref.String(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	attached := false
	for _, event := range events.Events {
		for _, artifact := range event.Refs {
			if artifact.CheckRun != nil && *artifact.CheckRun == runRef {
				attached = true
			}
		}
	}
	if !attached {
		t.Fatal("actual CheckRun not atomically attached")
	}
	state, err := detective.State(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Cases) != 0 {
		t.Fatalf("hidden Case %+v %v", state.Cases, err)
	}
	// A reconstructed helper/second client reads the same actual native parent.
	if len(databases) > 1 {
		// Each client owns a coherent project/Detective/account-checker/mount
		// composition. Equal Firestore IDs alone do not authorize reader reuse.
		db = databases[1]
		project, detective, checker = shippingNativeOwners(t, db)
		reopenedStore, e := facade4datatug.NewHostedIncidentStore(project, "native-incidents")
		if e != nil {
			t.Fatal(e)
		}
		if e = detective.ConfigureIncidents(reopenedStore, "native-incidents"); e != nil {
			t.Fatal(e)
		}
		mount = shippingNativeMount{db}
	}
	options = build()
	register(options)
	second, p, _, err := options.Resolve(ctx, projectActorTestID, selected)
	if err != nil {
		t.Fatal(err)
	}
	snap, err = second.GetSnapshot(ctx, p, "shipping-session")
	if err != nil || len(snap.ContextSet.Slots) == 0 {
		t.Fatalf("cold native snapshot %+v %v", snap, err)
	}
	foreign := p
	foreign.Actor = "foreign"
	if _, err = second.GetSnapshot(ctx, foreign, "shipping-session"); err == nil {
		t.Fatal("foreign principal read private snapshot")
	}
	_, err = detective.PublishShippingSource(ctx, projectActorTestID, models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "disable", ExpectedRevision: 1, Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = second.GetSnapshot(ctx, p, "shipping-session"); err == nil {
		t.Fatal("disabled source exposed shipping context")
	}
	_, _, after, err := options.Resolve(ctx, projectActorTestID, selected)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Environments) != len(before.Environments) {
		t.Fatal("disabled shipping scope did not disappear independently")
	}

	for _, method := range []string{"GET", "POST"} {
		path := "/v0/datatug/session-context/sessions/shipping-session"
		var body any
		if method == "POST" {
			path = "/v0/datatug/session-context/commands"
			body = sessioncontext.Command{Action: "createSession", OpID: "revoked-context", SessionID: "revoked-session", BagID: "revoked-bag", DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, Scope: &scope}
		}
		denied := call(method, path, body)
		if denied.Code != 403 || strings.Contains(denied.Body.String(), "Private title") {
			t.Fatalf("publication revocation %d %s", denied.Code, denied.Body)
		}
	}
	legacyHTTP := call("GET", "/v0/datatug/session-context/sessions/legacy-session", nil)
	if legacyHTTP.Code != 200 {
		t.Fatalf("invoice stranded after shipping disable %d %s", legacyHTTP.Code, legacyHTTP.Body)
	}
	// Corrupt current publication is unavailable, never an absent healthy catalog.
	parent, _ := models4datatug.NewSharedProjectRecord(ref.SpaceID, ref.ProjectID)
	publicationRecord := record.NewRecordWithData(record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(parent.Key(), "shippingSources", models4datatug.ShippingSourceID), "shippingPublications", "demo"), new(models4datatug.ShippingPublication))
	if err = db.Get(ctx, publicationRecord); err != nil {
		t.Fatal(err)
	}
	publication := publicationRecord.Data().(*models4datatug.ShippingPublication)
	originalVersion := publication.Version
	publication.Version = 0
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, publicationRecord) }); err != nil {
		t.Fatal(err)
	}
	failedCatalog := call("GET", "/v0/datatug/session-context/capabilities", nil)
	if failedCatalog.Code != 503 || strings.Contains(failedCatalog.Body.String(), "Shipping orders") {
		t.Fatalf("catalog corruption %d %s", failedCatalog.Code, failedCatalog.Body)
	}
	publication.Version = originalVersion
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, publicationRecord) }); err != nil {
		t.Fatal(err)
	}
	// Fresh handler resolution maps current account denial to 403, while a
	// genuinely unavailable provider remains 503 with no protected response.
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		user := dbo4userus.NewUserEntry(projectActorTestID)
		if e := tx.Get(ctx, user.Record); e != nil {
			return e
		}
		user.Data.Status = dbmodels.StatusArchived
		return tx.Set(ctx, user.Record)
	}); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "POST"} {
		path := "/v0/datatug/session-context/capabilities"
		var body any
		if method == "POST" {
			path = "/v0/datatug/session-context/commands"
			body = sessioncontext.Command{Action: "createSession", OpID: "denied"}
		}
		denied := call(method, path, body)
		if denied.Code != 403 || strings.Contains(denied.Body.String(), "Private title") {
			t.Fatalf("account denial %d %s", denied.Code, denied.Body)
		}
	}
	checker = func(context.Context, string) error { return facade4datatug.ErrDetectiveUnavailable }
	options = build()
	register(options)
	failed := call("GET", "/v0/datatug/session-context/capabilities", nil)
	if failed.Code != 503 || strings.Contains(failed.Body.String(), "Shipping orders") {
		t.Fatalf("provider failure %d %s", failed.Code, failed.Body)
	}

}

const (
	projectContactTestID = "shared_contact"
	projectActorTestID   = "project_actor"
	projectSpaceTestID   = "project_space"
)

func seedProjectOwnerContact(t *testing.T, db dal.DB, status dbmodels.Status, userID string) {
	t.Helper()
	actor := dbo4userus.NewUserEntry(projectActorTestID)
	if err := db.Get(context.Background(), actor.Record); err != nil {
		t.Fatal(err)
	}
	brief := actor.Data.ContactBrief
	brief.UserID = userID
	brief.Roles = []string{const4contactus.SpaceMemberRoleMember, const4contactus.SpaceMemberRoleOwner}
	spaceContacts := dal4contactus.NewContactusSpaceEntry(coretypes.SpaceID(projectSpaceTestID))
	spaceContacts.Data.AddContact(projectContactTestID, &brief)
	contact := dal4contactus.NewContactEntry(coretypes.SpaceID(projectSpaceTestID), projectContactTestID)
	contact.Data.ContactBrief = brief
	contact.Data.Status = status
	contact.Data.RelatedIDs = []string{contract4linkage.NoRelatedID}
	contact.Data.CreatedAt = time.Now().UTC()
	contact.Data.CreatedBy = projectActorTestID
	if err := db.RunReadwriteTransaction(context.Background(), func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.InsertMulti(txCtx, []record.Record{spaceContacts.Record, contact.Record})
	}); err != nil {
		t.Fatal(err)
	}
}

func projectContactFixture(t *testing.T, databases ...dal.DB) (dal.DB, facade.ContextWithUser) {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	if len(databases) > 0 {
		db = databases[0]
	}
	now := time.Now().UTC()
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(projectSpaceTestID))
	space.Data.Type = coretypes.SpaceTypeGroup
	space.Data.Status = dbmodels.StatusActive
	space.Data.Title = "Project Space"
	space.Data.UserIDs = []string{projectActorTestID}
	space.Data.Version = 1
	space.Data.CreatedBy, space.Data.UpdatedBy = projectActorTestID, projectActorTestID
	space.Data.CreatedAt, space.Data.UpdatedAt = now, now
	user := dbo4userus.NewUserEntry(projectActorTestID)
	user.Data.Type = briefs4contactus.ContactTypePerson
	user.Data.Status = dbmodels.StatusActive
	user.Data.Names = &person.NameFields{FirstName: "Project", LastName: "Actor"}
	user.Data.Gender = "unknown"
	user.Data.AgeGroup = "unknown"
	user.Data.CountryID = with.UnknownCountryID
	user.Data.CreatedBy, user.Data.CreatedAt = projectActorTestID, now
	user.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "unit-test", RemoteAddr: "127.0.0.1"}}
	user.Data.SetSpaceBrief(space.ID, &dbo4userus.UserSpaceBrief{SpaceBrief: space.Data.SpaceBrief, UserContactID: projectContactTestID, Roles: []string{const4contactus.SpaceMemberRoleOwner}})
	if err := db.RunReadwriteTransaction(context.Background(), func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.InsertMulti(txCtx, []record.Record{space.Record, user.Record})
	}); err != nil {
		t.Fatal(err)
	}
	return db, facade.NewContextWithUserID(facade.WithSneatDB(context.Background(), db), projectActorTestID)
}

func TestShippingNativeHelperPreservesConfiguredInvoiceDispatch(t *testing.T) {
	testShippingNativeHelperPreservesConfiguredInvoiceDispatch(t)
}
func testShippingNativeHelperPreservesConfiguredInvoiceDispatch(t *testing.T, databases ...dal.DB) {
	db, ctx, project, detective, ref, checker := shippingNativeFixture(t, databases...)
	mount := shippingNativeMount{db}
	base := api4datatug.NewSessionContextRouteOptions(mount, project, api4datatug.GitHubProjectRouteOptions{}, nil)
	invoice, err := api4datatug.WithHostedSessionDetective(base, mount, detective, checker, true)
	if err != nil {
		t.Fatal(err)
	}
	options, err := api4datatug.WithHostedShippingSessionContext(invoice, mount, detective, checker)
	if err != nil || options.Native != invoice.Native {
		t.Fatalf("invoice port changed %v", err)
	}
	_, err = detective.PublishShippingSource(ctx, projectActorTestID, models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "publish", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	service, p, caps, err := options.Resolve(ctx, projectActorTestID, api4datatug.SessionContextProject{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID})
	if err != nil || !caps.NativeDetective || p.Executor {
		t.Fatalf("combined scope %+v %v", caps, err)
	}
	source, subject, err := facade4datatug.EmbeddedDemoSessionScope(ref.SpaceID, ref.ProjectID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	var shippingScope sessioncontext.Scope
	for _, env := range caps.Environments {
		if env.Title == "Shipping orders" {
			if env.NativeDetective == nil || *env.NativeDetective {
				t.Fatal("unsupported shipping dispatch advertised")
			}
			shippingScope = sessioncontext.Scope{EnvironmentID: env.EnvironmentID, IdentityDomain: env.IdentityDomain}
		}
	}
	create, err := service.Execute(ctx, p, sessioncontext.Command{Action: "createSession", OpID: "invoice-session", SessionID: "invoice-session", BagID: "invoice-bag", DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, Scope: &source, Title: "Existing invoice"})
	if err != nil {
		t.Fatal(err)
	}
	value := apicontract.NewIntegerValue("1")
	put, err := service.Execute(ctx, p, sessioncontext.Command{Action: "putEntry", OpID: "invoice-entry", SessionID: "invoice-session", BagID: "invoice-bag", EntryID: "invoice", RevisionID: "invoice-r1", ExpectedVersion: create.Receipt.SessionVersion, ExpectedBagVersion: 1, Scope: &source, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := service.GetSnapshot(ctx, p, "invoice-session")
	if err != nil {
		t.Fatal(err)
	}
	_, err = detective.Action(ctx, projectActorTestID, facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "invoice-case", ActionRequest: detectivecore.ActionRequest{Type: "create-case", Project: ref.ProjectID, Case: &detectivecore.Case{ID: "invoice-case", Title: "Invoice", Context: map[string]detectivecore.InputValue{"invoice_id": {Scalar: &value}}}}})
	if err != nil {
		t.Fatal(err)
	}
	request := facade4datatug.SessionDetectiveRequest{OpID: "invoice-native-run", SessionID: "invoice-session", ExpectedVersion: put.Receipt.SessionVersion, ExpectedContextSetID: snap.ContextSet.ID, Scope: source, CheckID: "validate-invoice", CaseID: "invoice-case", Attachments: []sessioncontext.EntryRef{{EntryID: "invoice", RevisionID: "invoice-r1"}}, Bindings: []facade4datatug.SessionDetectiveBinding{{InputName: "invoice_id", EntryID: "invoice", RevisionID: "invoice-r1"}}}
	status, err := options.Native.Dispatch(ctx, projectActorTestID, *caps.OperationScope, request)
	if err != nil || !status.Status.Done || !status.Status.Produced {
		t.Fatalf("existing invoice dispatch %+v %v", status, err)
	}
	request.OpID = "unsupported-shipping"
	request.Scope = shippingScope
	if _, err = options.Native.Dispatch(ctx, projectActorTestID, *caps.OperationScope, request); err == nil {
		t.Fatal("shipping dispatched through invoice bridge")
	}
}
