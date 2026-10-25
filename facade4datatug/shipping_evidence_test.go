package facade4datatug

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func shippingSaveTestQuery(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, q datatug.QueryDefWithFolderPath) {
	t.Helper()
	err := s.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, item := models4datatug.NewSharedProjectQueryRecord(a.SpaceID, a.ProjectID, q.FolderPath, q.ID)
		q.CreatedAt = s.now().UTC().Format(time.RFC3339Nano)
		*item = models4datatug.SharedProjectQuery{Version: 1, SpaceID: a.SpaceID, ProjectID: a.ProjectID, FolderPath: q.FolderPath, QueryID: q.ID, Query: q, Revision: models4datatug.SharedProjectQueryRevision(q), UpdatedAt: s.now()}
		if item.Validate() != nil {
			t.Fatal("invalid query")
		}
		return tx.Set(ctx, r)
	})
	assetAssert.NoError(t, err)
}
func shippingEvidenceFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, HostedQueryRunRequest, *sessioncontext.Service, sessioncontext.Principal) {
	return shippingEvidenceFixtureWithCase(t, true)
}
func shippingEvidenceFixtureWithCase(t *testing.T, withCase bool) (*DetectiveService, models4datatug.ShippingAction, HostedQueryRunRequest, *sessioncontext.Service, sessioncontext.Principal) {
	t.Helper()
	s, a, _ := shippingPublishedFixture(t)
	return shippingEvidenceContextFor(t, s, a, withCase)
}
func shippingEvidenceContextFor(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, withCase bool) (*DetectiveService, models4datatug.ShippingAction, HostedQueryRunRequest, *sessioncontext.Service, sessioncontext.Principal) {
	return shippingEvidenceContextForEnvironment(t, s, a, withCase, "demo")
}
func shippingEvidenceContextForEnvironment(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, withCase bool, environment string) (*DetectiveService, models4datatug.ShippingAction, HostedQueryRunRequest, *sessioncontext.Service, sessioncontext.Principal) {
	t.Helper()
	ctx := context.Background()
	incidents, err := s.ProjectIncidents(ctx, "actor", a.SpaceID, a.ProjectID, environment)
	assetAssert.NoError(t, err)
	incident := incidents.Incidents[0].Ref.String()
	caseID := ""
	if withCase {
		started, err := s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: environment, OperationID: "shipping-start-case", Type: "start-case", IncidentRef: incident, Case: &detective.Case{ID: "shipping-case", Title: "Shipping analysis"}})
		assetAssert.NoError(t, err)
		if started.Case == nil {
			t.Fatal("missing real Case")
		}
		caseID = started.Case.ID
	}
	source, subject, err := s.ShippingContextScope(ctx, "actor", a.SpaceID, a.ProjectID, environment)
	assetAssert.NoError(t, err)
	mount := hostedSessionTestMount{s.project.db}
	scope, err := SessionOperationScopeFor(mount, "firestore", a.ProjectID, a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, err)
	host, err := NewHostedSessionDetectiveService(HostedSessionDetectiveOptions{Mounted: mount, Detective: s, Enabled: true, ActiveAccount: func(context.Context, string) error { return nil }, AuthorizeContent: func(ctx context.Context, actor string, selected SessionOperationScope, contextScope *sessioncontext.Scope) error {
		if selected != scope {
			return sessioncontext.ErrForbidden
		}
		if err := s.project.AuthorizeSessionContextProject(ctx, actor, selected.SpaceID, selected.ProjectID); err != nil {
			return err
		}
		if contextScope != nil {
			return s.AuthorizeShippingSessionScope(ctx, actor, selected.SpaceID, selected.ProjectID, *contextScope)
		}
		return nil
	}})
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.ConfigureShippingSessionContext(host))
	_, core, _, principal, err := host.owner(ctx, "actor", scope)
	assetAssert.NoError(t, err)
	create, err := core.Execute(ctx, principal, sessioncontext.Command{OpID: "shipping-create-session", Action: "createSession", SessionID: "shipping-session", BagID: "shipping-bag", DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Scope: &source, Title: "Private title must not be shared"})
	assetAssert.NoError(t, err)
	value := apicontract.NewIntegerValue("11045")
	put, err := core.Execute(ctx, principal, sessioncontext.Command{OpID: "shipping-put-order", Action: "putEntry", SessionID: "shipping-session", BagID: "shipping-bag", EntryID: "shipping-order", RevisionID: "shipping-order-r1", ExpectedVersion: create.Receipt.SessionVersion, ExpectedBagVersion: 1, Scope: &source, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}, Alias: "private alias"})
	assetAssert.NoError(t, err)
	snapshot, err := core.GetSnapshot(ctx, principal, "shipping-session")
	assetAssert.NoError(t, err)
	enabled := true
	_, err = core.Execute(ctx, principal, sessioncontext.Command{OpID: "shipping-apply", Action: "applyContext", SessionID: "shipping-session", BagID: "shipping-bag", ExpectedVersion: put.Receipt.SessionVersion, ExpectedBagVersion: snapshot.Bags[0].Version, ExpectedContextSetID: snapshot.ContextSet.ID, ExpectedSlotVersion: 0, Scope: &source, Enabled: &enabled, Selection: []sessioncontext.EntryRef{{EntryID: "shipping-order", RevisionID: "shipping-order-r1"}}})
	assetAssert.NoError(t, err)
	snapshot, err = core.GetSnapshot(ctx, principal, "shipping-session")
	assetAssert.NoError(t, err)
	evidence := &models4datatug.ShippingEvidenceRequest{Retention: "project-pinned", IncidentRef: incident, CaseID: caseID, Context: models4datatug.ShippingEvidenceContext{SessionID: snapshot.Session.ID, ExpectedSessionVersion: snapshot.Session.Version, ExpectedContextSetID: snapshot.ContextSet.ID, Scope: source, Bindings: []models4datatug.ShippingEvidenceBinding{{InputName: "order_id", EntryID: "shipping-order", RevisionID: "shipping-order-r1"}}}}
	q := shippingSQLDefinition("SELECT request_id AS row_key,order_id AS n,w.generation AS source_generation,NULL AS evidence_ref FROM requests CROSS JOIN workspace_state w WHERE order_id=@order_id")
	q.Recordsets[0].Columns = datatug.RecordsetColumnDefs{{Name: "row_key", Type: "string"}, {Name: "n", Type: "integer"}, {Name: "source_generation", Type: "string"}, {Name: "evidence_ref", Type: "string"}}
	shippingSaveTestQuery(t, s, a, q)
	request := HostedQueryRunRequest{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, OperationID: "shipping-pinned-run", QueryID: "shipping/receipt", Environment: environment, Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(value)}, Evidence: evidence}
	return s, a, request, core, principal
}
func TestShippingPinnedEvidenceActualContextRetentionAttachmentAndOldOpen(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixture(t)
	ctx := context.Background()
	authority, prepErr := s.prepareShippingContext(ctx, "actor", a.SpaceID, a.ProjectID, request.Evidence)
	assetAssert.NoError(t, prepErr)
	diagnostic := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, e := s.detectiveExecutionAccess(ctx, tx, "actor", a.SpaceID, a.ProjectID)
		if e != nil {
			return e
		}
		pin, e := s.shippingSourceInTx(ctx, tx, a.SpaceID, a.ProjectID, "demo", access, nil)
		if e != nil {
			return e
		}
		_, e = s.captureShippingManifest(ctx, tx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence, authority, pin, request.Inputs)
		return e
	})
	if diagnostic != nil {
		t.Fatalf("actual manifest admission: %v", diagnostic)
	}
	savedRecord, savedQuery := models4datatug.NewSharedProjectQueryRecord(a.SpaceID, a.ProjectID, "shipping", "receipt")
	assetAssert.NoError(t, s.project.db.Get(ctx, savedRecord))
	if e := admitShippingSQL(savedQuery.Query.QueryDef); e != nil {
		t.Fatalf("saved SQL admission: %v", e)
	}
	meta, blob, sqlErr := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, sqlErr)
	_, sqlErr = executeShippingSQL(ctx, blob, meta, savedQuery.Query, HostedSavedQueryExecution{QueryID: request.QueryID, Revision: savedQuery.Revision, Inputs: request.Inputs}, s.now())
	if sqlErr != nil {
		t.Fatalf("actual shipping execution: %v", sqlErr)
	}
	before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	if first.Result.RowEvidence == nil || first.Result.Execution == nil || first.AppliedManifestRef == "" {
		t.Fatal("missing retained provenance")
	}
	assetAssert.Equal(t, apicontract.ValueTypeNull, first.Result.Recordset.Rows[0][3].Type)
	after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, before.Incident.LastSeq+1, after.Incident.LastSeq)
	retry, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, retry)
	again, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, after.Incident.LastSeq, again.Incident.LastSeq)
	e := first.Result.RowEvidence
	selector := apicontract.RowEvidenceSelector{Execution: e.Execution, RecordsetFingerprint: e.RecordsetFingerprint, Scope: e.Scope, Source: e.Source, RowKeyColumn: e.RowKeyColumn, RowKey: e.Rows[0].RowKey, SlotColumn: "evidence_ref"}
	opened, err := s.OpenShippingEvidence(ctx, "actor", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector})
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first.Result, opened.Result)
	var acceptedDefinition datatug.QueryDefWithFolderPath
	assetAssert.NoError(t, strictAssetDecode(opened.SavedQuery, &acceptedDefinition))
	assetAssert.Equal(t, "receipt", acceptedDefinition.ID)
	assetAssert.Equal(t, first.AppliedManifestRef, opened.Manifest.Ref)
	assetAssert.Equal(t, "11045", opened.Manifest.Inputs["order_id"].Scalar.Str)
	// Authoritative query edits and a reset do not rewrite pinned rows or rerun SQL.
	q := shippingSQLDefinition("SELECT 999 AS n WHERE @order_id=11045")
	shippingSaveTestQuery(t, s, a, q)
	reset := a
	reset.Action = "reset"
	reset.OperationID = "reset-after-pinned"
	reset.Expected = &first.SourcePin.Revision.ShippingPointer
	_, err = s.ShippingAction(ctx, "actor", reset)
	assetAssert.NoError(t, err)
	s.now = func() time.Time { return time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC) }
	other, err := NewDetectiveService(s.project, nil)
	assetAssert.NoError(t, err)
	other.now = s.now
	assetAssert.NoError(t, other.ConfigureShippingSQL())
	assetAssert.NoError(t, other.ConfigureIncidents(s.incidentStore, s.incidentStoreID))
	// Reconstruct the actual host-owned session service for this fresh instance.
	opts := s.shippingSessions.options
	opts.Detective = other
	host, err := NewHostedSessionDetectiveService(opts)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, other.ConfigureShippingSessionContext(host))
	opened, err = other.OpenShippingEvidence(ctx, "actor", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector})
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first.Result, opened.Result)
	bad := selector
	bad.RecordsetFingerprint = "bad"
	_, err = other.OpenShippingEvidence(ctx, "actor", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: bad})
	assetAssert.Error(t, err)
	_, err = other.OpenShippingEvidence(ctx, "stranger", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector})
	assetAssert.Error(t, err)
	_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "revoke-pinned", ExpectedRevision: 1, Enabled: false})
	assetAssert.NoError(t, err)
	_, err = other.OpenShippingEvidence(ctx, "actor", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector})
	assetAssert.Error(t, err)
	// Stored permanent receipt still contains no protected result rows.
	r, receipt := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
	assetAssert.NoError(t, s.project.db.Get(ctx, r))
	var durable HostedQueryRunResponse
	assetAssert.NoError(t, json.Unmarshal(receipt.Response, &durable))
	assetAssert.Len(t, durable.Result.Recordset.Rows, 0)
}

