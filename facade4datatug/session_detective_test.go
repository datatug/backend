package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/facade"
)

type hostedSessionTestMount struct{ db dal.DB }

func (m hostedSessionTestMount) ID() string { return "datatug-sessions" }
func (m hostedSessionTestMount) DB() dal.DB { return m.db }

type countedSessionExecutor struct {
	delegate HostedDetectiveQueryExecutor
	mu       sync.Mutex
	calls    int
	before   func()
}

func (e *countedSessionExecutor) ExecuteSavedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	e.mu.Lock()
	e.calls++
	before := e.before
	e.mu.Unlock()
	if before != nil {
		before()
	}
	return e.delegate.ExecuteSavedQuery(ctx, request)
}
func (e *countedSessionExecutor) count() int { e.mu.Lock(); defer e.mu.Unlock(); return e.calls }

type hostedSessionFixture struct {
	ctx             context.Context
	db              dal.DB
	bridge          *HostedSessionDetectiveService
	detective       *DetectiveService
	core            *sessioncontext.Service
	principal       sessioncontext.Principal
	scope           SessionOperationScope
	request         SessionDetectiveRequest
	executor        *countedSessionExecutor
	active, content *bool
}

func newHostedSessionFixture(t *testing.T) hostedSessionFixture {
	t.Helper()
	db, native := demoActivationFixture(t, demoPersonalOwner{}, true)
	ctx := facade.NewContextWithUserID(context.Background(), "actor")
	ref, err := native.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "bridge-demo"})
	if err != nil {
		t.Fatal(err)
	}
	return finishHostedSessionFixture(t, db, native, ctx, ref)
}

func finishHostedSessionFixture(t *testing.T, db dal.DB, native *DetectiveService, ctx context.Context, ref models4datatug.SharedProjectRef) hostedSessionFixture {
	t.Helper()
	embedded, err := NewHostedEmbeddedDemoExecutor(native.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	executor := &countedSessionExecutor{delegate: &HostedDemoExecutor{Embedded: embedded}}
	native.execute = executor
	scope, err := SessionOperationScopeFor(hostedSessionTestMount{db}, "firestore", ref.ProjectID, ref.SpaceID, ref.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	active, content := new(bool), new(bool)
	*active = true
	*content = true
	source, subject, err := EmbeddedDemoSessionScope(ref.SpaceID, ref.ProjectID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := NewHostedSessionDetectiveService(HostedSessionDetectiveOptions{Mounted: hostedSessionTestMount{db}, Detective: native, Enabled: true, ActiveAccount: func(context.Context, string) error {
		if !*active {
			return ErrDetectiveUnauthorized
		}
		return nil
	}, AuthorizeContent: func(ctx context.Context, actor string, selected SessionOperationScope, contextScope *sessioncontext.Scope) error {
		if !*content || selected != scope || contextScope != nil && *contextScope != source {
			return sessioncontext.ErrForbidden
		}
		return native.project.AuthorizeSessionContextProject(ctx, actor, selected.SpaceID, selected.ProjectID)
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, core, _, p, err := bridge.owner(ctx, "actor", scope)
	if err != nil {
		t.Fatal(err)
	}
	create, err := core.Execute(ctx, p, sessioncontext.Command{OpID: "create-session", Action: "createSession", SessionID: "session", BagID: "bag", DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, Scope: &source, Title: "Native private session"})
	if err != nil {
		t.Fatal(err)
	}
	value := apicontract.NewIntegerValue("1")
	put, err := core.Execute(ctx, p, sessioncontext.Command{OpID: "put-invoice", Action: "putEntry", SessionID: "session", BagID: "bag", EntryID: "invoice", RevisionID: "revision", ExpectedVersion: create.Receipt.SessionVersion, ExpectedBagVersion: 1, Scope: &source, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}, Alias: "Embedded invoice"})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := core.GetSnapshot(ctx, p, "session")
	if err != nil {
		t.Fatal(err)
	}
	caseValue := detective.InputValue{Scalar: &value}
	_, err = native.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "create-case", ActionRequest: detective.ActionRequest{Type: "create-case", Project: ref.ProjectID, Case: &detective.Case{ID: "case", Title: "Native evidence", Context: map[string]detective.InputValue{"invoice_id": caseValue}}}})
	if err != nil {
		t.Fatal(err)
	}
	request := SessionDetectiveRequest{OpID: "native-operation", SessionID: "session", ExpectedVersion: put.Receipt.SessionVersion, ExpectedContextSetID: snapshot.ContextSet.ID, Scope: source, CheckID: "validate-invoice", CaseID: "case", Attachments: []sessioncontext.EntryRef{{EntryID: "invoice", RevisionID: "revision"}}, Bindings: []SessionDetectiveBinding{{InputName: "invoice_id", EntryID: "invoice", RevisionID: "revision"}}}
	return hostedSessionFixture{ctx, db, bridge, native, core, p, scope, request, executor, active, content}
}

func TestHostedSessionDetectiveExecutesPinnedEmbeddedInvoiceAndReplaysWithoutQueries(t *testing.T) {
	f := newHostedSessionFixture(t)
	status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Status.Done || !status.Status.Produced || status.Status.State != "completed" {
		t.Fatalf("status=%+v", status)
	}
	calls := f.executor.count()
	if calls == 0 {
		t.Fatal("native provider did not execute")
	}
	accepted, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true)
	if err != nil || accepted != status || f.executor.count() != calls {
		t.Fatalf("reconcile=%+v err=%v calls=%d", accepted, err, f.executor.count())
	}
	// Change a mutable Check after acceptance. Exact retry must resolve receipt
	// identity/digest before consulting or recapturing that definition.
	checkRecord, doc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveChecksCollection, f.request.CheckID)
	if err := f.db.Get(f.ctx, checkRecord); err != nil {
		t.Fatal(err)
	}
	var check detective.Check
	if err := json.Unmarshal(doc.Payload, &check); err != nil {
		t.Fatal(err)
	}
	check.Title = "Changed after acceptance"
	check.Version++
	doc.Payload, _ = json.Marshal(check)
	doc.Revision = check.Version
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, checkRecord) }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request); err != nil || f.executor.count() != calls {
		t.Fatalf("exact retry err=%v calls=%d", err, f.executor.count())
	}
	changed := f.request
	changed.CheckID = "validate-invoice-lines"
	if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, changed); !errors.Is(err, sessioncontext.ErrConflict) {
		t.Fatalf("changed retry=%v", err)
	}
	*f.content = false
	if safe, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, false); err != nil || !safe.Status.Done {
		t.Fatalf("safe revoked status=%+v err=%v", safe, err)
	}
	*f.active = false
	if _, err := f.bridge.Status(f.ctx, "actor", f.scope, "missing-operation", false); err == nil {
		t.Fatal("disabled account could probe missing metadata")
	}
}

