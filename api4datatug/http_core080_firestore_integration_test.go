//go:build integration

package api4datatug_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2firestore"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore"
	"google.golang.org/api/option"
)

const core080CreatedAt = "2026-10-25T09:14:31.123456789+01:00"

func core080Firestore(t *testing.T) dal.DB {
	t.Helper()
	host, project := os.Getenv("FIRESTORE_EMULATOR_HOST"), os.Getenv("GCLOUD_PROJECT")
	name, _, err := net.SplitHostPort(host)
	if err != nil || name != "127.0.0.1" || !strings.HasPrefix(project, "demo-") {
		t.Fatal("owned loopback Firestore emulator and disposable demo project required; no ADC fallback")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := firestore.NewClient(ctx, fmt.Sprintf("%s-core080-%d", project, time.Now().UnixNano()), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return dalgo2firestore.NewDatabase("(default)", client)
}

type core080HTTP struct {
	t      *testing.T
	server *httptest.Server
	token  string
	calls  int
}

func newCore080HTTP(t *testing.T, handlers map[string]http.HandlerFunc) *core080HTTP {
	t.Helper()
	previous := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = previous })
	tokens := checkSummaryEmulatorAuth(t)
	mux := http.NewServeMux()
	for key, h := range handlers {
		parts := strings.Split(key, "/")
		for i, part := range parts {
			if strings.HasPrefix(part, ":") {
				parts[i] = "{" + strings.TrimPrefix(part, ":") + "}"
			}
		}
		mux.HandleFunc(strings.Join(parts, "/"), h)
	}
	// Owner is this test. httptest uses an owned random loopback port and cleanup
	// closes exactly this server; it never searches for or stops foreign listeners.
	t.Log("CORE080_LISTENER owner=" + t.Name() + " teardown=registered t.Cleanup(server.Close)")
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &core080HTTP{t: t, server: server, token: tokens["verified"]}
}
func (c *core080HTTP) call(method, path string, body any, want int, out any) {
	c.t.Helper()
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
	}
	request, err := http.NewRequest(method, c.server.URL+path, bytes.NewReader(raw))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Content-Type", "application/json")
	response, err := c.server.Client().Do(request)
	if err != nil {
		c.t.Fatal(err)
	}
	c.calls++
	data, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil || response.StatusCode != want {
		c.t.Fatalf("%s %s status=%d want=%d body=%s read=%v close=%v", method, path, response.StatusCode, want, data, readErr, closeErr)
	}
	if out != nil {
		if err = json.Unmarshal(data, out); err != nil {
			c.t.Fatal(err)
		}
	}
}
func core080Register(options api4datatug.RouteOptions) map[string]http.HandlerFunc {
	handlers := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, nil, options)
	return handlers
}
func core080Action(ref models4datatug.SharedProjectRef, op, kind string) facade4datatug.HostedDetectiveAction {
	return facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: op, ActionRequest: detective.ActionRequest{Type: kind, Project: ref.ProjectID}}
}
func core080Check(t *testing.T, db dal.DB, ref models4datatug.SharedProjectRef, id string) detective.Check {
	t.Helper()
	r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveChecksCollection, id)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	var check detective.Check
	if err := json.Unmarshal(doc.Payload, &check); err != nil {
		t.Fatal(err)
	}
	return check
}

func TestCore080FirestoreDatedNativeHTTPPinAndExecution(t *testing.T) {
	for _, summariesEnabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("summaries-enabled=%t", summariesEnabled), func(t *testing.T) {
			for _, tc := range []struct{ name, createdAt string }{{"dated", core080CreatedAt}, {"legacy-undated", ""}} {
				t.Run(tc.name, func(t *testing.T) { testCore080FirestoreNativeHTTPPinAndExecution(t, tc.createdAt, summariesEnabled) })
			}
		})
	}
}

