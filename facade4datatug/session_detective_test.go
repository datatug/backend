package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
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

// Seed a state retained before lifecycle admission existed. Current HTTP/native
// command repositories deliberately cannot create these unreviewed transitions.
func seedLegacySessionTransition(t *testing.T, f hostedSessionFixture, command sessioncontext.Command) error {
	t.Helper()
	return seedLegacySessionCommand(t, f.ctx, f.bridge, f.principal, f.scope, command)
}
func seedLegacySessionCommand(t *testing.T, ctx context.Context, bridge *HostedSessionDetectiveService, principal sessioncontext.Principal, scope SessionOperationScope, command sessioncontext.Command) error {
	t.Helper()
	repo, err := SessionNativeRepository(bridge.options.Mounted, scope)
	if err != nil {
		return err
	}
	legacy, err := sessioncontext.NewNativePinService(repo, func(ctx context.Context, access sessioncontext.Access) error {
		return bridge.options.AuthorizeContent(ctx, access.Principal.Actor, scope, access.Scope)
	})
	if err != nil {
		return err
	}
	_, err = legacy.Execute(ctx, principal, command)
	return err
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
	digest := sessionClientDigest(f.scope, "actor", f.request)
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
					command := sessioncontext.Command{OpID: "handoff-" + transition, Action: "transitionSession", SessionID: "session", ExpectedVersion: snapshot.Session.Version, Transition: transition}
					if transition == "delete" {
						// Retained pre-lifecycle deletion may still fence an accepted
						// handoff. New unreviewed deletion is refused by the host.
						err = seedLegacySessionTransition(t, f, command)
					} else {
						_, err = f.core.Execute(f.ctx, f.principal, command)
					}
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
	command := sessioncontext.Command{OpID: "delete-native-session", Action: "transitionSession", SessionID: "session", ExpectedVersion: snapshot.Session.Version, Transition: "delete"}
	if _, err := f.core.Execute(f.ctx, f.principal, command); !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatalf("unreviewed session deletion accepted: %v", err)
	}
	if current, err := f.core.GetSnapshot(f.ctx, f.principal, "session"); err != nil || current.Session.Version != snapshot.Session.Version || current.Session.State != snapshot.Session.State {
		t.Fatalf("refused deletion changed session: %+v %v", current.Session, err)
	}
	// Exercise compatibility with already-retained deleted/redacted sessions.
	// This test-only primitive is not a production deletion path.
	if err := seedLegacySessionTransition(t, f, command); err != nil {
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

func TestSessionNativeAcceptanceRejectsImmutableAuthorityTampering(t *testing.T) {
	f := newHostedSessionFixture(t)
	pinHostedOperationWithoutClaim(t, f)
	repo, _, owner, p, err := f.bridge.owner(f.ctx, "actor", f.scope)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := owner.ResolveOperation(f.ctx, p, f.request.OpID)
	if err != nil {
		t.Fatal(err)
	}
	fence, pin, first, err := owner.ClaimDispatchOnce(f.ctx, p, accepted.Identity)
	if err != nil || !first {
		t.Fatalf("claim %v %v", first, err)
	}
	e := &sessionNativeExecution{repo: repo, owner: owner, principal: p, fence: fence, pin: pin}
	base := models4datatug.DetectiveRunAcceptance{SessionFence: &fence, SessionPin: &pin, RequestDigest: fence.Identity.Digest, ActorID: "actor", SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID, OperationID: fence.Identity.NativeOperationID}
	if err := e.matchesAcceptance(&base); err != nil {
		t.Fatal(err)
	}
	if err := e.validateAction("actor", e.action()); err != nil {
		t.Fatal(err)
	}
	if err := e.validateAction("foreign", e.action()); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatal("foreign actor accepted")
	}
	for _, field := range []string{"missing-fence", "missing-pin", "fence", "reference", "dispatch", "inputs", "definition", "actor"} {
		t.Run(field, func(t *testing.T) {
			raw, err := json.Marshal(base)
			if err != nil {
				t.Fatal(err)
			}
			var changed models4datatug.DetectiveRunAcceptance
			if err := json.Unmarshal(raw, &changed); err != nil {
				t.Fatal(err)
			}
			switch field {
			case "missing-fence":
				changed.SessionFence = nil
			case "missing-pin":
				changed.SessionPin = nil
			case "fence":
				changed.SessionFence.Generation++
			case "reference":
				changed.SessionPin.Reference.InputSnapshotID = "foreign"
			case "dispatch":
				changed.SessionPin.Dispatch.NativeOperationID = "foreign"
			case "inputs":
				changed.SessionPin.EffectiveInputs = map[string]detective.InputValue{}
			case "definition":
				changed.SessionPin.Definition.Check.Title = "changed"
			case "actor":
				changed.ActorID = "foreign"
			}
			if err := e.matchesAcceptance(&changed); !errors.Is(err, ErrDetectiveConflict) {
				t.Fatalf("tampered %s accepted: %v", field, err)
			}
		})
	}
	reader := sessionPinnedCatalogReader{definition: pin.Definition}
	reader.definition.PublishedValidators = []detective.PublishedValidator{{ID: "sealed-validator"}}
	reader.definition.QueryValidators = []detective.QueryValidators{{QueryID: "sealed-query"}}
	if _, err := reader.GetPublishedValidator(f.ctx, "sealed-validator"); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.GetPublishedValidator(f.ctx, "foreign"); !errors.Is(err, detective.ErrNotFound) {
		t.Fatal("missing validator accepted")
	}
	if _, found, err := reader.GetQueryValidators(f.ctx, "sealed-query"); err != nil || !found {
		t.Fatal("sealed query validator unavailable")
	}
	if _, found, err := reader.GetQueryValidators(f.ctx, "foreign"); err != nil || found {
		t.Fatal("foreign query validator accepted")
	}
	if _, err := reader.GetCheck(f.ctx, "foreign"); !errors.Is(err, detective.ErrNotFound) {
		t.Fatal("foreign Check accepted")
	}
	if found, err := reader.QueryExists(f.ctx, "foreign"); err != nil || found {
		t.Fatal("foreign query accepted")
	}
	if f.executor.count() != 0 {
		t.Fatal("authority tests executed source")
	}
}

