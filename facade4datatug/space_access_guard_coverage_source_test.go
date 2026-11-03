// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/stretchr/testify/require"
)

// sourceGuardImmutableInputs is a malformed typed input: TypedValueOrSet
// rejects it because exactly one of scalar/set must be present, and its
// MarshalJSON propagates that refusal. It is therefore a type-reachable
// serialization failure, not a fabricated one.
func sourceGuardImmutableInputs() map[string]apicontract.TypedValueOrSet {
	return map[string]apicontract.TypedValueOrSet{"order_id": {}}
}

func sourceGuardProject(t *testing.T) (*SharedProjectService, models4datatug.SharedProjectRef) {
	t.Helper()
	_, project := sharedProjectQueryServiceFixture(t)
	created, err := project.Create(context.Background(), sharedCommand())
	require.NoError(t, err)
	return project, created
}

func sourceGuardExecutionFor(ref models4datatug.SharedProjectRef) HostedSavedQueryExecution {
	request := dispatchTestExecution()
	request.SpaceID, request.ProjectID = ref.SpaceID, ref.ProjectID
	request.SourcePin.SpaceID, request.SourcePin.ProjectID = ref.SpaceID, ref.ProjectID
	return request
}

func sourceGuardDispatch(t *testing.T, project *SharedProjectService, ref models4datatug.SharedProjectRef) (HostedSavedQueryExecution, *spaceSourceDispatch) {
	t.Helper()
	request := sourceGuardExecutionFor(ref)
	outgoing, dispatch, err := (&DetectiveService{project: project}).newSpaceSourceDispatch(request)
	require.NoError(t, err)
	require.NotNil(t, dispatch)
	return outgoing, dispatch
}

func sourceGuardNonshippingQueryBody(t *testing.T) []byte {
	t.Helper()
	body, err := json.Marshal(datatug.QueryDefWithFolderPath{
		FolderPath: "~",
		QueryDef: datatug.QueryDef{
			ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "guard-query", Title: "Guard"}},
			Type:        datatug.QueryTypeTugQL,
			Text:        "FROM users",
		},
	})
	require.NoError(t, err)
	return body
}

func sourceGuardShippingQueryBody(t *testing.T) []byte {
	t.Helper()
	body, err := json.Marshal(shippingSQLDefinition("SELECT count(*) AS n FROM requests WHERE order_id=@order_id"))
	require.NoError(t, err)
	return body
}

func sourceGuardShippingPin(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, body []byte) *models4datatug.ShippingSourcePin {
	t.Helper()
	var pin *models4datatug.ShippingSourcePin
	require.NoError(t, s.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveExecutionAccess(ctx, tx, "actor", a.SpaceID, a.ProjectID)
		if err != nil {
			return err
		}
		pin, err = s.admitExecutionSource(ctx, tx, a.SpaceID, a.ProjectID, "demo", body, access, nil)
		return err
	}))
	require.NotNil(t, pin)
	return pin
}

func sourceGuardAssertDispatchRecordAbsent(t *testing.T, db dal.DB, ref models4datatug.SharedProjectRef, actor, sourceID, nonce string) {
	t.Helper()
	id := models4datatug.SpaceAccessIdentity("dispatch", actor, ref.SpaceID, ref.ProjectID, sourceID, nonce)
	r := models4datatug.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", "dispatch_"+id, new(spaceAccessDispatchRecord))
	require.True(t, record.IsNotFound(db.Get(context.Background(), r)), "a refused dispatch must not leave a ticket behind")
}

func sourceGuardMarkManaged(t *testing.T, project *SharedProjectService, ref models4datatug.SharedProjectRef) {
	t.Helper()
	require.NoError(t, project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, linked := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		linked.LinkageRevision = 1
		return tx.Set(ctx, r)
	}))
}

// sourceGuardTxLog records the transaction and write sequence observed by a
// source-policy callback and can cancel a context when a chosen transaction
// completes.
type sourceGuardTxLog struct {
	rwTransactions int
	mutations      int

	sourcePortCalls       int
	sourcePortTransaction int
	sourcePortMutations   int

	cancelAfter int
	cancel      context.CancelFunc
	cancelled   bool
}

type sourceGuardRecordingDB struct {
	dal.DB
	log *sourceGuardTxLog
}

type sourceGuardRecordingTx struct {
	dal.ReadwriteTransaction
	log *sourceGuardTxLog
}

func (db sourceGuardRecordingDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, o ...dal.TransactionOption) error {
	err := db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		db.log.rwTransactions++
		return f(ctx, &sourceGuardRecordingTx{ReadwriteTransaction: tx, log: db.log})
	}, o...)
	if err == nil && db.log.cancel != nil && !db.log.cancelled && db.log.rwTransactions == db.log.cancelAfter {
		db.log.cancelled = true
		db.log.cancel()
	}
	return err
}

func (tx *sourceGuardRecordingTx) Get(ctx context.Context, r record.Record) error {
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx *sourceGuardRecordingTx) Set(ctx context.Context, r record.Record) error {
	tx.log.mutations++
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func (tx *sourceGuardRecordingTx) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	tx.log.mutations++
	return tx.ReadwriteTransaction.Insert(ctx, r, o...)
}