func testCore080FirestoreNativeHTTPPinAndExecution(t *testing.T, createdAt string, summariesEnabled bool) {
	db := core080Firestore(t)
	_, ctx, project, service, ref, active := shippingNativeFixture(t, db)
	mount := shippingNativeMount{db}
	options, err := api4datatug.WithHostedSessionDetective(api4datatug.NewSessionContextRouteOptions(mount, project, api4datatug.GitHubProjectRouteOptions{}, nil), mount, service, active, true)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := newCore080HTTP(t, core080Register(api4datatug.RouteOptions{SessionContext: options, Detective: api4datatug.DetectiveRouteOptions{Service: service}, CheckSummaries: api4datatug.CheckSummaryRouteOptions{Enabled: summariesEnabled}}))
	// The root and both nested dependencies travel through the real save DTO,
	// native JSON document, typed catalog read, private pin and SQLite evaluator.
	for _, id := range []string{"validate-invoice", "validate-invoice-lines", "validate-crm-customer"} {
		check := core080Check(t, db, ref, id)
		check.CreatedAt = createdAt
		request := core080Action(ref, "date-"+id, "save-check")
		request.IfMatch, request.Check = check.Version, &check
		var saved facade4datatug.HostedDetectiveResponse
		httpClient.call("POST", "/v0/datatug/detective/action", request, 200, &saved)
		if saved.Check == nil || saved.Check.CreatedAt != createdAt || core080Check(t, db, ref, id).CreatedAt != createdAt {
			t.Fatal("createdAt lost at HTTP/storage round trip")
		}
		changed := check
		changed.CreatedAt = "2026-10-25T10:14:32Z"
		request.Check = &changed
		httpClient.call("POST", "/v0/datatug/detective/action", request, 409, nil)
		malformed := *saved.Check
		malformed.CreatedAt = "2026-13-40"
		request.OperationID = "invalid-date-" + id
		request.IfMatch, request.Check = saved.Check.Version, &malformed
		httpClient.call("POST", "/v0/datatug/detective/action", request, 400, nil)

	}
	selected := api4datatug.SessionContextProject{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	core, principal, caps, err := options.Resolve(ctx, projectActorTestID, selected)
	if err != nil || !caps.NativeDetective || caps.OperationScope == nil {
		t.Fatalf("capability unavailable %+v %v", caps, err)
	}
	source, subject, err := facade4datatug.EmbeddedDemoSessionScope(ref.SpaceID, ref.ProjectID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	selectors := url.Values{"storage": {"firestore"}, "spaceID": {ref.SpaceID}, "project": {ref.ProjectID}, "databaseId": {caps.OperationScope.DatabaseID}, "projectId": {caps.OperationScope.ProjectID}, "namespaceId": {caps.OperationScope.NamespaceID}}
	commandQuery, err := url.ParseQuery(selectors.Encode())
	if err != nil {
		t.Fatal(err)
	}
	commandQuery.Del("namespaceId")
	command := func(request sessioncontext.Command) sessioncontext.CommandResult {
		var result sessioncontext.CommandResult
		httpClient.call("POST", "/v0/datatug/session-context/commands?"+commandQuery.Encode(), request, 200, &result)
		return result
	}
	created := command(sessioncontext.Command{OpID: "dated-session", Action: "createSession", SessionID: "dated-session", BagID: "dated-bag", Title: "Dated Check session", DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Scope: &source})
	value := apicontract.NewIntegerValue("1")
	put := command(sessioncontext.Command{OpID: "dated-entry", Action: "putEntry", SessionID: "dated-session", BagID: "dated-bag", EntryID: "invoice", RevisionID: "invoice-r1", ExpectedVersion: created.Receipt.SessionVersion, ExpectedBagVersion: 1, Scope: &source, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}})
	snap, err := core.GetSnapshot(ctx, principal, "dated-session")
	if err != nil {
		t.Fatal(err)
	}
	request := facade4datatug.SessionDetectiveRequest{OpID: "dated-native", SessionID: snap.Session.ID, ExpectedVersion: put.Receipt.SessionVersion, ExpectedContextSetID: snap.ContextSet.ID, Scope: source, CheckID: "validate-invoice", Attachments: []sessioncontext.EntryRef{{EntryID: "invoice", RevisionID: "invoice-r1"}}, Bindings: []facade4datatug.SessionDetectiveBinding{{InputName: "invoice_id", EntryID: "invoice", RevisionID: "invoice-r1"}}}
	var accepted facade4datatug.SessionDetectiveStatus
	httpClient.call("POST", "/v0/datatug/session-context/detective?"+selectors.Encode(), request, 200, &accepted)
	if !accepted.Status.Done || !accepted.Status.Produced || accepted.Status.RunID == "" {
		t.Fatalf("native did not execute %+v", accepted)
	}
	verifiedToken := httpClient.token
	httpClient.token = "invalid-emulator-token"
	httpClient.call("GET", "/v0/datatug/detective/state?"+url.Values{"storage": {"firestore"}, "spaceID": {ref.SpaceID}, "project": {ref.ProjectID}}.Encode(), nil, 401, nil)
	httpClient.token = verifiedToken
	var state detective.State
	httpClient.call("GET", "/v0/datatug/detective/state?"+url.Values{"storage": {"firestore"}, "spaceID": {ref.SpaceID}, "project": {ref.ProjectID}}.Encode(), nil, 200, &state)
	var run *detective.CheckRun
	for i := range state.Runs {
		if state.Runs[i].CheckID == request.CheckID {
			run = &state.Runs[i]
		}
	}
	if run == nil || run.Definition.CreatedAt != createdAt || run.InputReference == nil {
		t.Fatalf("dated native result missing %+v", run)
	}
	r, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(ref.SpaceID, ref.ProjectID, projectActorTestID, "session-"+strings.TrimPrefix(run.InputReference.InputSnapshotID, "input-"))
	if err = db.Get(ctx, r); err != nil || !r.Exists() {
		t.Fatalf("native acceptance absent %v", err)
	}
	if acceptance.Root == nil {
		t.Fatal("retained native definition missing")
	}
	definition := acceptance.Root.Definition
	_, digest, err := sessioncontext.CanonicalDetectiveDefinition(ctx, definition)
	if err != nil || digest != run.InputReference.DefinitionDigest || definition.Check.CreatedAt != createdAt || len(definition.Dependencies) != 2 {
		t.Fatalf("canonical dated pin mismatch %v", err)
	}
	for _, dependency := range definition.Dependencies {
		if dependency.CreatedAt != createdAt {
			t.Fatal("nested createdAt lost")
		}
	}
	changed := definition
	changed.Check.CreatedAt = "2026-10-25T10:14:32Z"
	_, changedDigest, err := sessioncontext.CanonicalDetectiveDefinition(ctx, changed)
	if err != nil || changedDigest == digest {
		t.Fatal("date omitted from canonical digest")
	}
	// Exact retry resolves its immutable receipt; changed intent is rejected.
	var retry facade4datatug.SessionDetectiveStatus
	httpClient.call("POST", "/v0/datatug/session-context/detective?"+selectors.Encode(), request, 200, &retry)
	if retry.Status.RunID != accepted.Status.RunID {
		t.Fatal("native retry executed a new run")
	}
	var reopened facade4datatug.SessionDetectiveStatus
	httpClient.call("GET", "/v0/datatug/session-context/detective/operations/"+request.OpID+"?"+selectors.Encode(), nil, 200, &reopened)
	if reopened.Status.RunID != accepted.Status.RunID {
		t.Fatal("native reopen changed run")
	}
	httpClient.call("POST", "/v0/datatug/session-context/detective/reconcile?"+selectors.Encode(), map[string]string{"operationId": request.OpID}, 200, &reopened)
	request.CheckID = "validate-invoice-lines"
	httpClient.call("POST", "/v0/datatug/session-context/detective?"+selectors.Encode(), request, 409, nil)
	t.Logf("CORE080_NATIVE summariesEnabled=%t digest=%s authenticatedHTTP=%d rootDatePreserved=true dependencyDatesPreserved=true actualSQLite=true", summariesEnabled, digest, httpClient.calls)
}

func TestCore080FirestoreDatedCriterionHTTPClosure(t *testing.T) {
	for _, summariesEnabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("summaries-enabled=%t", summariesEnabled), func(t *testing.T) {
			testCore080FirestoreDatedCriterionHTTPClosure(t, summariesEnabled)
		})
	}
}