func TestSessionBagInputsRejectsUnselectedAndCorruptReferences(t *testing.T) {
	f := newHostedSessionFixture(t)
	snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
	if err != nil {
		t.Fatal(err)
	}
	_, subject, err := EmbeddedDemoSessionScope(f.scope.SpaceID, f.scope.ProjectID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	schema := []detective.Input{{Name: "invoice_id", Type: "integer", Cardinality: "scalar"}}
	for _, kind := range []string{"stale", "capacity", "manual-unknown", "unselected", "missing-revision", "missing-bag", "bad-value", "bad-scalar", "wrong-input"} {
		t.Run(kind, func(t *testing.T) {
			raw, marshalErr := json.Marshal(snapshot)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			var changed sessioncontext.Snapshot
			if err := json.Unmarshal(raw, &changed); err != nil {
				t.Fatal(err)
			}
			r := f.request
			r.Bindings = append([]SessionDetectiveBinding(nil), r.Bindings...)
			switch kind {
			case "stale":
				r.ExpectedVersion++
			case "capacity":
				r.Attachments = make([]sessioncontext.EntryRef, 401)
			case "manual-unknown":
				r.Bindings = nil
				v := apicontract.NewIntegerValue("1")
				r.Inputs = map[string]detective.InputValue{"foreign": {Scalar: &v}}
			case "unselected":
				r.Attachments = nil
			case "missing-revision":
				changed.Revisions = nil
			case "missing-bag":
				changed.Bags = nil
			case "bad-value":
				changed.Revisions[0].Value = sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "foreign"}
			case "bad-scalar":
				changed.Revisions[0].Value.Scalar = &apicontract.TypedValue{Type: "unsupported"}
			case "wrong-input":
				r.Bindings[0].InputName = "foreign"
			}
			if _, _, err := sessionBagInputs(changed, r, schema, subject); err == nil {
				t.Fatalf("%s accepted", kind)
			}
		})
	}
}

func TestSessionNativeMissingAuthorityAndForeignNamespacesFailClosed(t *testing.T) {
	f := newHostedSessionFixture(t)
	if _, err := NewHostedSessionDetectiveService(HostedSessionDetectiveOptions{}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal(err)
	}
	var absent *HostedSessionDetectiveService
	if err := absent.RequireActiveAccount(f.ctx, "actor"); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal(err)
	}
	if err := f.bridge.RequireActiveAccount(f.ctx, ""); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatal(err)
	}
	for _, kind := range []string{"storage", "database", "namespace"} {
		scope := f.scope
		switch kind {
		case "storage":
			scope.Storage = "foreign"
		case "database":
			scope.DatabaseID = "foreign"
		case "namespace":
			scope.NamespaceID = "foreign"
		}
		if _, err := SessionNativeRepository(hostedSessionTestMount{f.db}, scope); err == nil {
			t.Fatal("foreign namespace accepted")
		}
		if _, err := SessionOperationScopeFor(hostedSessionTestMount{f.db}, scope.Storage, "source", "bad/id", "project"); err == nil {
			t.Fatal("invalid parent accepted")
		}
	}
	if _, err := SessionNativeRepository(nil, f.scope); err == nil {
		t.Fatal("missing mount accepted")
	}
	*f.active = false
	if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request); err == nil {
		t.Fatal("inactive actor dispatched")
	}
	*f.active = true
	f.bridge.options.Enabled = false
	if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal(err)
	}
	refs := []sessioncontext.EntryRef{{EntryID: "z", RevisionID: "a"}, {EntryID: "a", RevisionID: "z"}, {EntryID: "a", RevisionID: "a"}}
	sortSessionAttachments(refs)
	if refs[0].RevisionID != "a" || refs[1].EntryID != "a" || refs[2].EntryID != "z" {
		t.Fatal("canonical refs not ordered")
	}

}