func TestHostedSessionDetectiveStopDuringSourceKeepsProducedResultWithoutCaseLink(t *testing.T) {
	f := newHostedSessionFixture(t)
	var once sync.Once
	f.executor.before = func() {
		once.Do(func() {
			snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.core.Execute(f.ctx, f.principal, sessioncontext.Command{OpID: "stop-session", Action: "transitionSession", SessionID: "session", ExpectedVersion: snapshot.Session.Version, Transition: "stop"}); err != nil {
				t.Fatal(err)
			}
		})
	}
	status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Status.Produced || !status.Status.Done || status.Status.FenceReason != "canceled" {
		t.Fatalf("stopped status=%+v", status)
	}
	calls := f.executor.count()
	if _, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true); err != nil || f.executor.count() != calls {
		t.Fatalf("stop recovery err=%v calls=%d", err, f.executor.count())
	}
}

func TestHostedSessionDetectiveRejectsForeignNamespaceAndEqualValueWrongDomain(t *testing.T) {
	f := newHostedSessionFixture(t)
	wrong := f.scope
	wrong.Project = "other-source"
	if _, err := f.bridge.Dispatch(f.ctx, "actor", wrong, f.request); err == nil {
		t.Fatal("foreign source admitted")
	}
	request := f.request
	request.Scope.IdentityDomain = "chinook-domain"
	if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, request); err == nil {
		t.Fatal("Chinook numeric1 admitted as embedded invoice1")
	}
	if f.executor.count() != 0 {
		t.Fatal("invalid scope executed a source")
	}
}