func shippingSaveTestCheck(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, id, query string) detective.Check {
	t.Helper()
	one := apicontract.NewIntegerValue("1")
	check := detective.Check{ID: id, Title: "Request received", Inputs: []detective.Input{{Name: "order_id", Type: apicontract.ValueTypeInteger, Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "receipt", Kind: "query", QueryID: query, Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detective.Validator{{ID: "one-receipt", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}}}}}
	saved, err := s.Action(context.Background(), "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-" + id, ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &check}})
	assetAssert.NoError(t, err)
	if saved.Check == nil {
		t.Fatal("missing saved Check")
	}
	return *saved.Check
}
func TestShippingStandaloneReceiptCheckAttachesActualRunBeforeAnyCase(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	ctx := context.Background()
	q := shippingSQLDefinition("SELECT r.request_id AS row_key,w.generation AS source_generation,NULL AS evidence_ref FROM requests r JOIN receipts rc ON rc.request_id=r.request_id AND rc.message_id=r.message_id CROSS JOIN workspace_state w WHERE r.order_id=@order_id")
	q.Recordsets[0].Columns = datatug.RecordsetColumnDefs{{Name: "row_key", Type: "string"}, {Name: "source_generation", Type: "string"}, {Name: "evidence_ref", Type: "string"}}
	shippingSaveTestQuery(t, s, a, q)
	check := shippingSaveTestCheck(t, s, a, "shipping-request-received", "shipping/receipt")
	before, err := s.State(ctx, "actor", a.SpaceID, a.ProjectID, "")
	assetAssert.NoError(t, err)
	assetAssert.Len(t, before.Cases, 0)
	action := HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "baseline-request-received", Evidence: request.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: check.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: request.Inputs["order_id"].Scalar}}}}
	first, err := s.Action(ctx, "actor", action)
	assetAssert.NoError(t, err)
	if first.Run == nil {
		t.Fatal("missing actual Check run")
	}
	assetAssert.Equal(t, "pass", first.Run.Outcome)
	assetAssert.Equal(t, "completed", first.Run.ExecutionStatus)
	runRef, err := shippingCheckRunRef(a.ProjectID, *first.Run)
	assetAssert.NoError(t, err)
	opened, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", runRef)
	assetAssert.NoError(t, err)
	assertShippingJSONEqual(t, first.Run, opened.Run)
	assetAssert.Equal(t, "", opened.Manifest.CaseID)

	incident, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	history, err := s.IncidentEvents(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef, 0, 100)
	assetAssert.NoError(t, err)
	found := false
	for _, event := range history.Events {
		for _, ref := range event.Refs {
			if ref.CheckRun != nil && *ref.CheckRun == runRef {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("actual standalone CheckRunRef not attached to conversation event")
	}
	nodeRefs := map[string]bool{}
	for _, event := range history.Events {
		for _, ref := range event.Refs {
			if ref.Execution != nil {
				nodeRefs[ref.Execution.ExecutionID] = true
			}
		}
	}
	if len(opened.Results) == 0 {
		t.Fatal("cold-open lost actual node results")
	}
	for _, node := range opened.Results {
		if node.Result.Execution == nil || !nodeRefs[node.Result.Execution.ExecutionID] {
			t.Fatal("actual retained node ExecutionRef not attached")
		}
	}
	after, err := s.State(ctx, "actor", a.SpaceID, a.ProjectID, "")
	assetAssert.NoError(t, err)
	assetAssert.Len(t, after.Cases, 0)
	retry, err := s.Action(ctx, "actor", action)
	assetAssert.NoError(t, err)
	assertShippingJSONEqual(t, first, retry)
	again, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, incident.Incident.LastSeq, again.Incident.LastSeq)
	wrong := runRef
	wrong.CheckVersion++
	_, err = s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", wrong)
	assetAssert.Error(t, err)
	_, err = s.ReadShippingCheckRun(ctx, "stranger", a.SpaceID, a.ProjectID, "demo", runRef)
	assetAssert.Error(t, err)
	started, err := s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: "explicit-case-after-baseline", Type: "start-case", IncidentRef: request.Evidence.IncidentRef, Case: &detective.Case{ID: "explicit-shipping-case", Title: "Investigate assignment"}})
	assetAssert.NoError(t, err)
	if started.Case == nil {
		t.Fatal("explicit Case missing")
	}
	final, err := s.State(ctx, "actor", a.SpaceID, a.ProjectID, "")
	assetAssert.NoError(t, err)
	assetAssert.Len(t, final.Cases, 1)
}