func TestSessionBagAppliedSetBindingRetainsExactVersion(t *testing.T) {
	f := newHostedSessionFixture(t)
	snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
	if err != nil {
		t.Fatal(err)
	}
	_, subject, err := EmbeddedDemoSessionScope(f.scope.SpaceID, f.scope.ProjectID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Revisions[0].Value = sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "set", Values: []apicontract.TypedValue{apicontract.NewIntegerValue("1"), apicontract.NewIntegerValue("2")}}
	snapshot.ContextSet.Enabled = true
	snapshot.ContextSet.Slots = []sessioncontext.AppliedSlot{{BagID: snapshot.Bags[0].ID, BagVersion: 9, Scope: f.request.Scope, Entries: f.request.Attachments}}
	r := f.request
	r.Attachments = nil
	values, bindings, err := sessionBagInputs(snapshot, r, []detective.Input{{Name: "invoice_id"}}, subject)
	if err != nil || values["invoice_id"].Set == nil || bindings["invoice_id"].Entries[0].BagVersion != 9 {
		t.Fatalf("applied binding %+v %+v %v", values, bindings, err)
	}
	snapshot.Revisions[0].Value.Values = []apicontract.TypedValue{{Type: "foreign"}}
	if _, _, err := sessionBagInputs(snapshot, r, []detective.Input{{Name: "invoice_id"}}, subject); err == nil {
		t.Fatal("invalid typed set accepted")
	}
}

func TestSessionNativeRecoveryRejectsCorruptProducedAndReceiptState(t *testing.T) {
	for _, kind := range []string{"missing", "read-acceptance", "fence", "produced-missing", "run-actor", "receipt-missing", "receipt-corrupt", "resume-owner", "resume-pin", "resume-produced-read", "resume-node-read", "resume-node-actor"} {
		t.Run(kind, func(t *testing.T) {
			f := newHostedSessionFixture(t)
			if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request); err != nil {
				t.Fatal(err)
			}
			_, _, accepted, err := f.bridge.resolveOperation(f.ctx, "actor", f.scope, f.request.OpID)
			if err != nil {
				t.Fatal(err)
			}
			id := accepted.Identity
			r, a := models4datatug.NewDetectiveRunAcceptanceRecord(f.scope.SpaceID, f.scope.ProjectID, "actor", id.NativeOperationID)
			if err := f.db.Get(f.ctx, r); err != nil {
				t.Fatal(err)
			}
			calls := f.executor.count()
			switch kind {
			case "missing":
				id.NativeOperationID = "missing"
			case "read-acceptance":
				f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: models4datatug.DetectiveRunAcceptancesCollection, err: errors.New("read unavailable")}
			case "fence":
				a.SessionFence = nil
			case "produced-missing":
				a.ProducedRun = "missing"
			case "run-actor":
				doc, err := readRecoveryDocumentForTest(f, models4datatug.DetectiveProducedRunsCollection, a.ProducedRun)
				if err != nil {
					t.Fatal(err)
				}
				var run detective.CheckRun
				if err := json.Unmarshal(doc.Payload, &run); err != nil {
					t.Fatal(err)
				}
				run.Actor = "foreign"
				raw, err := json.Marshal(run)
				if err != nil {
					t.Fatal(err)
				}
				doc.Payload = raw
				runRecord, _ := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveProducedRunsCollection, a.ProducedRun)
				runRecord = record.NewRecordWithData(runRecord.Key(), doc)
				if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, runRecord) }); err != nil {
					t.Fatal(err)
				}
			case "receipt-missing":
				f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: models4datatug.DetectiveReceiptsCollection, err: errors.New("receipt unavailable")}
			case "receipt-corrupt":
				a.RunID = "foreign"
			case "resume-owner":
				*f.active = false
			case "resume-pin":
				a.Completed = false
				a.SessionPin = nil
			case "resume-produced-read":
				a.Completed = false
				f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: models4datatug.DetectiveProducedRunsCollection, err: errors.New("produced unavailable")}
			case "resume-node-read":
				a.Completed = false
				f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: models4datatug.DetectiveQuerySnapshotsCollection, err: errors.New("node unavailable")}
			case "resume-node-actor":
				a.Completed = false
				a.ProducedSnapshots = []string{"missing"}
			}
			if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(kind, "resume") {
				if err := f.bridge.resumeSessionFinalization(f.ctx, "actor", f.scope, id); err == nil {
					t.Fatal("corrupt recovery accepted")
				}
			} else if _, err := f.detective.lookupSessionNative(f.ctx, id); err == nil {
				t.Fatal("corrupt observation accepted")
			}
			if f.executor.count() != calls {
				t.Fatal("recovery queried source")
			}
		})
	}
}

func readRecoveryDocumentForTest(f hostedSessionFixture, collection, id string) (*models4datatug.DetectiveDocument, error) {
	r, doc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, collection, id)
	return doc, f.db.Get(f.ctx, r)
}