func pinHostedOperationWithoutClaim(t *testing.T, f hostedSessionFixture) {
	t.Helper()
	repo, core, _, p, err := f.bridge.owner(f.ctx, "actor", f.scope)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := core.GetSnapshot(f.ctx, p, f.request.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	pin, currentCase, binding, err := f.detective.captureSessionPin(f.ctx, "actor", f.scope, f.request, snapshot, repo.NativeNamespace())
	if err != nil {
		t.Fatal(err)
	}
	digest, err := sessionClientDigest(f.scope, "actor", f.request)
	if err != nil {
		t.Fatal(err)
	}
	_, err = core.PinDetectiveInput(f.ctx, p, sessioncontext.PinDetectiveInputCommand{OpID: f.request.OpID, ClientRequestDigest: digest, SessionID: f.request.SessionID, InputSnapshotID: pin.Reference.InputSnapshotID, RunID: sessionRunID(f.scope, "actor", f.request.OpID), ExpectedVersion: f.request.ExpectedVersion, ExpectedContextSetID: f.request.ExpectedContextSetID, Scope: f.request.Scope, Attachments: f.request.Attachments, Pin: pin, Case: currentCase, NativeBinding: binding})
	if err != nil {
		t.Fatal(err)
	}
}

func TestHostedSessionDetectiveExplicitPostRecoversUnclaimedPinOnlyOnce(t *testing.T) {
	f := newHostedSessionFixture(t)
	pinHostedOperationWithoutClaim(t, f)
	for _, reconcile := range []bool{false, true} {
		status, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, reconcile)
		if err != nil || status.Status.State != "accepted" {
			t.Fatalf("unclaimed observation=%+v err=%v", status, err)
		}
	}
	if f.executor.count() != 0 {
		t.Fatal("status or reconcile dispatched")
	}
	status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
	if err != nil || !status.Status.Done {
		t.Fatalf("explicit recovery=%+v err=%v", status, err)
	}
	calls := f.executor.count()
	if calls == 0 {
		t.Fatal("first claim did not dispatch")
	}
	if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request); err != nil || f.executor.count() != calls {
		t.Fatalf("retry err=%v calls=%d", err, f.executor.count())
	}
}

func TestHostedSessionDetectiveClaimedAbsentNativeOperationNeverRedispatches(t *testing.T) {
	f := newHostedSessionFixture(t)
	pinHostedOperationWithoutClaim(t, f)
	owner, p, accepted, err := f.bridge.resolveOperation(f.ctx, "actor", f.scope, f.request.OpID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, first, err := owner.ClaimDispatchOnce(f.ctx, p, accepted.Identity); err != nil || !first {
		t.Fatalf("first claim=%v err=%v", first, err)
	}
	for i := 0; i < 2; i++ {
		status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
		if err != nil || status.Status.State != "dispatching" {
			t.Fatalf("claimed absent status=%+v err=%v", status, err)
		}
	}
	if f.executor.count() != 0 {
		t.Fatal("uncertain accepted native work was dispatched again")
	}
}

func TestHostedSessionDetectiveCaseVersionChangeAfterPinPreventsSource(t *testing.T) {
	f := newHostedSessionFixture(t)
	pinHostedOperationWithoutClaim(t, f)
	r, doc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveCasesCollection, "case")
	if err := f.db.Get(f.ctx, r); err != nil {
		t.Fatal(err)
	}
	var value detective.Case
	if err := json.Unmarshal(doc.Payload, &value); err != nil {
		t.Fatal(err)
	}
	value.Version++
	value.Title = "Changed and same context"
	doc.Revision = value.Version
	doc.Payload, _ = json.Marshal(value)
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("case changed acceptance=%v", err)
	}
	if f.executor.count() != 0 {
		t.Fatal("changed Case executed a source")
	}
}

func TestHostedSessionDetectiveProducedCheckpointAndHandoffRecoverWithoutQuery(t *testing.T) {
	for _, boundary := range []string{models4datatug.DetectiveCaseRunLinksCollection, sessionInputEvidenceCollection} {
		t.Run(boundary, func(t *testing.T) {
			f := newHostedSessionFixture(t)
			f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: boundary, write: true, err: errors.New("owned fixture failure")}
			_, _ = f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
			observed, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true)
			if err != nil || !observed.Status.Produced {
				t.Fatalf("produced status=%+v err=%v", observed, err)
			}
			calls := f.executor.count()
			if calls == 0 {
				t.Fatal("source did not execute")
			}
			f.detective.project.db = f.db
			recovered, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true)
			if err != nil || !recovered.Status.Done || recovered.Status.EvidenceState != "delivered" || f.executor.count() != calls {
				t.Fatalf("recovery=%+v err=%v calls=%d", recovered, err, f.executor.count())
			}
		})
	}
}