func assertShippingJSONEqual(t *testing.T, a, b any) {
	t.Helper()
	left, err := json.Marshal(a)
	assetAssert.NoError(t, err)
	right, err := json.Marshal(b)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, string(left), string(right))
}

func TestShippingSameCheckActualCorrectionRemainsRedUntilReplay(t *testing.T) {
	s, a, queryRequest, core, principal := shippingEvidenceFixtureWithCase(t, true)
	ctx := context.Background()
	metadata, err := os.ReadFile("testdata/shipping-queries/assignment-outcome.query.json")
	assetAssert.NoError(t, err)
	sql, err := os.ReadFile("testdata/shipping-queries/assignment-outcome.query.sql")
	assetAssert.NoError(t, err)
	var q datatug.QueryDefWithFolderPath
	assetAssert.NoError(t, strictAssetDecode(metadata, &q))
	q.FolderPath = "shipping"
	q.Text = string(sql)
	shippingSaveTestQuery(t, s, a, q)
	check := shippingSaveTestCheck(t, s, a, "shipping-assignment-ready", "shipping/assignment-outcome")
	run := func(op, outcome string) ShippingCheckRunOpenResponse {
		response, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: op, Evidence: queryRequest.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: check.ID, CaseID: queryRequest.Evidence.CaseID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: queryRequest.Inputs["order_id"].Scalar}}}})
		assetAssert.NoError(t, err)
		if response.Run == nil {
			t.Fatal("missing actual run")
		}
		assetAssert.Equal(t, outcome, response.Run.Outcome)
		assetAssert.Equal(t, check.Version, response.Run.Definition.Version)
		ref, err := shippingCheckRunRef(a.ProjectID, *response.Run)
		assetAssert.NoError(t, err)
		opened, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
		assetAssert.NoError(t, err)
		return opened
	}
	red := run("assignment-before-correction", "fail")
	base, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	correction := a
	correction.Action = "correct"
	correction.OperationID = "assignment-correction"
	correction.Expected = &base.ShippingPointer
	corrected, err := s.ShippingAction(ctx, "actor", correction)
	assetAssert.NoError(t, err)
	stillRed := run("assignment-after-correction", "fail")
	assetAssert.Equal(t, red.SourcePin.Revision.Generation, stillRed.SourcePin.Revision.Generation)
	assetAssert.Equal(t, red.Manifest.Ref, stillRed.Manifest.Ref)
	assetAssert.NotEqual(t, red.Manifest.CaseVersion, stillRed.Manifest.CaseVersion)
	assetAssert.NotEqual(t, red.Manifest.AuditSHA256, stillRed.Manifest.AuditSHA256)
	assetAssert.NotEqual(t, red.SourcePin.Revision.Revision, stillRed.SourcePin.Revision.Revision)
	recovery := correction
	recovery.Action = "replay"
	recovery.OperationID = "assignment-recovery"
	recovery.OrderID = 11045
	recovery.Expected = &corrected.Current
	_, err = s.ShippingAction(ctx, "actor", recovery)
	assetAssert.NoError(t, err)
	green := run("assignment-after-replay", "pass")
	assetAssert.Equal(t, red.Run.Definition.Version, green.Run.Definition.Version)
	assetAssert.Equal(t, red.Manifest.Ref, green.Manifest.Ref)
	assetAssert.NotEqual(t, red.Manifest.AuditSHA256, green.Manifest.AuditSHA256)
	assetAssert.NotEqual(t, red.Run.ID, green.Run.ID)
	// The original held failure remains red after recovery; opening never reruns.
	ref, err := shippingCheckRunRef(a.ProjectID, red.Run)
	assetAssert.NoError(t, err)
	heldRed, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.NoError(t, err)
	assertShippingJSONEqual(t, red, heldRed)
	assetAssert.NotEmpty(t, heldRed.Results[0].SavedQuery)
	assetAssert.Equal(t, "actor", heldRed.Run.Actor)
	assetAssert.Equal(t, "11045", heldRed.Manifest.Inputs["order_id"].Scalar.Str)
	originalContext := queryRequest.Evidence
	queryRequest.Evidence = shippingFreshOrderContext(t, s, a, core, principal, "11062")
	queryRequest.Inputs = map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11062"))}
	freshRed := run("fresh-11062-assignment", "fail")
	assetAssert.NotEqual(t, originalContext.IncidentRef, freshRed.Manifest.IncidentRef)
	assetAssert.NotEqual(t, red.Manifest.Session.ID, freshRed.Manifest.Session.ID)
	assetAssert.NotEqual(t, red.Manifest.Bag.ID, freshRed.Manifest.Bag.ID)
	assetAssert.NotEqual(t, red.Manifest.Ref, freshRed.Manifest.Ref)
	assetAssert.Equal(t, "11062", freshRed.Manifest.Inputs["order_id"].Scalar.Str)
	assetAssert.Equal(t, "actor", freshRed.Manifest.ActorID)
	assetAssert.Equal(t, green.SourcePin, freshRed.SourcePin)
	assetAssert.Equal(t, check.Version, freshRed.Run.Definition.Version)
	current, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	recovery.OperationID = "replay-fresh-11062"
	recovery.OrderID = 11062
	recovery.Expected = &current.ShippingPointer
	_, err = s.ShippingAction(ctx, "actor", recovery)
	assetAssert.NoError(t, err)
	freshGreen := run("fresh-11062-after-replay", "pass")
	assetAssert.Equal(t, freshRed.Manifest.Ref, freshGreen.Manifest.Ref)
	assetAssert.Equal(t, check.Version, freshGreen.Run.Definition.Version)
	assetAssert.NotEqual(t, freshRed.Run.ID, freshGreen.Run.ID)
	again, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.NoError(t, err)
	assertShippingJSONEqual(t, red, again)

}