func TestSessionNativeMetadataAndScrubRejectUnboundRequests(t *testing.T) {
	f := newHostedSessionFixture(t)
	pinHostedOperationWithoutClaim(t, f)
	_, _, accepted, err := f.bridge.resolveOperation(f.ctx, "actor", f.scope, f.request.OpID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, "missing", "delete", "", 1); err == nil {
		t.Fatal("missing acceptance scrubbed")
	}
	if _, err := f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, f.request.OpID, "", "", 1); err == nil {
		t.Fatal("missing delete operation accepted")
	}
	foreign := f.scope
	foreign.Project = "foreign-source"
	if _, _, _, err := f.bridge.resolveOperation(f.ctx, "actor", foreign, f.request.OpID); !errors.Is(err, sessioncontext.ErrConflict) {
		t.Fatalf("foreign source: %v", err)
	}
	if _, err := f.bridge.RedactAcceptedPins(f.ctx, "actor", foreign, f.request.OpID, "delete", "", 1); !errors.Is(err, sessioncontext.ErrConflict) {
		t.Fatalf("foreign scrub: %v", err)
	}
	bad := f.scope
	bad.NamespaceID = "foreign"
	if _, err := f.bridge.RedactAcceptedPins(f.ctx, "actor", bad, f.request.OpID, "delete", "", 1); err == nil {
		t.Fatal("foreign namespace scrubbed")
	}
	*f.active = false
	if _, err := f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, f.request.OpID, "delete", "", 1); err == nil {
		t.Fatal("inactive account scrubbed")
	}
	*f.active = true
	if err := f.bridge.resumeSessionFinalization(f.ctx, "actor", f.scope, accepted.Identity); !errors.Is(err, sessioncontext.ErrNotFound) {
		t.Fatalf("missing native acceptance: %v", err)
	}
	if f.executor.count() != 0 {
		t.Fatal("metadata or scrub dispatched source")
	}
}

func TestSessionNativeCaptureAndCheckpointFailuresNeverDispatch(t *testing.T) {
	f := newHostedSessionFixture(t)
	repo, _, _, _, err := f.bridge.owner(f.ctx, "actor", f.scope)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{
		"missing-check", "empty-check", "wrong-environment", "wrong-storage",
		"read-case", "read-check", "read-query",
		"read-access", "wrong-domain", "case-inactive",
	} {
		r := f.request
		scope := f.scope
		f.detective.project.db = f.db
		switch kind {
		case "missing-check":
			r.CheckID = "missing"
		case "empty-check":
			r.CheckID = ""
		case "wrong-environment":
			r.Scope.EnvironmentID = "foreign"
		case "wrong-storage":
			scope.Storage = "github.com"
		case "read-case":
			f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: models4datatug.DetectiveCasesCollection, err: errors.New("case unavailable")}
		case "read-check":
			f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: models4datatug.DetectiveChecksCollection, err: errors.New("check unavailable")}
		case "read-query":
			f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: "queries", err: errors.New("query unavailable")}
		case "read-access":
			f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: models4datatug.DetectiveDemoCollection, err: errors.New("access unavailable")}
		case "wrong-domain":
			r.Scope.IdentityDomain = "foreign-domain"
		case "case-inactive":
			cRec, cDoc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveCasesCollection, "case-inactive")
			closedCase := detective.Case{ID: "case-inactive", Title: "Inactive", Status: "closed", Version: 1}
			_ = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return writeDetectiveDocument(ctx, tx, cRec, cDoc, f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveCasesCollection, "case-inactive", 1, closedCase, sharedTestTime)
			})
			r.CaseID = "case-inactive"
		}
		if _, _, _, err := f.detective.captureSessionPin(f.ctx, "actor", scope, r, snapshot, repo.NativeNamespace()); err == nil {
			t.Fatalf("invalid %s capture accepted", kind)
		}
	}
	f.detective.project.db = f.db
	if err := f.detective.persistSessionProduced(f.ctx, "actor", HostedDetectiveAction{}, "", 0, detective.CheckRun{}, make([]hostedRunNodeSnapshot, 101)); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatal(err)
	}
	if err := validateSessionProducedBudget(detective.CheckRun{ID: strings.Repeat("x", maxSessionProducedRunBytes)}, nil); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatal(err)
	}
	if err := validateSessionProducedBudget(detective.CheckRun{}, []hostedRunNodeSnapshot{{data: models4datatug.DetectiveQuerySnapshot{Result: json.RawMessage(`"` + strings.Repeat("x", maxSessionProducedSnapshotBytes) + `"`)}}}); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatal(err)
	}
	if err := f.detective.persistSessionProduced(f.ctx, "actor", HostedDetectiveAction{SpaceID: f.scope.SpaceID, OperationID: "missing", ActionRequest: detective.ActionRequest{Project: f.scope.ProjectID}}, "", 0, detective.CheckRun{}, nil); err == nil {
		t.Fatal("missing acceptance produced")
	}
	if f.executor.count() != 0 {
		t.Fatal("failed captures executed source")
	}
}