// Every write entry point of the current DAL transaction surface is counted,
// so "no write before the source port" cannot be bypassed through Update,
// Delete or a batch method.
func (tx *sourceGuardRecordingTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	tx.log.mutations++
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

func (tx *sourceGuardRecordingTx) UpdateRecord(ctx context.Context, r record.Record, updates []update.Update, preconditions ...dal.Precondition) error {
	tx.log.mutations++
	return tx.ReadwriteTransaction.UpdateRecord(ctx, r, updates, preconditions...)
}

func (tx *sourceGuardRecordingTx) Delete(ctx context.Context, key *record.Key) error {
	tx.log.mutations++
	return tx.ReadwriteTransaction.Delete(ctx, key)
}

func (tx *sourceGuardRecordingTx) SetMulti(ctx context.Context, records []record.Record) error {
	tx.log.mutations += len(records)
	return tx.ReadwriteTransaction.SetMulti(ctx, records)
}

func (tx *sourceGuardRecordingTx) InsertMulti(ctx context.Context, records []record.Record, o ...dal.InsertOption) error {
	tx.log.mutations += len(records)
	return tx.ReadwriteTransaction.InsertMulti(ctx, records, o...)
}

func (tx *sourceGuardRecordingTx) UpdateMulti(ctx context.Context, keys []*record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	tx.log.mutations += len(keys)
	return tx.ReadwriteTransaction.UpdateMulti(ctx, keys, updates, preconditions...)
}

func (tx *sourceGuardRecordingTx) DeleteMulti(ctx context.Context, keys []*record.Key) error {
	tx.log.mutations += len(keys)
	return tx.ReadwriteTransaction.DeleteMulti(ctx, keys)
}

// sourceGuardErrorDB refuses every read-write transaction. Read-only drains are
// untouched so the failure lands inside the fenced issue/consume path.
type sourceGuardErrorDB struct {
	dal.DB
	err error
}

func (db sourceGuardErrorDB) RunReadwriteTransaction(context.Context, dal.RWTxWorker, ...dal.TransactionOption) error {
	return db.err
}

// sourceGuardReadFaultDB fails matching collection reads inside either
// transaction kind.
type sourceGuardReadFaultDB struct {
	dal.DB
	collection string
	nth        int
	seen       int
}

type sourceGuardReadFaultTx struct {
	dal.ReadTransaction
	db *sourceGuardReadFaultDB
}

type sourceGuardReadFaultRW struct {
	dal.ReadwriteTransaction
	reader sourceGuardReadFaultTx
}

func (db *sourceGuardReadFaultDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, sourceGuardReadFaultTx{ReadTransaction: tx, db: db})
	}, o...)
}

func (db *sourceGuardReadFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, sourceGuardReadFaultRW{ReadwriteTransaction: tx, reader: sourceGuardReadFaultTx{ReadTransaction: tx, db: db}})
	}, o...)
}

func (tx sourceGuardReadFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.db != nil && r.Key().Collection() == tx.db.collection {
		tx.db.seen++
		if tx.db.seen == tx.db.nth {
			return errors.New("source guard storage read unavailable")
		}
	}
	return tx.ReadTransaction.Get(ctx, r)
}

func (tx sourceGuardReadFaultRW) Get(ctx context.Context, r record.Record) error {
	return tx.reader.Get(ctx, r)
}

// sourceGuardReceiptCancelDB cancels the caller context immediately after the
// transaction that inserts the permanent operation receipt commits.
type sourceGuardReceiptCancelDB struct {
	dal.DB
	cancel    context.CancelFunc
	cancelled bool
}

type sourceGuardReceiptCancelTx struct {
	dal.ReadwriteTransaction
	inserted *bool
}

func (db *sourceGuardReceiptCancelDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, o ...dal.TransactionOption) error {
	inserted := false
	err := db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, &sourceGuardReceiptCancelTx{ReadwriteTransaction: tx, inserted: &inserted})
	}, o...)
	if err == nil && inserted && !db.cancelled {
		db.cancelled = true
		db.cancel()
	}
	return err
}

func (tx *sourceGuardReceiptCancelTx) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	if r.Key().Collection() == models4datatug.DetectiveReceiptsCollection {
		*tx.inserted = true
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, o...)
}

type sourceGuardQualifiedExecutor struct {
	calls int
	fn    func(context.Context, HostedSavedQueryExecution) (HostedSavedQueryResult, error)
}

func (*sourceGuardQualifiedExecutor) nativeSourceDispatchQualified() {}

func (e *sourceGuardQualifiedExecutor) ExecuteSavedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	e.calls++
	if e.fn == nil {
		return HostedSavedQueryResult{}, nil
	}
	return e.fn(ctx, request)
}

func TestSpaceAccessGuardCoverageSourceCommitmentBinding(t *testing.T) {
	first, err := marshalSpaceSourceCommitment(dispatchTestExecution())
	require.NoError(t, err)
	require.Len(t, first, 64, "commitment must be the hex SpaceAccessIdentity")

	again, err := marshalSpaceSourceCommitment(dispatchTestExecution())
	require.NoError(t, err)
	require.Equal(t, first, again, "the same capture must produce the same commitment")

	for _, tc := range []struct {
		name   string
		mutate func(*HostedSavedQueryExecution)
	}{
		{"actor", func(r *HostedSavedQueryExecution) { r.ActorID = "other-actor" }},
		{"space", func(r *HostedSavedQueryExecution) { r.SpaceID = "other-space" }},
		{"project", func(r *HostedSavedQueryExecution) { r.ProjectID = "other-project" }},
		{"query", func(r *HostedSavedQueryExecution) { r.QueryID = "other-query" }},
		{"revision", func(r *HostedSavedQueryExecution) { r.Revision = "other-revision" }},
		{"environment", func(r *HostedSavedQueryExecution) { r.Environment = "other-environment" }},
		{"query-json", func(r *HostedSavedQueryExecution) { r.QueryJSON = []byte(`{"q":2}`) }},
		{"inputs", func(r *HostedSavedQueryExecution) {
			r.Inputs = map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("2"))}
		}},
		{"source-pin", func(r *HostedSavedQueryExecution) { r.SourcePin.BindingRevision++ }},
		{"comparison", func(r *HostedSavedQueryExecution) { r.comparison.QueryID = "other-comparison" }},
		{"evidence", func(r *HostedSavedQueryExecution) { r.shippingEvidence.Retention = "other-retention" }},
		{"manifest", func(r *HostedSavedQueryExecution) { r.shippingManifest.Ref = "other-manifest" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := dispatchTestExecution()
			tc.mutate(&request)
			changed, e := marshalSpaceSourceCommitment(request)
			require.NoError(t, e)
			require.NotEqual(t, first, changed, "commitment must bind %s", tc.name)
		})
	}

	zero, err := marshalSpaceSourceCommitment(HostedSavedQueryExecution{})
	require.NoError(t, err)
	require.Len(t, zero, 64)

	require.NotEqual(t, first, zero)

	// A malformed typed input is type-reachable: TypedValueOrSet.MarshalJSON
	// refuses an entry without exactly one scalar/set.
	invalid := dispatchTestExecution()
	invalid.Inputs = sourceGuardImmutableInputs()
	commitment, err := marshalSpaceSourceCommitment(invalid)
	require.Error(t, err)
	require.Empty(t, commitment, "a failed commitment must not be returned")
}