func shippingFreshOrderContext(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, core *sessioncontext.Service, principal sessioncontext.Principal, orderID string) *models4datatug.ShippingEvidenceRequest {
	t.Helper()
	ctx := context.Background()
	prefix := "fresh-" + orderID
	source, subject, err := s.ShippingContextScope(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.NoError(t, err)
	value := apicontract.NewIntegerValue(orderID)
	incident, err := s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, OperationID: prefix + "-incident", Type: "create", Environment: "demo", Title: "Fresh shipping request", Context: map[string]detective.InputValue{"order_id": {Scalar: &value}}})
	assetAssert.NoError(t, err)
	created, err := core.Execute(ctx, principal, sessioncontext.Command{OpID: prefix + "-session", Action: "createSession", SessionID: prefix + "-session", BagID: prefix + "-bag", DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Scope: &source})
	assetAssert.NoError(t, err)
	put, err := core.Execute(ctx, principal, sessioncontext.Command{OpID: prefix + "-put", Action: "putEntry", SessionID: prefix + "-session", BagID: prefix + "-bag", EntryID: prefix + "-order", RevisionID: prefix + "-revision", ExpectedVersion: created.Receipt.SessionVersion, ExpectedBagVersion: 1, Scope: &source, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}})
	assetAssert.NoError(t, err)
	snapshot, err := core.GetSnapshot(ctx, principal, prefix+"-session")
	assetAssert.NoError(t, err)
	enabled := true
	_, err = core.Execute(ctx, principal, sessioncontext.Command{OpID: prefix + "-apply", Action: "applyContext", SessionID: prefix + "-session", BagID: prefix + "-bag", ExpectedVersion: put.Receipt.SessionVersion, ExpectedBagVersion: snapshot.Bags[0].Version, ExpectedContextSetID: snapshot.ContextSet.ID, Scope: &source, Enabled: &enabled, Selection: []sessioncontext.EntryRef{{EntryID: prefix + "-order", RevisionID: prefix + "-revision"}}})
	assetAssert.NoError(t, err)
	snapshot, err = core.GetSnapshot(ctx, principal, prefix+"-session")
	assetAssert.NoError(t, err)
	return &models4datatug.ShippingEvidenceRequest{Retention: "project-pinned", IncidentRef: incident.Incident.Ref.String(), Context: models4datatug.ShippingEvidenceContext{SessionID: snapshot.Session.ID, ExpectedSessionVersion: snapshot.Session.Version, ExpectedContextSetID: snapshot.ContextSet.ID, Scope: source, Bindings: []models4datatug.ShippingEvidenceBinding{{InputName: "order_id", EntryID: prefix + "-order", RevisionID: prefix + "-revision"}}}}
}