type sessionHandoffPauseDB struct {
	dal.DB
	before func()
}

func (db sessionHandoffPauseDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	db.before()
	return db.DB.RunReadwriteTransaction(ctx, worker, options...)
}

type sessionPaddedExecutor struct{ delegate HostedDetectiveQueryExecutor }

func (e sessionPaddedExecutor) ExecuteSavedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	result, err := e.delegate.ExecuteSavedQuery(ctx, request)
	if err != nil {
		return result, err
	}
	var value apicontract.Result
	if err = json.Unmarshal(result.ResultJSON, &value); err != nil {
		return result, err
	}
	value.Recordset.Columns = append(value.Recordset.Columns, apicontract.Column{Name: "budget-probe", Type: "string"})
	for i := range value.Recordset.Rows {
		value.Recordset.Rows[i] = append(value.Recordset.Rows[i], apicontract.NewStringValue(strings.Repeat("x", 100<<10)))
	}
	result.ResultJSON, err = json.Marshal(value)
	return result, err
}

func TestHostedSessionProducedCapacityFailureIsDurableWithoutReplay(t *testing.T) {
	f := newHostedSessionFixture(t)
	f.executor.delegate = sessionPaddedExecutor{delegate: f.executor.delegate}
	r, doc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveChecksCollection, f.request.CheckID)
	if err := f.db.Get(f.ctx, r); err != nil {
		t.Fatal(err)
	}
	var check detective.Check
	if err := json.Unmarshal(doc.Payload, &check); err != nil {
		t.Fatal(err)
	}
	check.Steps = nil
	for i := 0; i < 12; i++ {
		check.Steps = append(check.Steps, detective.Step{ID: fmt.Sprintf("budget-%d", i), Kind: "query", QueryID: "detective/invoice-detail", Bindings: []detective.Binding{{Input: "invoice_id", FromInput: "invoice_id"}}})
	}
	check.Version++
	doc.Payload, _ = json.Marshal(check)
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
	if err != nil || !status.Status.Produced || !status.Status.Done || status.Status.State != "failed" {
		t.Fatalf("capacity status=%+v err=%v", status, err)
	}
	calls := f.executor.count()
	if calls <= 1 || calls >= 12 {
		t.Fatalf("capacity did not bound source dispatch: %d", calls)
	}
	operation := sessionNativeOperationID(f.scope, "actor", f.request.OpID)
	acceptanceRecord, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(f.scope.SpaceID, f.scope.ProjectID, "actor", operation)
	if err := f.db.Get(f.ctx, acceptanceRecord); err != nil || len(acceptance.ProducedSnapshots) == 0 {
		t.Fatalf("prior known results lost: %v", err)
	}
	for i := 0; i < 2; i++ {
		again, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true)
		if err != nil || again != status || f.executor.count() != calls {
			t.Fatalf("capacity replay=%+v err=%v", again, err)
		}
	}
}