func TestSpaceAccessGuardCoverageSourceCloneJSONValue(t *testing.T) {
	cloned, err := cloneJSONValue[*models4datatug.ShippingSourcePin](nil)
	require.NoError(t, err)
	require.Nil(t, cloned)

	pin := dispatchTestExecution().SourcePin
	pinClone, err := cloneJSONValue(pin)
	require.NoError(t, err)
	require.Equal(t, pin, pinClone)
	require.NotSame(t, pin, pinClone)
	pinClone.SpaceID = "changed"
	pinClone.Revision.SHA256 = "changed"
	require.Equal(t, "space", pin.SpaceID)
	require.Empty(t, pin.Revision.SHA256)

	// ShippingEvidenceRequest only holds strings, scalars and closed structs, so
	// its JSON encoding cannot fail; the clone must still be independent.
	evidence := dispatchTestExecution().shippingEvidence
	evidenceClone, err := cloneJSONValue(evidence)
	require.NoError(t, err)
	require.Equal(t, evidence, evidenceClone)
	evidenceClone.Retention = "changed"
	evidenceClone.Context.SessionID = "changed"
	require.Equal(t, "project-pinned", evidence.Retention)
	require.Equal(t, "session", evidence.Context.SessionID)

	// ShippingComparisonAdmission carries typed inputs, whose MarshalJSON can
	// refuse a malformed entry.
	_, err = cloneJSONValue(&models4datatug.ShippingComparisonAdmission{Version: 1, Inputs: sourceGuardImmutableInputs()})
	require.Error(t, err)

	// ShippingAppliedManifest carries the same typed values.
	_, err = cloneJSONValue(&models4datatug.ShippingAppliedManifest{Version: 1, Ref: "manifest", Inputs: sourceGuardImmutableInputs()})
	require.Error(t, err)

	manifest := dispatchTestExecution().shippingManifest
	manifestClone, err := cloneJSONValue(manifest)
	require.NoError(t, err)
	manifestClone.Ref = "changed"
	require.Equal(t, "manifest", manifest.Ref)
}

func TestSpaceAccessGuardCoverageSourceCloneEvidenceRequest(t *testing.T) {
	require.Nil(t, cloneShippingEvidenceRequest(nil))

	empty := &models4datatug.ShippingEvidenceRequest{Context: models4datatug.ShippingEvidenceContext{Bindings: []models4datatug.ShippingEvidenceBinding{}}}
	emptyClone := cloneShippingEvidenceRequest(empty)
	require.NotNil(t, emptyClone)
	require.NotNil(t, emptyClone.Context.Bindings, "a non-nil empty binding slice must stay non-nil")
	require.Empty(t, emptyClone.Context.Bindings)

	nilBindings := &models4datatug.ShippingEvidenceRequest{Retention: "retained"}
	require.Nil(t, cloneShippingEvidenceRequest(nilBindings).Context.Bindings)

	original := &models4datatug.ShippingEvidenceRequest{
		Retention:   "retained",
		IncidentRef: "incident",
		CaseID:      "case",
		Context: models4datatug.ShippingEvidenceContext{
			SessionID:              "session",
			ExpectedSessionVersion: 7,
			ExpectedContextSetID:   "context-set",
			Bindings:               []models4datatug.ShippingEvidenceBinding{{InputName: "order_id", EntryID: "entry", RevisionID: "rev"}},
		},
	}
	clone := cloneShippingEvidenceRequest(original)
	require.Equal(t, original, clone)
	clone.Retention = "changed"
	clone.Context.SessionID = "changed"
	clone.Context.Bindings[0].InputName = "changed"
	require.Equal(t, "retained", original.Retention)
	require.Equal(t, "session", original.Context.SessionID)
	require.Equal(t, "order_id", original.Context.Bindings[0].InputName)
}

func TestSpaceAccessGuardCoverageSourceCloneTypedInputs(t *testing.T) {
	cloned, err := cloneTypedInputs(nil)
	require.NoError(t, err)
	require.Nil(t, cloned)

	empty, err := cloneTypedInputs(map[string]apicontract.TypedValueOrSet{})
	require.NoError(t, err)
	require.NotNil(t, empty)
	require.Empty(t, empty)

	inputs := dispatchTestExecution().Inputs
	copied, err := cloneTypedInputs(inputs)
	require.NoError(t, err)
	require.Equal(t, inputs, copied)
	require.Len(t, copied, 1)
	delete(copied, "order_id")
	require.Len(t, inputs, 1)
	copied["other"] = apicontract.ScalarValue(apicontract.NewIntegerValue("2"))
	require.NotContains(t, inputs, "other")

	_, err = cloneTypedInputs(sourceGuardImmutableInputs())
	require.Error(t, err)
}