func TestShippingPinnedContextRejectsMismatchedAuthorityBeforeAcceptance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*HostedQueryRunRequest)
	}{
		{"retention", func(r *HostedQueryRunRequest) { r.Evidence.Retention = "private" }},
		{"missing-incident", func(r *HostedQueryRunRequest) { r.Evidence.IncidentRef = "" }},
		{"malformed-incident", func(r *HostedQueryRunRequest) { r.Evidence.IncidentRef = "not/an/incident" }},
		{"wrong-incident", func(r *HostedQueryRunRequest) {
			ref, _ := incidents.ParseIncidentRef(r.Evidence.IncidentRef)
			ref.IncidentID = "INC-999"
			r.Evidence.IncidentRef = ref.String()
		}},
		{"missing-session", func(r *HostedQueryRunRequest) { r.Evidence.Context.SessionID = "missing" }},
		{"stale-session", func(r *HostedQueryRunRequest) { r.Evidence.Context.ExpectedSessionVersion++ }},
		{"stale-context", func(r *HostedQueryRunRequest) { r.Evidence.Context.ExpectedContextSetID = "other" }},
		{"wrong-domain", func(r *HostedQueryRunRequest) { r.Evidence.Context.Scope.IdentityDomain = "foreign" }},
		{"wrong-environment", func(r *HostedQueryRunRequest) { r.Evidence.Context.Scope.EnvironmentID = "foreign" }},
		{"no-binding", func(r *HostedQueryRunRequest) { r.Evidence.Context.Bindings = nil }},
		{"wrong-input", func(r *HostedQueryRunRequest) { r.Evidence.Context.Bindings[0].InputName = "secret" }},
		{"missing-entry", func(r *HostedQueryRunRequest) { r.Evidence.Context.Bindings[0].EntryID = "missing" }},
		{"missing-revision", func(r *HostedQueryRunRequest) { r.Evidence.Context.Bindings[0].RevisionID = "missing" }},
		{"wrong-order", func(r *HostedQueryRunRequest) {
			r.Inputs["order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11062"))
		}},
		{"unlinked-case", func(r *HostedQueryRunRequest) { r.Evidence.CaseID = "unlinked-case" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			before, err := s.ProjectIncident(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			original := request.Evidence.IncidentRef
			tc.mutate(&request)
			_, err = s.RunSavedQuery(context.Background(), "actor", request)
			assetAssert.Error(t, err)
			record, _ := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
			_ = s.project.db.Get(context.Background(), record)
			if record.Exists() {
				t.Fatal("invalid context created accepted execution")
			}
			after, err := s.ProjectIncident(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo", original)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
		})
	}
}