func TestSessionCaseDefaultsArePinnedWithoutInventedBagProvenance(t *testing.T) {
	f := newHostedSessionFixture(t)
	repo, _, _, _, err := f.bridge.owner(f.ctx, "actor", f.scope)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
	if err != nil {
		t.Fatal(err)
	}
	r := f.request
	r.Bindings = nil
	r.Attachments = nil
	pin, current, _, err := f.detective.captureSessionPin(f.ctx, "actor", f.scope, r, snapshot, repo.NativeNamespace())
	if err != nil {
		t.Fatal(err)
	}
	if current == nil || len(pin.Reference.Bindings) != 1 || pin.Reference.Bindings[0].Origin != "case" || pin.Reference.Bindings[0].CaseVersion != current.Version {
		t.Fatal("Case default provenance lost")
	}
	v := apicontract.NewIntegerValue("1")
	r.CaseID = ""
	r.Inputs = map[string]detective.InputValue{"invoice_id": {Scalar: &v}}
	pin, _, _, err = f.detective.captureSessionPin(f.ctx, "actor", f.scope, r, snapshot, repo.NativeNamespace())
	if err != nil || pin.Reference.Bindings[0].Origin != "manual" {
		t.Fatalf("manual provenance %v", err)
	}
	invalid := sessionNativeExecution{pin: sessioncontext.DetectiveInputPin{}}
	if _, _, err := invalid.catalog(f.ctx); err == nil {
		t.Fatal("invalid sealed catalog accepted")
	}
	status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
	if err != nil {
		t.Fatal(err)
	}
	_, _, accepted, err := f.bridge.resolveOperation(f.ctx, "actor", f.scope, f.request.OpID)
	if err != nil {
		t.Fatal(err)
	}
	action := HostedDetectiveAction{SpaceID: f.scope.SpaceID, OperationID: accepted.Identity.NativeOperationID, ActionRequest: detective.ActionRequest{Project: f.scope.ProjectID}}
	if err := f.detective.persistSessionProduced(f.ctx, "actor", action, accepted.Identity.Digest, 0, detective.CheckRun{ID: status.Status.RunID}, nil); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("untrusted checkpoint accepted: %v", err)
	}
	record, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(f.scope.SpaceID, f.scope.ProjectID, "actor", accepted.Identity.NativeOperationID)
	if err := f.db.Get(f.ctx, record); err != nil {
		t.Fatal(err)
	}
	execution := &sessionNativeExecution{pin: *acceptance.SessionPin, fence: *acceptance.SessionFence}
	action.sessionNative = execution
	if err := f.detective.persistSessionProduced(f.ctx, "actor", action, accepted.Identity.Digest, acceptance.Generation, detective.CheckRun{ID: status.Status.RunID}, nil); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("completed acceptance overwritten: %v", err)
	}
	acceptance.Completed = false
	acceptance.SessionPinRedacted = true
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, record) }); err != nil {
		t.Fatal(err)
	}
	calls := f.executor.count()
	if err := f.bridge.resumeSessionFinalization(f.ctx, "actor", f.scope, accepted.Identity); err != nil {
		t.Fatal(err)
	}
	if f.executor.count() != calls {
		t.Fatal("redacted produced recovery queried source")
	}

}