func TestSpaceAccessGuardCoverageSourceCloneExecution(t *testing.T) {
	request := dispatchTestExecution()
	request.dispatch = &spaceSourceDispatch{nonce: "caller-owned"}
	request.shippingEvidence.Context.Bindings = []models4datatug.ShippingEvidenceBinding{{InputName: "order_id", EntryID: "entry", RevisionID: "rev"}}

	out, err := cloneHostedSavedQueryExecution(request)
	require.NoError(t, err)
	require.Nil(t, out.dispatch, "the single-use dispatch pointer must be cleared from a clone")
	require.NotNil(t, request.dispatch, "a clone must not clear the caller's dispatch pointer")
	require.Equal(t, request.QueryJSON, out.QueryJSON)
	require.NotSame(t, &request.QueryJSON[0], &out.QueryJSON[0])

	out.QueryJSON[0] = '['
	out.Inputs["order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("2"))
	out.SourcePin.SpaceID = "changed"
	out.comparison.QueryID = "changed"
	out.shippingEvidence.Retention = "changed"
	out.shippingEvidence.Context.Bindings[0].InputName = "changed"
	out.shippingManifest.Ref = "changed"

	require.Equal(t, []byte(`{"q":1}`), request.QueryJSON)
	require.Equal(t, "order_id", request.shippingEvidence.Context.Bindings[0].InputName)
	require.Equal(t, "space", request.SourcePin.SpaceID)
	require.Equal(t, "query", request.comparison.QueryID)
	require.Equal(t, "project-pinned", request.shippingEvidence.Retention)
	require.Equal(t, "manifest", request.shippingManifest.Ref)

	// Every serialization failure returns the zero execution, never a partially
	// copied request.
	badInputs := dispatchTestExecution()
	badInputs.Inputs = sourceGuardImmutableInputs()
	zeroed, err := cloneHostedSavedQueryExecution(badInputs)
	require.Error(t, err)
	require.Equal(t, HostedSavedQueryExecution{}, zeroed)

	badComparison := dispatchTestExecution()
	badComparison.comparison.Inputs = sourceGuardImmutableInputs()
	zeroed, err = cloneHostedSavedQueryExecution(badComparison)
	require.Error(t, err)
	require.Equal(t, HostedSavedQueryExecution{}, zeroed)

	badManifest := dispatchTestExecution()
	badManifest.shippingManifest.Inputs = sourceGuardImmutableInputs()
	zeroed, err = cloneHostedSavedQueryExecution(badManifest)
	require.Error(t, err)
	require.Equal(t, HostedSavedQueryExecution{}, zeroed)
}

func TestSpaceAccessGuardCoverageSourceNewDispatchGuards(t *testing.T) {
	request := dispatchTestExecution()

	var nilService *DetectiveService
	outgoing, dispatch, err := nilService.newSpaceSourceDispatch(request)
	require.ErrorIs(t, err, ErrDetectiveUnavailable)
	require.Nil(t, dispatch)
	require.Equal(t, request, outgoing)

	outgoing, dispatch, err = (&DetectiveService{}).newSpaceSourceDispatch(request)
	require.ErrorIs(t, err, ErrDetectiveUnavailable)
	require.Nil(t, dispatch)
	require.Equal(t, request, outgoing)

	outgoing, dispatch, err = (&DetectiveService{project: &SharedProjectService{}}).newSpaceSourceDispatch(request)
	require.ErrorIs(t, err, ErrDetectiveUnavailable)
	require.Nil(t, dispatch)
	require.Equal(t, request, outgoing)

	// Typed input cloning is the only type-reachable serialization failure for
	// the capture; it refuses the whole dispatch instead of handing out a
	// partially captured one.
	project, ref := sourceGuardProject(t)
	invalid := sourceGuardExecutionFor(ref)
	invalid.Inputs = sourceGuardImmutableInputs()
	outgoing, dispatch, err = (&DetectiveService{project: project}).newSpaceSourceDispatch(invalid)
	require.ErrorIs(t, err, ErrDetectiveUnavailable)
	require.Nil(t, dispatch)
	require.Equal(t, invalid, outgoing)

	service := &DetectiveService{project: project}
	clean := sourceGuardExecutionFor(ref)
	outgoing, dispatch, err = service.newSpaceSourceDispatch(clean)
	require.NoError(t, err)
	require.NotNil(t, dispatch)
	require.Same(t, dispatch, outgoing.dispatch)
	require.Nil(t, dispatch.capture.dispatch)
	require.Len(t, dispatch.nonce, 32)
	require.Len(t, dispatch.commitment, 64)
	commitment, e := marshalSpaceSourceCommitment(dispatch.capture)
	require.NoError(t, e)
	require.Equal(t, commitment, dispatch.commitment)
	require.Same(t, project, dispatch.service)

	// The outgoing snapshot is independent of both the caller request and the
	// immutable capture.
	outgoing.Inputs["order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("2"))
	outgoing.QueryJSON[0] = '['
	outgoing.comparison.QueryID = "changed"
	require.Equal(t, "query", dispatch.capture.comparison.QueryID)
	require.Equal(t, []byte(`{"q":1}`), dispatch.capture.QueryJSON)
	require.Equal(t, []byte(`{"q":1}`), clean.QueryJSON)
}

func TestSpaceAccessGuardCoverageSourceNativeQualificationMarkers(t *testing.T) {
	var iface = (*hostedSourceDispatchQualified)(nil)
	require.Implements(t, iface, &HostedOVDBExecutor{})
	require.Implements(t, iface, &HostedEmbeddedDemoExecutor{})
	require.Implements(t, iface, &HostedDemoExecutor{})
	// The qualified test adapter is the only test-declared implementation; it
	// exists to observe the dispatch handoff, not to widen production adapters.
	require.Implements(t, iface, &sourceGuardQualifiedExecutor{})
	// An adapter without the marker can never be treated as source-bound.
	require.NotImplements(t, iface, &customQueryExecutor{})
}

func TestSpaceAccessGuardCoverageSourceRequireManagedQualification(t *testing.T) {
	ctx := context.Background()

	// A qualified adapter short-circuits before any storage read; the absent
	// project proves no read happened.
	require.NoError(t, (&DetectiveService{execute: &HostedOVDBExecutor{}}).requireManagedDispatchQualification(ctx, dispatchTestExecution()))

	project, ref := sourceGuardProject(t)
	request := sourceGuardExecutionFor(ref)
	service := &DetectiveService{project: project, execute: &customQueryExecutor{}}

	// An unmanaged project keeps its own independent guards.
	require.NoError(t, service.requireManagedDispatchQualification(ctx, request))

	// A storage failure is unavailable, never a silent refusal.
	base := project.db
	project.db = &sourceGuardReadFaultDB{DB: base, collection: "projects", nth: 1}
	require.ErrorIs(t, service.requireManagedDispatchQualification(ctx, request), ErrDetectiveUnavailable)
	project.db = base

	// A missing project is unavailable too.
	missing := request
	missing.ProjectID = "missing-project"
	require.ErrorIs(t, service.requireManagedDispatchQualification(ctx, missing), ErrDetectiveUnavailable)

	// Moving current state to a managed project refuses an adapter that cannot
	// prove it invokes the source-bound hook.
	sourceGuardMarkManaged(t, project, ref)
	require.ErrorIs(t, service.requireManagedDispatchQualification(ctx, request), ErrDetectiveUnauthorized)
}

func TestSpaceAccessGuardCoverageSourceFenceUnfencedConsumeAndSourcePort(t *testing.T) {
	ctx := context.Background()
	project, ref := sourceGuardProject(t)
	base := project.db
	log := &sourceGuardTxLog{}
	project.db = sourceGuardRecordingDB{DB: base, log: log}

	outgoing, dispatch := sourceGuardDispatch(t, project, ref)
	dispatch.sourceCheck = func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		log.sourcePortCalls++
		log.sourcePortTransaction = log.rwTransactions
		log.sourcePortMutations = log.mutations
		return nil
	}
	sourceID := strings.Repeat("a", 64)
	require.NoError(t, dispatch.fence(ctx, outgoing, sourceID, []byte("wire")))
	require.Equal(t, 1, log.sourcePortCalls)
	require.Equal(t, 2, log.sourcePortTransaction, "the source port must run inside the original consuming read-write transaction")
	require.Zero(t, log.sourcePortMutations, "the source port must run before any write of the consuming transaction")
	require.Zero(t, log.mutations)
	require.Equal(t, 2, log.rwTransactions)

	// Replay is refused before any storage call or source port invocation.
	require.ErrorIs(t, dispatch.fence(ctx, outgoing, sourceID, []byte("wire")), ErrDetectiveConflict)
	require.Equal(t, 1, log.sourcePortCalls)
	require.Equal(t, 2, log.rwTransactions)
	sourceGuardAssertDispatchRecordAbsent(t, base, ref, outgoing.ActorID, sourceID, dispatch.nonce)
}

func TestSpaceAccessGuardCoverageSourceFenceRejectsTamperedRequest(t *testing.T) {
	ctx := context.Background()
	project, ref := sourceGuardProject(t)
	base := project.db

	for _, tc := range []struct {
		name   string
		mutate func(*HostedSavedQueryExecution)
	}{
		{"actor", func(r *HostedSavedQueryExecution) { r.ActorID = "other-actor" }},
		{"space", func(r *HostedSavedQueryExecution) { r.SpaceID = "other-space" }},
		{"project", func(r *HostedSavedQueryExecution) { r.ProjectID = "other-project" }},
		{"query-json", func(r *HostedSavedQueryExecution) { r.QueryJSON = []byte(`{"q":2}`) }},
		{"inputs", func(r *HostedSavedQueryExecution) {
			r.Inputs = map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("2"))}
		}},
		{"source-pin", func(r *HostedSavedQueryExecution) { r.SourcePin.BindingRevision++ }},
		{"comparison", func(r *HostedSavedQueryExecution) { r.comparison.QueryID = "other" }},
		{"evidence", func(r *HostedSavedQueryExecution) { r.shippingEvidence.Retention = "other" }},
		{"manifest", func(r *HostedSavedQueryExecution) { r.shippingManifest.Ref = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outgoing, dispatch := sourceGuardDispatch(t, project, ref)
			sourcePortCalled := false
			dispatch.sourceCheck = func(context.Context, dal.ReadwriteTransaction) error {
				sourcePortCalled = true
				return nil
			}
			tampered := outgoing
			tc.mutate(&tampered)
			require.ErrorIs(t, dispatch.fence(ctx, tampered, strings.Repeat("a", 64), []byte("wire")), ErrDetectiveUnauthorized)
			require.False(t, sourcePortCalled, "a tampered request must not reach the source port")
			// The rejected request still consumed the single-use fence.
			require.ErrorIs(t, dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire")), ErrDetectiveConflict)
			sourceGuardAssertDispatchRecordAbsent(t, base, ref, outgoing.ActorID, strings.Repeat("a", 64), dispatch.nonce)
		})
	}
}