func TestShippingRetentionAndIncidentAttachmentRollbackTogether(t *testing.T) {
	for _, collection := range []string{models4datatug.DetectivePinnedQuerySnapshotsCollection, models4datatug.DetectiveIncidentEventsCollection, models4datatug.DetectiveIncidentRecordsCollection, models4datatug.DetectiveIncidentReceiptsCollection, "shippingEvidenceCapacity", models4datatug.DetectiveAuditCollection, models4datatug.DetectiveReceiptsCollection} {
		t.Run(collection, func(t *testing.T) {
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			ctx := context.Background()
			before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			base := s.project.db
			s.project.db = shippingFaultDB{DB: base, fail: collection}
			response, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.Error(t, err)
			if response.Result.Execution != nil || response.AttachedIncidentRef != "" {
				t.Fatal("failed atomic commit published evidence availability")
			}
			s.project.db = base
			after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
			snapshot, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, hostedQueryExecutionID("actor", request.OperationID))
			_ = base.Get(ctx, snapshot)
			if snapshot.Exists() {
				t.Fatal("failed attachment left independently available snapshot")
			}
			receipt, _ := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
			_ = base.Get(ctx, receipt)
			if receipt.Exists() {
				t.Fatal("failed attachment left success receipt")
			}
			// Interrupted ordinary execution never silently reruns. A new
			// authorized operation may execute after the transaction fault clears.
			accepted, _ := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
			_ = base.Get(ctx, accepted)
			at := s.now()
			s.now = func() time.Time { return at.Add(31 * time.Second) }
			if accepted.Exists() {
				_, err = s.RunSavedQuery(ctx, "actor", request)
				assetAssert.ErrorIs(t, err, ErrDetectiveInterrupted)
			}
			request.OperationID += "-after-fault"
			completed, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.NoError(t, err)
			assetAssert.NotEmpty(t, completed.AttachedIncidentRef)
			final, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before.Incident.LastSeq+1, final.Incident.LastSeq)
		})
	}
}