func testCore080FirestoreDatedCriterionHTTPClosure(t *testing.T, summariesEnabled bool) {
	db := core080Firestore(t)
	testShippingNativeContextSelectionWithRouteOptions(t, func(ctx context.Context, service *facade4datatug.DetectiveService, ref models4datatug.SharedProjectRef, evidence *models4datatug.ShippingEvidenceRequest, handlers map[string]http.HandlerFunc) {
		client := newCore080HTTP(t, handlers)
		// Reuse the installed Shipping component and its admitted query/executor.
		component, err := service.ReadShippingComponent(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, models4datatug.ShippingSourceID, "demo")
		if err != nil {
			t.Fatal(err)
		}
		client.call("POST", "/v0/datatug/shipping/component", models4datatug.ShippingComponentInstallRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "dated-component", ComponentID: component.Available.ComponentID, Version: component.Available.Version, ComponentDigest: component.Available.Digest}, 200, nil)

		one := apicontract.NewIntegerValue("1")
		child := detective.Check{ID: "dated-assignment-child", Title: "Assignment", CreatedAt: core080CreatedAt, Inputs: []detective.Input{{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "assignment", Kind: "query", QueryID: "shipping/assignment-outcome", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detective.Validator{{ID: "assigned", Kind: "row-count", Scope: "set", Severity: "error", Expected: &one}}}}}
		root := detective.Check{ID: "dated-assignment-root", Title: "Assignment closure", CreatedAt: core080CreatedAt, Inputs: child.Inputs, Steps: []detective.Step{{ID: "child", Kind: "check", CheckID: child.ID, Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}}
		for _, check := range []detective.Check{child, root} {
			request := core080Action(ref, "save-"+check.ID, "save-check")
			request.Check = &check
			client.call("POST", "/v0/datatug/detective/action", request, 200, nil)
		}
		current, err := service.ProjectIncident(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo", evidence.IncidentRef)
		if err != nil {
			t.Fatal(err)
		}
		seq := current.Incident.LastSeq
		draft := facade4datatug.HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: "dated-draft", Type: "criterion-draft", IncidentRef: evidence.IncidentRef, ExpectedSeq: &seq, Criterion: &facade4datatug.HostedCriterionDraft{Version: 1, CheckID: root.ID, MaxAgeSeconds: 3600}, Evidence: evidence}
		var drafted facade4datatug.HostedIncidentResponse
		client.call("POST", "/v0/datatug/detective/incident_action", draft, 200, &drafted)
		definitionDigest := drafted.Incident.ResolutionCriterion.DefinitionDigest
		final := facade4datatug.HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: "dated-final", Type: "criterion-finalize", IncidentRef: evidence.IncidentRef, ExpectedSeq: &drafted.Event.Seq, CriterionVersion: 1}
		var finalized facade4datatug.HostedIncidentResponse
		client.call("POST", "/v0/datatug/detective/incident_action", final, 200, &finalized)
		value := apicontract.NewIntegerValue("11045")
		runRequest := core080Action(ref, "dated-red", "run-check")
		runRequest.CheckID, runRequest.Environment, runRequest.Inputs, runRequest.Evidence = root.ID, "demo", map[string]detective.InputValue{"order_id": {Scalar: &value}}, evidence
		execute := func(outcome string) facade4datatug.HostedDetectiveResponse {
			var result facade4datatug.HostedDetectiveResponse
			client.call("POST", "/v0/datatug/detective/action", runRequest, 200, &result)
			if result.Run == nil || result.Run.Outcome != outcome || result.Run.Definition.CreatedAt != core080CreatedAt {
				t.Fatalf("dated actual run %+v", result.Run)
			}
			ar, a := models4datatug.NewDetectiveRunAcceptanceRecord(ref.SpaceID, ref.ProjectID, projectActorTestID, runRequest.OperationID)
			if err := db.Get(ctx, ar); err != nil {
				t.Fatal(err)
			}
			if a.Root == nil || a.Root.DefinitionDigest != definitionDigest || a.Root.Definition.Check.CreatedAt != core080CreatedAt || len(a.Root.Definition.Dependencies) != 1 || a.Root.Definition.Dependencies[0].CreatedAt != core080CreatedAt {
				t.Fatal("criterion/run dated closure diverged")
			}
			return result
		}
		red := execute("fail")
		// Date-only edits are still definition edits. A fresh run against a finalized
		// criterion cannot accept the substituted child even with unchanged version.
		child = core080Check(t, db, ref, child.ID)
		originalChild := child
		child.CreatedAt = "2026-10-25T10:14:32Z"
		cr, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveChecksCollection, child.ID)
		if err = db.Get(ctx, cr); err != nil {
			t.Fatal(err)
		}
		doc.Payload, err = json.Marshal(child)
		if err != nil {
			t.Fatal(err)
		}
		if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, cr) }); err != nil {
			t.Fatal(err)
		}
		runRequest.OperationID = "dated-altered-child"
		client.call("POST", "/v0/datatug/detective/action", runRequest, 409, nil)
		doc.Payload, err = json.Marshal(originalChild)
		if err != nil {
			t.Fatal(err)
		}
		if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, cr) }); err != nil {
			t.Fatal(err)
		}
		meta, _, err := service.ReadShippingRevision(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, models4datatug.ShippingSourceID, nil)
		if err != nil {
			t.Fatal(err)
		}
		correction := models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "dated-correct", Action: "correct", Expected: &meta.ShippingPointer}
		corrected, err := service.ShippingAction(ctx, projectActorTestID, correction)
		if err != nil {
			t.Fatal(err)
		}
		correction.OperationID, correction.Action, correction.OrderID, correction.Expected = "dated-replay", "replay", 11045, &corrected.Current
		recovered, err := service.ShippingAction(ctx, projectActorTestID, correction)
		if err != nil {
			t.Fatal(err)
		}
		runRequest.OperationID = "dated-green"
		green := execute("pass")
		if green.Run.Definition.CreatedAt != red.Run.Definition.CreatedAt || green.Run.Definition.Version != red.Run.Definition.Version {
			t.Fatal("definition changed across recovery")
		}
		runRef := incidents.CheckRunRef{StoreID: "firestore", ProjectID: ref.ProjectID, Environment: "demo", CheckID: root.ID, CheckVersion: uint64(green.Run.Definition.Version), RunID: green.Run.ID}
		receipt := recovered.Receipt
		recovery := incidents.SourceOperationRef{StoreID: "firestore", SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, ReceiptActorID: receipt.ActorID, OperationID: receipt.OperationID, RequestSHA256: receipt.RequestSHA256, Result: incidents.SourceOperationResult{Generation: receipt.Revision.Generation, Revision: receipt.Revision.Revision, SHA256: receipt.Revision.SHA256}}
		current, err = service.ProjectIncident(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo", evidence.IncidentRef)
		if err != nil {
			t.Fatal(err)
		}
		resolve := facade4datatug.HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: "dated-resolve", Type: "resolve", IncidentRef: evidence.IncidentRef, ExpectedSeq: &current.Incident.LastSeq, CriterionVersion: finalized.Incident.ResolutionCriterion.Version, Run: &runRef, Recovery: &recovery, HumanNote: "Corrected the route, replayed the request and verified the same dated Check."}
		// The actual signed Firestore representation must reject corrupt negative
		// authority before closure, while preserving the legitimate saved receipt.
		ar, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(ref.SpaceID, ref.ProjectID, projectActorTestID, runRequest.OperationID)
		if err = db.Get(ctx, ar); err != nil || !ar.Exists() {
			t.Fatalf("green acceptance missing: %v", err)
		}
		originalVersion := acceptance.Root.Criterion.Version
		acceptance.Root.Criterion.Version = -1
		if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, ar) }); err != nil {
			t.Fatal(err)
		}
		corruptResolve := resolve
		corruptResolve.OperationID = "dated-corrupt-criterion"
		client.call("POST", "/v0/datatug/detective/incident_action", corruptResolve, 409, nil)
		acceptance.Root.Criterion.Version = originalVersion
		if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, ar) }); err != nil {
			t.Fatal(err)
		}
		var resolved facade4datatug.HostedIncidentResponse
		client.call("POST", "/v0/datatug/detective/incident_action", resolve, 200, &resolved)
		if resolved.Incident.Status != incidents.StatusResolved || resolved.Incident.Resolution == nil {
			t.Fatal("dated closure did not resolve")
		}
		var replay facade4datatug.HostedIncidentResponse
		client.call("POST", "/v0/datatug/detective/incident_action", resolve, 200, &replay)
		if !replay.Replayed || replay.Event.ID != resolved.Event.ID {
			t.Fatal("closure retry changed event")
		}
		resolve.HumanNote += " changed"
		client.call("POST", "/v0/datatug/detective/incident_action", resolve, 409, nil)
		t.Logf("CORE080_CRITERION summariesEnabled=%t digest=%s authenticatedHTTP=%d sameDatedClosure=true actualSQLite=true", summariesEnabled, definitionDigest, client.calls)
	}, func(options *api4datatug.RouteOptions) {
		options.CheckSummaries.Enabled = summariesEnabled
	}, db)
}