func TestSpaceAccessGuardCoverageSourceFenceGuardsBeforeIO(t *testing.T) {
	ctx := context.Background()
	project, ref := sourceGuardProject(t)
	base := project.db
	log := &sourceGuardTxLog{}
	project.db = sourceGuardRecordingDB{DB: base, log: log}

	outgoing, dispatch := sourceGuardDispatch(t, project, ref)
	capture, commitment, nonce := dispatch.capture, dispatch.commitment, dispatch.nonce

	for _, tc := range []struct {
		name     string
		dispatch func(*testing.T) *spaceSourceDispatch
		sourceID string
		wire     []byte
	}{
		{"nil-service", func(*testing.T) *spaceSourceDispatch {
			return &spaceSourceDispatch{capture: capture, commitment: commitment, nonce: nonce}
		}, strings.Repeat("a", 64), []byte("wire")},
		{"nil-db", func(*testing.T) *spaceSourceDispatch {
			return &spaceSourceDispatch{service: &SharedProjectService{now: project.now}, capture: capture, commitment: commitment, nonce: nonce}
		}, strings.Repeat("a", 64), []byte("wire")},
		{"nil-clock", func(*testing.T) *spaceSourceDispatch {
			return &spaceSourceDispatch{service: &SharedProjectService{db: base}, capture: capture, commitment: commitment, nonce: nonce}
		}, strings.Repeat("a", 64), []byte("wire")},
		{"short-source-id", func(t *testing.T) *spaceSourceDispatch {
			_, fresh := sourceGuardDispatch(t, project, ref)
			return fresh
		}, strings.Repeat("a", 63), []byte("wire")},
		{"empty-wire", func(t *testing.T) *spaceSourceDispatch {
			_, fresh := sourceGuardDispatch(t, project, ref)
			return fresh
		}, strings.Repeat("a", 64), []byte{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorIs(t, tc.dispatch(t).fence(ctx, outgoing, tc.sourceID, tc.wire), ErrDetectiveUnauthorized)
		})
	}
	require.Zero(t, log.rwTransactions, "guards must refuse before any storage or source call")

	// A nil receiver is the deliberate no-dispatch path.
	var nilDispatch *spaceSourceDispatch
	require.NoError(t, nilDispatch.fence(ctx, HostedSavedQueryExecution{}, strings.Repeat("a", 64), []byte("wire")))
}