func TestShippingPinnedNodeCannotSubstituteSelectedOrder(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	ctx := context.Background()
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	held, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, request.Inputs["order_id"].Scalar, held.Inputs["order_id"].Scalar)
	other := apicontract.NewIntegerValue("11062")
	_, err = s.executeHostedQuery(ctx, HostedSavedQueryExecution{ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", QueryID: request.QueryID, QueryJSON: held.SavedQuery, Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(other)}, SourcePin: &held.SourcePin, shippingEvidence: request.Evidence, shippingManifest: &held.Manifest})
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
}

func TestShippingIncompleteCheckCannotPublishAttachment(t *testing.T) {
	for _, status := range []string{"pending", "partial", "error"} {
		t.Run(status, func(t *testing.T) {
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			ctx := context.Background()
			before, err := s.IncidentEvents(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef, 0, 100)
			assetAssert.NoError(t, err)
			run := detective.CheckRun{Kind: "check", ID: "incomplete", CheckID: "shipping-check", Environment: "demo", ExecutionStatus: status, Definition: detective.Check{ID: "shipping-check", Version: 1}}
			_, err = s.finalizeRun(ctx, "actor", HostedDetectiveAction{SpaceID: a.SpaceID, Evidence: request.Evidence, ActionRequest: detective.ActionRequest{Project: a.ProjectID, Environment: "demo"}}, "digest", 1, run, nil)
			assetAssert.ErrorIs(t, err, ErrDetectiveSnapshot)
			after, err := s.IncidentEvents(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef, 0, 100)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before, after)
		})
	}
}