func TestSessionDetectiveNative_AdditionalCoverage(t *testing.T) {
	f := newHostedSessionFixture(t)
	_, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
	if err != nil {
		t.Fatal(err)
	}
	_, _, accepted, err := f.bridge.resolveOperation(f.ctx, "actor", f.scope, f.request.OpID)
	if err != nil {
		t.Fatal(err)
	}
	rec, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(f.scope.SpaceID, f.scope.ProjectID, "actor", accepted.Identity.NativeOperationID)
	if err := f.db.Get(f.ctx, rec); err != nil {
		t.Fatal(err)
	}

	action := HostedDetectiveAction{
		SpaceID:       f.scope.SpaceID,
		OperationID:   accepted.Identity.NativeOperationID,
		ActionRequest: detective.ActionRequest{Project: f.scope.ProjectID},
	}
	validExec := &sessionNativeExecution{pin: *acceptance.SessionPin, fence: *acceptance.SessionFence}
	action.sessionNative = validExec

	// 1. Line 174: validateSessionProducedBudget error
	badRun := detective.CheckRun{ID: strings.Repeat("x", maxSessionProducedRunBytes)}
	if err := f.detective.persistSessionProduced(f.ctx, "actor", action, accepted.Identity.Digest, acceptance.Generation, badRun, nil); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity for oversized run, got %v", err)
	}

	// 2. Line 185: matchesAcceptance returns error
	badFence := *acceptance.SessionFence
	badFence.Generation = 9999
	badPinExec := &sessionNativeExecution{pin: *acceptance.SessionPin, fence: badFence}
	badAction := action
	badAction.sessionNative = badPinExec
	if err := f.detective.persistSessionProduced(f.ctx, "actor", badAction, accepted.Identity.Digest, acceptance.Generation, detective.CheckRun{ID: "run-1"}, nil); err == nil {
		t.Fatal("expected error from matchesAcceptance")
	}

	// 3. Line 191: a.ProducedRun != "" returns nil
	acceptance.Completed = false
	acceptance.ProducedRun = "already-produced"
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, rec) }); err != nil {
		t.Fatal(err)
	}
	if err := f.detective.persistSessionProduced(f.ctx, "actor", action, accepted.Identity.Digest, acceptance.Generation, detective.CheckRun{ID: "run-1"}, nil); err != nil {
		t.Fatalf("expected nil when ProducedRun already set, got %v", err)
	}

	// 4. Line 195: produced.Exists() returns ErrDetectiveConflict
	acceptance.ProducedRun = ""
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, rec) }); err != nil {
		t.Fatal(err)
	}
	setDoc := func(col, id string, payload []byte) {
		_ = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, d := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, col, id)
			now := time.Now().UTC()
			var expiresAt time.Time
			if col == models4datatug.DetectiveQuerySnapshotsCollection {
				expiresAt = now.Add(24 * time.Hour)
			}
			*d = models4datatug.DetectiveDocument{
				Version:   1,
				SpaceID:   f.scope.SpaceID,
				ProjectID: f.scope.ProjectID,
				Kind:      col,
				ID:        id,
				Revision:  1,
				Payload:   payload,
				UpdatedAt: now,
				ExpiresAt: expiresAt,
			}
			return tx.Set(ctx, r)
		})
	}
	setDoc(models4datatug.DetectiveProducedRunsCollection, "run-existing", []byte(`{"id":"run-existing"}`))
	if err := f.detective.persistSessionProduced(f.ctx, "actor", action, accepted.Identity.Digest, acceptance.Generation, detective.CheckRun{ID: "run-existing"}, nil); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for existing produced run, got %v", err)
	}

	// 5. Line 206: r.Exists() for snapshot in snapshots
	setDoc(models4datatug.DetectiveQuerySnapshotsCollection, "snap-existing", []byte(`{"id":"snap-existing"}`))
	snap := hostedRunNodeSnapshot{id: "snap-existing", data: models4datatug.DetectiveQuerySnapshot{ActorID: "actor", SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID}}
	if err := f.detective.persistSessionProduced(f.ctx, "actor", action, accepted.Identity.Digest, acceptance.Generation, detective.CheckRun{ID: "run-new"}, []hostedRunNodeSnapshot{snap}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for existing snapshot, got %v", err)
	}

	// 6. Line 212: writeDetectiveDocument error (fail 1st insert)
	origDB := f.detective.project.db
	f.detective.project.db = mockTxDB{DB: origDB, failNthInsert: 1}
	snapNew := hostedRunNodeSnapshot{id: "snap-new", data: models4datatug.DetectiveQuerySnapshot{ActorID: "actor", SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID}}
	if err := f.detective.persistSessionProduced(f.ctx, "actor", action, accepted.Identity.Digest, acceptance.Generation, detective.CheckRun{ID: "run-setfail"}, []hostedRunNodeSnapshot{snapNew}); err == nil {
		t.Fatal("expected error on writeDetectiveDocument insert failure")
	}

	// 7. Line 216: writeDetectiveDocumentWithExpiry error (fail 2nd insert)
	f.detective.project.db = mockTxDB{DB: origDB, failNthInsert: 2}
	if err := f.detective.persistSessionProduced(f.ctx, "actor", action, accepted.Identity.Digest, acceptance.Generation, detective.CheckRun{ID: "run-setfail2"}, []hostedRunNodeSnapshot{snapNew}); err == nil {
		t.Fatal("expected error on snapshot writeDetectiveDocumentWithExpiry insert failure")
	}
	f.detective.project.db = origDB

	// 8. Line 260: lookupSessionNative with corrupted receipt response
	acceptance.Completed = true
	acceptance.ProducedRun = acceptance.RunID
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, rec) }); err != nil {
		t.Fatal(err)
	}
	setDoc(models4datatug.DetectiveProducedRunsCollection, acceptance.RunID, []byte(fmt.Sprintf(`{"id":%q,"actor":"actor"}`, acceptance.RunID)))
	recRecord, receiptPtr := models4datatug.NewDetectiveReceiptRecord(f.scope.SpaceID, f.scope.ProjectID, "actor", accepted.Identity.NativeOperationID)
	*receiptPtr = models4datatug.DetectiveReceipt{
		Version:       1,
		SpaceID:       f.scope.SpaceID,
		ProjectID:     f.scope.ProjectID,
		ActorID:       "actor",
		OperationID:   accepted.Identity.NativeOperationID,
		Action:        "run-check",
		RequestDigest: accepted.Identity.Digest,
		CreatedAt:     time.Now().UTC(),
		Response:      []byte(`invalid-json`),
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, recRecord) })
	if _, err := f.detective.lookupSessionNative(f.ctx, accepted.Identity); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for corrupted receipt response, got %v", err)
	}

	// 9. Line 289: resumeSessionFinalization read acceptance error
	f.bridge.options.Detective.project.db = mockTxDB{DB: origDB, getErr: errors.New("acceptance get err")}
	if err := f.bridge.resumeSessionFinalization(f.ctx, "actor", f.scope, accepted.Identity); err == nil {
		t.Fatal("expected error from resumeSessionFinalization on getErr")
	}
	f.bridge.options.Detective.project.db = origDB

	// 10. Line 319: node.ActorID != actor in resumeSessionFinalization
	acceptance.Completed = false
	acceptance.ProducedRun = "run-mismatch"
	acceptance.ProducedSnapshots = []string{"snap-actor-mismatch"}
	acceptance.SessionPinRedacted = false
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, rec) }); err != nil {
		t.Fatal(err)
	}
	setDoc(models4datatug.DetectiveProducedRunsCollection, "run-mismatch", []byte(`{"id":"run-mismatch","actor":"actor"}`))
	mismatchSnap := models4datatug.DetectiveQuerySnapshot{ActorID: "wrong-actor", SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID}
	rawMismatch, _ := json.Marshal(mismatchSnap)
	setDoc(models4datatug.DetectiveQuerySnapshotsCollection, "snap-actor-mismatch", rawMismatch)
	if err := f.bridge.resumeSessionFinalization(f.ctx, "actor", f.scope, accepted.Identity); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for node.ActorID mismatch, got %v", err)
	}
}