func TestSpaceAccessGuardCoverageSourceFenceCancellation(t *testing.T) {
	t.Run("before-issue", func(t *testing.T) {
		project, ref := sourceGuardProject(t)
		log := &sourceGuardTxLog{}
		project.db = sourceGuardRecordingDB{DB: project.db, log: log}
		outgoing, dispatch := sourceGuardDispatch(t, project, ref)
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorIs(t, dispatch.fence(cancelled, outgoing, strings.Repeat("a", 64), []byte("wire")), context.Canceled)
		require.Zero(t, log.rwTransactions)
		require.Zero(t, log.sourcePortCalls)
	})

	t.Run("after-issue", func(t *testing.T) {
		project, ref := sourceGuardProject(t)
		log := &sourceGuardTxLog{cancelAfter: 1}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		log.cancel = cancel
		project.db = sourceGuardRecordingDB{DB: project.db, log: log}
		outgoing, dispatch := sourceGuardDispatch(t, project, ref)
		require.ErrorIs(t, dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire")), context.Canceled)
		require.Equal(t, 1, log.rwTransactions, "the consuming transaction must not run after cancellation")
		require.Zero(t, log.sourcePortCalls)
	})

	t.Run("after-consume", func(t *testing.T) {
		project, ref := sourceGuardProject(t)
		log := &sourceGuardTxLog{cancelAfter: 2}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		log.cancel = cancel
		project.db = sourceGuardRecordingDB{DB: project.db, log: log}
		outgoing, dispatch := sourceGuardDispatch(t, project, ref)
		dispatch.sourceCheck = func(context.Context, dal.ReadwriteTransaction) error {
			log.sourcePortCalls++
			return nil
		}
		require.ErrorIs(t, dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire")), context.Canceled)
		require.Equal(t, 2, log.rwTransactions)
		require.Equal(t, 1, log.sourcePortCalls)
	})
}

func TestSpaceAccessGuardCoverageSourceFenceStorageAndSourceFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("issue-storage-failure", func(t *testing.T) {
		project, ref := sourceGuardProject(t)
		base := project.db
		project.db = sourceGuardErrorDB{DB: base, err: errors.New("source guard issue transaction unavailable")}
		outgoing, dispatch := sourceGuardDispatch(t, project, ref)
		sourcePortCalled := false
		dispatch.sourceCheck = func(context.Context, dal.ReadwriteTransaction) error {
			sourcePortCalled = true
			return nil
		}
		require.ErrorContains(t, dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire")), "source guard issue transaction unavailable")
		require.False(t, sourcePortCalled, "the source port must not run when issue fails")
		// The single-use fence is consumed even by a failed issue.
		require.ErrorIs(t, dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire")), ErrDetectiveConflict)
	})

	t.Run("source-port-refusal", func(t *testing.T) {
		project, ref := sourceGuardProject(t)
		base := project.db
		log := &sourceGuardTxLog{}
		project.db = sourceGuardRecordingDB{DB: base, log: log}
		outgoing, dispatch := sourceGuardDispatch(t, project, ref)
		dispatch.sourceCheck = func(context.Context, dal.ReadwriteTransaction) error {
			log.sourcePortCalls++
			return ErrDetectiveCapacity
		}
		require.ErrorIs(t, dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire")), ErrDetectiveCapacity)
		require.Equal(t, 1, log.sourcePortCalls)
		require.Zero(t, log.mutations, "a refused source port must not let the final fence write anything")
		require.ErrorIs(t, dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire")), ErrDetectiveConflict)
		require.Equal(t, 1, log.sourcePortCalls)
	})
}

func TestSpaceAccessGuardCoverageSourceFenceRefusesMovedState(t *testing.T) {
	ctx := context.Background()

	t.Run("invalid-project-ref-denied", func(t *testing.T) {
		project, ref := sourceGuardProject(t)
		request := sourceGuardExecutionFor(ref)
		// The dispatch carries the invalid reference into the operation; the
		// authority refuses it as an explicit denial code, never a panic or a
		// partially issued ticket.
		request.SpaceID = "invalid space"
		outgoing, dispatch, err := (&DetectiveService{project: project}).newSpaceSourceDispatch(request)
		require.NoError(t, err)
		err = dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire"))
		var denied *SpaceAccessError
		require.ErrorAs(t, err, &denied)
		require.Equal(t, "denied", denied.Code)
		require.ErrorIs(t, dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire")), ErrDetectiveConflict)
	})

	t.Run("access-revoked-after-capture", func(t *testing.T) {
		project, ref := sourceGuardProject(t)
		outgoing, dispatch := sourceGuardDispatch(t, project, ref)
		require.NoError(t, project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, linked := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
			if err := tx.Get(ctx, r); err != nil {
				return err
			}
			linked.Access = models4datatug.AccessPrivate
			return tx.Set(ctx, r)
		}))
		require.ErrorIs(t, dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire")), ErrSharedProjectUnauthorized)
		require.ErrorIs(t, dispatch.fence(ctx, outgoing, strings.Repeat("a", 64), []byte("wire")), ErrDetectiveConflict)
	})
}

func TestSpaceAccessGuardCoverageSourceExecuteHostedQueryResidualFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("no-project", func(t *testing.T) {
		result, err := (&DetectiveService{}).executeHostedQuery(ctx, dispatchTestExecution())
		require.ErrorIs(t, err, ErrDetectiveUnavailable)
		require.Equal(t, HostedSavedQueryResult{}, result)
	})

	project, ref := sourceGuardProject(t)
	service := &DetectiveService{project: project}

	t.Run("invalid-capture-inputs", func(t *testing.T) {
		request := sourceGuardExecutionFor(ref)
		request.Inputs = sourceGuardImmutableInputs()
		result, err := service.executeHostedQuery(ctx, request)
		require.ErrorIs(t, err, ErrDetectiveUnavailable)
		require.Equal(t, HostedSavedQueryResult{}, result)
	})

	t.Run("invalid-query-json", func(t *testing.T) {
		result, err := service.executeHostedQuery(ctx, sourceGuardExecutionFor(ref))
		require.ErrorIs(t, err, ErrDetectiveInvalid)
		require.Equal(t, HostedSavedQueryResult{}, result)
	})

	t.Run("nonshipping-without-executor", func(t *testing.T) {
		request := sourceGuardExecutionFor(ref)
		request.SourcePin = nil
		request.QueryJSON = sourceGuardNonshippingQueryBody(t)
		result, err := service.executeHostedQuery(ctx, request)
		require.ErrorIs(t, err, ErrDetectiveUnavailable)
		require.Equal(t, HostedSavedQueryResult{}, result)
	})

	t.Run("nonshipping-with-source-pin", func(t *testing.T) {
		request := sourceGuardExecutionFor(ref)
		request.QueryJSON = sourceGuardNonshippingQueryBody(t)
		request.SourcePin = &models4datatug.ShippingSourcePin{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID}
		result, err := service.executeHostedQuery(ctx, request)
		require.ErrorIs(t, err, ErrDetectiveUnavailable)
		require.Equal(t, HostedSavedQueryResult{}, result)
	})

	t.Run("managed-unqualified-executor", func(t *testing.T) {
		executor := &customQueryExecutor{fn: func(context.Context, HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
			return HostedSavedQueryResult{}, errors.New("unqualified adapter must never be invoked")
		}}
		managed := &DetectiveService{project: project, execute: executor}
		sourceGuardMarkManaged(t, project, ref)
		request := sourceGuardExecutionFor(ref)
		request.SourcePin = nil
		request.QueryJSON = sourceGuardNonshippingQueryBody(t)
		result, err := managed.executeHostedQuery(ctx, request)
		require.ErrorIs(t, err, ErrDetectiveUnauthorized)
		require.Equal(t, HostedSavedQueryResult{}, result)
	})
}

func TestSpaceAccessGuardCoverageSourceExecuteHostedQueryShippingFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("shipping-without-source-pin", func(t *testing.T) {
		s, a, _ := shippingPublishedFixture(t)
		result, err := s.executeHostedQuery(ctx, HostedSavedQueryExecution{ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", QueryID: "shipping/receipt", Revision: "rev", QueryJSON: sourceGuardShippingQueryBody(t)})
		require.ErrorIs(t, err, ErrDetectiveUnauthorized)
		require.Equal(t, HostedSavedQueryResult{}, result)
	})

	t.Run("shipping-invalid-evidence", func(t *testing.T) {
		s, a, _ := shippingPublishedFixture(t)
		body := sourceGuardShippingQueryBody(t)
		pin := sourceGuardShippingPin(t, s, a, body)
		request := HostedSavedQueryExecution{
			ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo",
			QueryID: "shipping/receipt", Revision: "rev", QueryJSON: body, SourcePin: pin,
			Inputs:           map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))},
			shippingEvidence: &models4datatug.ShippingEvidenceRequest{Retention: "unmanaged"},
		}
		result, err := s.executeHostedQuery(ctx, request)
		require.ErrorIs(t, err, ErrDetectiveInvalid)
		require.Equal(t, HostedSavedQueryResult{}, result)
	})

	t.Run("shipping-source-verification-storage-failure", func(t *testing.T) {
		s, a, _ := shippingPublishedFixture(t)
		body := sourceGuardShippingQueryBody(t)
		pin := sourceGuardShippingPin(t, s, a, body)
		base := s.project.db
		s.project.db = &sourceGuardReadFaultDB{DB: base, collection: "shippingPublications", nth: 1}
		request := HostedSavedQueryExecution{
			ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo",
			QueryID: "shipping/receipt", Revision: "rev", QueryJSON: body, SourcePin: pin,
			Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))},
		}
		result, err := s.executeHostedQuery(ctx, request)
		require.ErrorContains(t, err, "source guard storage read unavailable")
		require.Equal(t, HostedSavedQueryResult{}, result)
	})

	t.Run("shipping-revision-storage-failure", func(t *testing.T) {
		s, a, _ := shippingPublishedFixture(t)
		body := sourceGuardShippingQueryBody(t)
		pin := sourceGuardShippingPin(t, s, a, body)
		base := s.project.db
		s.project.db = &sourceGuardReadFaultDB{DB: base, collection: "shippingSources", nth: 1}
		request := HostedSavedQueryExecution{
			ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo",
			QueryID: "shipping/receipt", Revision: "rev", QueryJSON: body, SourcePin: pin,
			Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))},
		}
		result, err := s.executeHostedQuery(ctx, request)
		require.ErrorContains(t, err, "source guard storage read unavailable")
		require.Equal(t, HostedSavedQueryResult{}, result)
	})
}