func TestShippingActualCheckCannotAttachSubstitutedChildOrder(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	ctx := context.Background()
	child := shippingSaveTestCheck(t, s, a, "shipping-child-receipt", "shipping/receipt")
	q := shippingSQLDefinition("SELECT 11062 AS n WHERE @order_id=11045")
	q.ID = "substitution"
	shippingSaveTestQuery(t, s, a, q)
	root := detective.Check{ID: "shipping-root-substitution", Title: "Selected order audit", Inputs: child.Inputs, Steps: []detective.Step{{ID: "root-query", Kind: "query", QueryID: "shipping/substitution", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detective.Validator{{ID: "child-order", Kind: "check", Scope: "row", Severity: "error", CheckID: child.ID, Bindings: []detective.Binding{{Input: "order_id", FromColumn: "n"}}}}}}}
	saved, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-substitution-root", ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &root}})
	assetAssert.NoError(t, err)
	before, err := s.IncidentEvents(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef, 0, 100)
	assetAssert.NoError(t, err)
	_, err = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "run-substitution-root", Evidence: request.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: saved.Check.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: request.Inputs["order_id"].Scalar}}}})
	assetAssert.Error(t, err)
	after, err := s.IncidentEvents(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef, 0, 100)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, before, after)
	ref := apicontract.ExecutionRef{StoreID: "firestore", ProjectID: a.ProjectID, ExecutionID: detectiveRunID("actor", "run-substitution-root") + "-node-1"}
	_, err = s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.Error(t, err)
	receipt, _ := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", "run-substitution-root")
	_ = s.project.db.Get(ctx, receipt)
	if receipt.Exists() {
		t.Fatal("partial Check published a success receipt")
	}
}