func TestHostedSessionProducedBudgetBoundaryStopsFurtherDispatch(t *testing.T) {
	budget := sessionProducedBudget{used: maxSessionProducedSnapshotBytes - 4098}
	queries := 0
	query := func(size int) bool {
		if budget.exhausted {
			return false
		}
		queries++
		return budget.reserve(size)
	}
	if query(2) || queries != 1 || !budget.exhausted {
		t.Fatal("over-budget result accepted")
	}
	if query(0) || queries != 1 {
		t.Fatal("source dispatched after checkpoint exhaustion")
	}
	exact := sessionProducedBudget{used: maxSessionProducedSnapshotBytes - 4098}
	if !exact.reserve(1) || exact.used != maxSessionProducedSnapshotBytes || exact.reserve(0) {
		t.Fatal("encoded budget boundary incorrect")
	}
	if err := validateSessionProducedBudget(detective.CheckRun{}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestHostedSessionDetectiveHandoffRechecksFenceAfterPinRead(t *testing.T) {
	for _, transition := range []string{"stop", "delete", "contentrevoked", "canceled"} {
		t.Run(transition, func(t *testing.T) {
			f := newHostedSessionFixture(t)
			f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: sessionInputEvidenceCollection, write: true, err: errors.New("pause handoff")}
			status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
			if err != nil || !status.Status.Done || status.Status.EvidenceState == "delivered" {
				t.Fatalf("pending=%+v err=%v", status, err)
			}
			owner, p, accepted, err := f.bridge.resolveOperation(f.ctx, "actor", f.scope, f.request.OpID)
			if err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			paused := false
			f.detective.project.db = sessionHandoffPauseDB{DB: f.db, before: func() {
				once.Do(func() {
					paused = true
					if transition == "contentrevoked" || transition == "canceled" {
						if err := owner.Fence(f.ctx, p, accepted.Identity, transition); err != nil {
							t.Fatal(err)
						}
						return
					}
					snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
					if err != nil {
						t.Fatal(err)
					}
					_, err = f.core.Execute(f.ctx, f.principal, sessioncontext.Command{OpID: "handoff-" + transition, Action: "transitionSession", SessionID: "session", ExpectedVersion: snapshot.Session.Version, Transition: transition})
					if err != nil {
						t.Fatal(err)
					}
					if transition == "delete" {
						f.detective.project.db = f.db
						_, err = f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, f.request.OpID, "handoff-delete", "", 1)
						if err != nil {
							t.Fatal(err)
						}
					}
				})
			}}
			calls := f.executor.count()
			// The callback runs after the authorized dispatch-pin read, immediately
			// before the native evidence transaction acquires its snapshot.
			_ = f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity)
			f.detective.project.db = f.db
			evidence, _ := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, sessionInputEvidenceCollection, "evidence-"+accepted.Identity.NativeOperationID[len("session-"):])
			if err := f.db.Get(f.ctx, evidence); err == nil || f.executor.count() != calls || !paused {
				t.Fatal("handoff recreated evidence after session fence or replayed a query")
			}
		})
	}
}

func TestHostedSessionDetectiveBindingsManualValuesAndCaseConflicts(t *testing.T) {
	for _, kind := range []string{"duplicate-binding", "binding-and-manual", "case-conflict"} {
		t.Run(kind, func(t *testing.T) {
			f := newHostedSessionFixture(t)
			request := f.request
			switch kind {
			case "duplicate-binding":
				request.Bindings = append(append([]SessionDetectiveBinding(nil), request.Bindings...), request.Bindings[0])
			case "binding-and-manual":
				value := apicontract.NewIntegerValue("1")
				request.Inputs = map[string]detective.InputValue{"invoice_id": {Scalar: &value}}
			case "case-conflict":
				value := apicontract.NewIntegerValue("2")
				request.Bindings = nil
				request.Inputs = map[string]detective.InputValue{"invoice_id": {Scalar: &value}}
			}
			if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, request); err == nil {
				t.Fatal("ambiguous/conflicting input accepted")
			}
			if f.executor.count() != 0 {
				t.Fatal("invalid input executed a source")
			}
		})
	}
}

func TestHostedSessionDetectiveBoundedRedactionKeepsMetadataAndCaseEvidence(t *testing.T) {
	f := newHostedSessionFixture(t)
	status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
	if err != nil || status.Status.EvidenceState != "delivered" {
		t.Fatalf("run=%+v err=%v", status, err)
	}
	snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.core.Execute(f.ctx, f.principal, sessioncontext.Command{OpID: "delete-native-session", Action: "transitionSession", SessionID: "session", ExpectedVersion: snapshot.Session.Version, Transition: "delete"}); err != nil {
		t.Fatal(err)
	}
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		cursor, err = f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, f.request.OpID, "delete-native-session", cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		if cursor == "" {
			break
		}
		if pages == 9 {
			t.Fatal("redaction did not finish bounded pages")
		}
	}
	safe, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true)
	if err != nil || !safe.Status.Produced || safe.Status.FenceReason != "deleted" {
		t.Fatalf("redacted metadata=%+v err=%v", safe, err)
	}
	if f.executor.count() != 3 {
		t.Fatalf("redaction executed sources: %d", f.executor.count())
	}
	operation := sessionNativeOperationID(f.scope, "actor", f.request.OpID)
	r, a := models4datatug.NewDetectiveRunAcceptanceRecord(f.scope.SpaceID, f.scope.ProjectID, "actor", operation)
	if err := f.db.Get(f.ctx, r); err != nil {
		t.Fatal(err)
	}
	if a.SessionPin != nil || !a.SessionPinRedacted {
		t.Fatal("native executable pin retained")
	}
	evidence, _ := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, sessionInputEvidenceCollection, "evidence-"+operation[len("session-"):])
	if err := f.db.Get(f.ctx, evidence); err != nil {
		t.Fatal("separately owned Case evidence removed")
	}
}