func TestSpaceAccessGuardCoverageSourceNonshippingExecutionSourceCheck(t *testing.T) {
	ctx := context.Background()
	project, ref := sourceGuardProject(t)
	service := &DetectiveService{project: project, now: project.now}
	base := project.db

	run := func(t *testing.T, request HostedSavedQueryExecution) error {
		t.Helper()
		check := service.nonshippingExecutionSourceCheck(request)
		require.NotNil(t, check)
		return project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return check(ctx, tx)
		})
	}

	t.Run("unknown-actor", func(t *testing.T) {
		request := sourceGuardExecutionFor(ref)
		request.ActorID = "stranger"
		request.SourcePin = nil
		request.QueryJSON = sourceGuardNonshippingQueryBody(t)
		require.ErrorIs(t, run(t, request), ErrDetectiveUnauthorized)
	})

	t.Run("no-admitted-source", func(t *testing.T) {
		request := sourceGuardExecutionFor(ref)
		request.SourcePin = nil
		request.QueryJSON = sourceGuardNonshippingQueryBody(t)
		require.ErrorIs(t, run(t, request), ErrDetectiveUnauthorized)
	})

	t.Run("shipping-body-refused-without-shipping-sql", func(t *testing.T) {
		request := sourceGuardExecutionFor(ref)
		request.QueryJSON = sourceGuardShippingQueryBody(t)
		require.ErrorIs(t, run(t, request), ErrDetectiveUnauthorized)
	})

	t.Run("storage-failure", func(t *testing.T) {
		request := sourceGuardExecutionFor(ref)
		request.SourcePin = nil
		request.QueryJSON = sourceGuardNonshippingQueryBody(t)
		project.db = sharedFaultDB{DB: base, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &sharedFaultTx{ReadwriteTransaction: tx, failRead: true}
		}}
		defer func() { project.db = base }()
		require.ErrorContains(t, run(t, request), "read failed")
	})
}