func TestSessionDetectiveCapture_WithValidators(t *testing.T) {
	f := newHostedSessionFixture(t)
	repo, _, _, _, err := f.bridge.owner(f.ctx, "actor", f.scope)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
	if err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	// 1. Write published validator
	valRecord, valDoc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveValidatorsCollection, "pub-val-1")
	val := detective.PublishedValidator{
		ID:    "pub-val-1",
		Title: "Pub Val",
		Validator: detective.Validator{
			ID:       "v1",
			Scope:    "row",
			Kind:     "non-null",
			Severity: "error",
			Field:    "invoice_total",
		},
	}

	// 2. Write query validators
	qvKey := queryDocumentID("detective/invoice-detail")
	qvRecord, qvDoc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveQueryValidatorsCollection, qvKey)
	qv := detective.QueryValidators{
		QueryID: "detective/invoice-detail",
		Validators: []detective.Validator{
			{ID: "qv1", Scope: "row", Kind: "non-null", Severity: "error", Field: "invoice_total"},
		},
	}

	// 3. Update existing validate-invoice check to reference the published validator
	chkRecord, chkDoc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveChecksCollection, "validate-invoice")
	if err := f.db.Get(f.ctx, chkRecord); err != nil {
		t.Fatal(err)
	}
	var chk detective.Check
	if err := json.Unmarshal(chkDoc.Payload, &chk); err != nil {
		t.Fatal(err)
	}
	chk.Steps[0].Validators = append(chk.Steps[0].Validators, detective.Validator{
		ID:          "val-ref",
		ValidatorID: "pub-val-1",
	})
	chk.Version++

	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := writeDetectiveDocument(ctx, tx, valRecord, valDoc, f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveValidatorsCollection, "pub-val-1", 1, val, at); err != nil {
			return err
		}
		if err := writeDetectiveDocument(ctx, tx, qvRecord, qvDoc, f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveQueryValidatorsCollection, qvKey, 1, qv, at); err != nil {
			return err
		}
		return writeDetectiveDocument(ctx, tx, chkRecord, chkDoc, f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveChecksCollection, "validate-invoice", chk.Version, chk, at)
	}); err != nil {
		t.Fatal(err)
	}

	pin, _, _, err := f.detective.captureSessionPin(f.ctx, "actor", f.scope, f.request, snapshot, repo.NativeNamespace())
	if err != nil {
		t.Fatalf("captureSessionPin failed: %v", err)
	}
	if len(pin.Definition.PublishedValidators) == 0 || len(pin.Definition.QueryValidators) == 0 {
		t.Fatalf("expected published and query validators, got %d and %d", len(pin.Definition.PublishedValidators), len(pin.Definition.QueryValidators))
	}
}