func TestSpaceAccessGuardCoverageSourceNonshippingQualifiedDispatch(t *testing.T) {
	ctx := context.Background()
	project, ref := sourceGuardProject(t)
	executor := &sourceGuardQualifiedExecutor{}
	var received HostedSavedQueryExecution
	executor.fn = func(_ context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
		received = request
		return HostedSavedQueryResult{Revision: request.Revision}, nil
	}
	service := &DetectiveService{project: project, now: project.now, execute: executor}
	request := sourceGuardExecutionFor(ref)
	request.SourcePin = nil
	request.QueryJSON = sourceGuardNonshippingQueryBody(t)
	result, err := service.executeHostedQuery(ctx, request)
	require.NoError(t, err)
	require.Equal(t, 1, executor.calls)
	require.Equal(t, "rev", result.Revision)

	// The qualified adapter must receive the single-use dispatch with the default
	// nonshipping source check already bound.
	require.NotNil(t, received.dispatch)
	require.NotNil(t, received.dispatch.sourceCheck)
	require.Nil(t, received.SourcePin)
	// The default source port runs in the caller's consuming transaction and
	// still refuses a source that current bindings do not admit.
	require.ErrorIs(t, project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return received.dispatch.sourceCheck(ctx, tx)
	}), ErrDetectiveUnauthorized)
}

func TestSpaceAccessGuardCoverageSourceRunSavedQueryPostFinalizeCancellation(t *testing.T) {
	s, _, request, _ := comparisonFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.project.db = &sourceGuardReceiptCancelDB{DB: s.project.db, cancel: cancel}

	out, err := s.RunSavedQuery(ctx, "actor", request)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, HostedQueryRunResponse{}, out)
}