func TestHostedSessionDetective_AdditionalCoverage(t *testing.T) {
	f := newHostedSessionFixture(t)

	// Line 220: owner.ResolveOperation returns unexpected error
	badOpReq := f.request
	badOpReq.OpID = "invalid op id with spaces"
	if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, badOpReq); err == nil {
		t.Fatal("expected error on invalid op id")
	}

	// Line 235: service.PinDetectiveInput returns error on bad attachment entry id
	badAttReq := f.request
	badAttReq.OpID = "op-bad-att"
	badAttReq.Attachments = append(badAttReq.Attachments, sessioncontext.EntryRef{EntryID: "invalid entry id with spaces", RevisionID: "rev"})
	if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, badAttReq); err == nil {
		t.Fatal("expected error on invalid attachment entry id")
	}

	// Line 236: missing session in Dispatch
	missingReq := f.request
	missingReq.OpID = "op-missing-session"
	missingReq.SessionID = "missing-session"
	if _, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, missingReq); !errors.Is(err, sessioncontext.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing session dispatch, got %v", err)
	}

	// Line 182: Reconcile returns ErrNotFound, falls back to ReadStatus
	f2 := newHostedSessionFixture(t)
	pinHostedOperationWithoutClaim(t, f2)
	st, err := f2.bridge.Status(f2.ctx, "actor", f2.scope, f2.request.OpID, true)
	if err != nil || st.Status.State != "accepted" {
		t.Fatalf("expected status accepted on unclaimed pin, got %+v, err=%v", st, err)
	}

	// Line 178: resumeSessionFinalization returns ErrDetectiveConflict during Status(reconcile=true)
	f4 := newHostedSessionFixture(t)
	pinHostedOperationWithoutClaim(t, f4)
	rAccept, acceptDoc := models4datatug.NewDetectiveRunAcceptanceRecord(f4.scope.SpaceID, f4.scope.ProjectID, "actor", sessionNativeOperationID(f4.scope, "actor", f4.request.OpID))
	acceptDoc.Version = 1
	acceptDoc.SpaceID = f4.scope.SpaceID
	acceptDoc.ProjectID = f4.scope.ProjectID
	acceptDoc.ActorID = "actor"
	acceptDoc.OperationID = sessionNativeOperationID(f4.scope, "actor", f4.request.OpID)
	acceptDoc.Completed = false
	acceptDoc.ProducedRun = "some-run"
	acceptDoc.SessionFence = nil
	_ = f4.db.RunReadwriteTransaction(f4.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, rAccept)
	})
	if _, err := f4.bridge.Status(f4.ctx, "actor", f4.scope, f4.request.OpID, true); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict from resumeSessionFinalization, got %v", err)
	}

	// Line 194: deliverHandoff returns ErrDetectiveConflict during Status(reconcile=true)
	f5 := newHostedSessionFixture(t)
	repo5, _, owner5, p5, _ := f5.bridge.owner(f5.ctx, "actor", f5.scope)
	pinHostedOperationWithoutClaim(t, f5)
	acc5, _ := owner5.ResolveOperation(f5.ctx, p5, f5.request.OpID)
	fence5, pinned5, _, _ := owner5.ClaimDispatchOnce(f5.ctx, p5, acc5.Identity)
	exec5 := &sessionNativeExecution{repo: repo5, owner: owner5, principal: p5, fence: fence5, pin: pinned5}
	if _, err := f5.detective.Action(f5.ctx, "actor", exec5.action()); err != nil {
		t.Fatal(err)
	}
	r5, a5 := models4datatug.NewDetectiveRunAcceptanceRecord(f5.scope.SpaceID, f5.scope.ProjectID, "actor", sessionNativeOperationID(f5.scope, "actor", f5.request.OpID))
	_ = f5.db.Get(f5.ctx, r5)
	linkID := detectiveCaseRunLinkID(pinned5.Dispatch.CaseID, a5.RunID)
	linkRec, _ := models4datatug.NewDetectiveDocumentRecord(f5.scope.SpaceID, f5.scope.ProjectID, models4datatug.DetectiveCaseRunLinksCollection, linkID)
	_ = f5.db.RunReadwriteTransaction(f5.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, linkRec.Key())
	})
	if _, err := f5.bridge.Status(f5.ctx, "actor", f5.scope, f5.request.OpID, true); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict from deliverHandoff, got %v", err)
	}

	// Line 189: owner.Reconcile error when reconcile=true
	f6 := newHostedSessionFixture(t)
	repo6, _, owner6, p6, _ := f6.bridge.owner(f6.ctx, "actor", f6.scope)
	pinHostedOperationWithoutClaim(t, f6)
	acc6, _ := owner6.ResolveOperation(f6.ctx, p6, f6.request.OpID)
	fence6, pinned6, _, _ := owner6.ClaimDispatchOnce(f6.ctx, p6, acc6.Identity)
	exec6 := &sessionNativeExecution{repo: repo6, owner: owner6, principal: p6, fence: fence6, pin: pinned6}
	if _, err := f6.detective.Action(f6.ctx, "actor", exec6.action()); err != nil {
		t.Fatal(err)
	}
	r6, a6 := models4datatug.NewDetectiveRunAcceptanceRecord(f6.scope.SpaceID, f6.scope.ProjectID, "actor", sessionNativeOperationID(f6.scope, "actor", f6.request.OpID))
	_ = f6.db.Get(f6.ctx, r6)
	a6.RequestDigest = "corrupted-request-digest"
	_ = f6.db.RunReadwriteTransaction(f6.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r6)
	})
	if _, err := f6.bridge.Status(f6.ctx, "actor", f6.scope, f6.request.OpID, true); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict from Reconcile, got %v", err)
	}
}
