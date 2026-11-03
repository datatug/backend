package facade4datatug

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/stretchr/testify/require"
)

func activationState(t *testing.T, f *accessUnitFixture) *dbo4spaceus.SpaceDbo {
	t.Helper()
	e := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(f.scope.SpaceID))
	require.NoError(t, f.db.Get(context.Background(), e.Record))
	return e.Data
}
func activationUpdate(t *testing.T, f *accessUnitFixture, field string, value any) {
	t.Helper()
	require.NoError(t, f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(f.scope.SpaceID)).Key, []update.Update{update.ByFieldName(field, value)})
	}))
}
func activationCommand(f *accessUnitFixture, rev int64, enabled bool) AccessDecisionActivationCommand {
	return AccessDecisionActivationCommand{SpaceID: f.scope.SpaceID, ExpectedRevision: rev, Enabled: enabled}
}

func TestAccessActivationOperatorCASAndAudit(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	activationUpdate(t, f, "dataAccessDecisions", (*contract4spaceus.DataAccessDecisionState)(nil))
	view, err := f.service.ReadAccessDecisionActivation(ctx, f.owner, f.scope.SpaceID)
	require.NoError(t, err)
	require.False(t, view.Enabled)
	require.Zero(t, view.Revision)
	view, err = f.service.SetAccessDecisionActivation(ctx, f.owner, activationCommand(f, 0, true))
	require.NoError(t, err)
	require.True(t, view.Enabled)
	require.EqualValues(t, 1, view.Revision)
	stale, err := f.service.SetAccessDecisionActivation(ctx, f.owner, activationCommand(f, 0, false))
	require.ErrorIs(t, err, ErrAccessControlConflict)
	require.Equal(t, AccessDecisionActivationView{}, stale)
	view, err = f.service.SetAccessDecisionActivation(ctx, f.owner, activationCommand(f, 1, false))
	require.NoError(t, err)
	require.False(t, view.Enabled)
	require.EqualValues(t, 2, view.Revision)
	// Same-value CAS is still audited and revisioned.
	view, err = f.service.SetAccessDecisionActivation(ctx, f.owner, activationCommand(f, 2, false))
	require.NoError(t, err)
	require.EqualValues(t, 3, view.Revision)
	require.False(t, activationState(t, f).DataAccessDecisions.Enabled)
	require.NoError(t, f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		reader, err := tx.ExecuteQueryToRecordsReader(ctx, dal.From(activationEventCollection(f.scope.SpaceID)).NewQuery().SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey("accessEvents", reflect.String, new(models4datatug.AccessEvent))
		}))
		if err != nil {
			return err
		}
		defer func() { _ = reader.Close() }()
		rows, err := dal.ReadAllToRecords(ctx, reader)
		require.Len(t, rows, 3)
		for _, row := range rows {
			event := row.Data().(*models4datatug.AccessEvent)
			require.Equal(t, f.owner.Subject, event.Actor)
			require.Equal(t, f.owner.Decision.BindingID, event.DecisionBinding)
			require.Equal(t, f.owner.Decision.BindingRevision, event.DecisionRevision)
			require.Contains(t, []string{"access.decisions.enabled", "access.decisions.disabled"}, event.Action)
		}
		return err
	}))
}

func TestAccessActivationAdmissionAndDefaultOFF(t *testing.T) {
	for _, which := range []string{"product", "no proof", "unknown operator", "wrong realm", "expired", "global off", "missing port"} {
		t.Run(which, func(t *testing.T) {
			f := newAccessUnitFixture(t)
			a := f.owner
			switch which {
			case "product":
				a = f.sam
			case "no proof":
				a.Decision = nil
			case "unknown operator":
				f.service.decisionOperators = nil
			case "wrong realm":
				a.Subject.Realm = "other"
			case "expired":
				f.at = f.at.Add(6 * time.Minute)
			case "global off":
				f.service.options.DecisionsEnabled = false
			case "missing port":
				f.service.options.SpaceDecisions = nil
			}
			_, err := f.service.ReadAccessDecisionActivation(context.Background(), a, f.scope.SpaceID)
			require.Error(t, err)
			_, err = f.service.SetAccessDecisionActivation(context.Background(), a, activationCommand(f, 1, false))
			require.Error(t, err)
			require.True(t, activationState(t, f).DataAccessDecisions.Enabled)
		})
	}
	f := newAccessUnitFixture(t)
	_, err := f.service.ReadAccessDecisionActivation(context.Background(), f.owner, "bad/id")
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	var missing *AccessControlService
	_, err = missing.ReadAccessDecisionActivation(context.Background(), f.owner, f.scope.SpaceID)
	require.ErrorIs(t, err, ErrAccessControlUnavailable)
	for _, rev := range []int64{-1, math.MaxInt64} {
		_, err = f.service.SetAccessDecisionActivation(context.Background(), f.owner, activationCommand(f, rev, true))
		require.ErrorIs(t, err, ErrAccessControlInvalid)
	}
	f.service.options.IDs = &accessFaultIDs{at: 1}
	_, err = f.service.SetAccessDecisionActivation(context.Background(), f.owner, activationCommand(f, 1, false))
	require.ErrorIs(t, err, ErrAccessControlUnavailable)
}

func TestAccessActivationOperatorConfigurationDetached(t *testing.T) {
	f := newAccessUnitFixture(t)
	options := f.service.options
	values := map[string][]dataaccess.Subject{f.scope.SpaceID: {f.owner.Subject}}
	options.DecisionOperators = values
	service, err := NewAccessControlService(options)
	require.NoError(t, err)
	values[f.scope.SpaceID][0] = f.sam.Subject
	delete(values, f.scope.SpaceID)
	_, err = service.ReadAccessDecisionActivation(context.Background(), f.owner, f.scope.SpaceID)
	require.NoError(t, err)
	for _, values := range []map[string][]dataaccess.Subject{{"bad/id": {f.owner.Subject}}, {f.scope.SpaceID: nil}, {f.scope.SpaceID: {{Realm: "bad", Kind: dataaccess.User, ID: "uid"}}}, {f.scope.SpaceID: {{}}}} {
		options.DecisionOperators = values
		_, err = NewAccessControlService(options)
		require.ErrorIs(t, err, ErrAccessControlInvalid)
	}
}

func TestAccessActivationOFFPreservesRequestsResolveAndSelfRevoke(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	grant := f.request(t, "")
	activationUpdate(t, f, "dataAccessDecisions", contract4spaceus.DataAccessDecisionState{Enabled: false, Revision: 2})
	view, err := f.service.ReadAccessProtection(context.Background(), f.owner, f.scope)
	require.NoError(t, err)
	require.False(t, view.CanConfigure)
	require.False(t, view.CanApprove)
	list, err := f.service.ListAccessRequests(context.Background(), f.owner, f.scope)
	require.NoError(t, err)
	require.Empty(t, list.Grants)
	_, err = f.service.SetAccessProtection(context.Background(), f.owner, f.protectionCommand())
	require.ErrorIs(t, err, ErrAccessControlDenied)
	for _, state := range []dataaccess.GrantState{dataaccess.Approved, dataaccess.Refused, dataaccess.Revoked} {
		_, err = f.service.DecideAccess(context.Background(), f.owner, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: grant.Grant.ID, ExpectedRevision: 1}, state)
		require.ErrorIs(t, err, ErrAccessControlDenied)
	}
	_, err = f.service.ResolveAccess(context.Background(), f.sam, f.scope)
	require.NoError(t, err)
	withdrawn, err := f.service.DecideAccess(context.Background(), f.sam, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: grant.Grant.ID, ExpectedRevision: 1}, dataaccess.Revoked)
	require.NoError(t, err)
	require.Equal(t, dataaccess.Withdrawn, withdrawn.Grant.State)
	_ = f.request(t, "")
}

type activationFaultStore struct {
	contract4spaceus.DataAccessDecisionStore
	err    error
	onRead func()
	onCAS  func()
}

func (s activationFaultStore) ReadInSession(ctx context.Context, tx dal.ReadSession, id coretypes.SpaceID) (contract4spaceus.DataAccessDecisionState, error) {
	if s.onRead != nil {
		s.onRead()
	}
	if s.err != nil {
		return contract4spaceus.DataAccessDecisionState{}, s.err
	}
	return s.DataAccessDecisionStore.ReadInSession(ctx, tx, id)
}
func (s activationFaultStore) CompareAndSetInSession(ctx context.Context, tx dal.ReadwriteTransaction, id coretypes.SpaceID, rev int64, on bool, actor string, at time.Time) (contract4spaceus.DataAccessDecisionState, error) {
	if s.onCAS != nil {
		s.onCAS()
	}
	if s.err != nil {
		return contract4spaceus.DataAccessDecisionState{}, s.err
	}
	return s.DataAccessDecisionStore.CompareAndSetInSession(ctx, tx, id, rev, on, actor, at)
}

func TestAccessActivationUnavailableAndNativeLifecycle(t *testing.T) {
	for _, which := range []string{"missing port", "missing native", "store error", "archived", "child", "bad epoch"} {
		t.Run(which, func(t *testing.T) {
			f := newAccessUnitFixture(t)
			switch which {
			case "missing port":
				f.service.options.SpaceDecisions = nil
			case "missing native":
				f.service.options.Project.rootLifecycle = nil
			case "store error":
				f.service.options.SpaceDecisions = activationFaultStore{err: errors.New("read failed")}
			case "archived":
				activationUpdate(t, f, "status", dbmodels.StatusArchived)
			case "child":
				activationUpdate(t, f, "parentSpaceID", "parent")
			case "bad epoch":
				activationUpdate(t, f, "lifecycleEpoch", "")
			}
			_, err := f.service.SetAccessProtection(context.Background(), f.owner, f.protectionCommand())
			require.ErrorIs(t, err, ErrAccessControlDenied)
		})
	}
	f := newAccessUnitFixture(t)
	failure := errors.New("read failed")
	f.service.options.SpaceDecisions = activationFaultStore{err: failure}
	_, err := f.service.ReadAccessDecisionActivation(context.Background(), f.owner, f.scope.SpaceID)
	require.ErrorIs(t, err, failure)
	_, err = f.service.SetAccessDecisionActivation(context.Background(), f.owner, activationCommand(f, 1, false))
	require.ErrorIs(t, err, failure)
	_, err = f.service.ReadAccessProtection(context.Background(), f.owner, f.scope)
	require.ErrorIs(t, err, failure)
	f.service.options.SpaceDecisions = facade4spaceus.NewDataAccessDecisionStore()
	f.service.options.Project.rootLifecycle = guardRootAuthorityStub{readErr: failure}
	require.NoError(t, f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		enabled, err := f.service.spaceDecisionsEnabled(ctx, tx, f.scope.SpaceID)
		require.False(t, enabled)
		require.ErrorIs(t, err, failure)
		return nil
	}))
}

func activationEventCollection(space string) dal.CollectionRef {
	r, _ := models4datatug.NewAccessEventRecord(space, "probe")
	return dal.NewCollectionRef("accessEvents", "", r.Key().Parent())
}

// activationTransactionDB injects failures at transaction boundaries while
// preserving a real memory transaction's rollback semantics.
type activationTransactionDB struct {
	dal.DB
	before              func()
	after               func()
	auditErr, commitErr error
}
type activationAuditTx struct {
	dal.ReadwriteTransaction
	err error
}

func (tx activationAuditTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if r.Key().Collection() == "accessEvents" {
		return tx.err
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, options...)
}
func (d activationTransactionDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	if d.before != nil {
		d.before()
	}
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if d.auditErr != nil {
			tx = activationAuditTx{tx, d.auditErr}
		}
		if err := worker(ctx, tx); err != nil {
			return err
		}
		if d.after != nil {
			d.after()
		}
		return d.commitErr
	}, options...)
}
func (d activationTransactionDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	if d.before != nil {
		d.before()
	}
	return d.DB.RunReadonlyTransaction(ctx, worker, options...)
}

func TestAccessActivationAtomicAuditCommitAndOriginalProof(t *testing.T) {
	for _, which := range []string{"audit", "commit", "before read", "before CAS", "during read", "during CAS", "after callback before commit"} {
		t.Run(which, func(t *testing.T) {
			f := newAccessUnitFixture(t)
			failure := errors.New("transaction refused")
			original := activationState(t, f).DataAccessDecisions
			wrapper := activationTransactionDB{DB: f.db}
			expire := func() { f.at = f.at.Add(6 * time.Minute) }
			switch which {
			case "audit":
				wrapper.auditErr = failure
			case "commit":
				wrapper.commitErr = failure
			case "before read", "before CAS":
				wrapper.before = expire
			case "after callback before commit":
				wrapper.after = expire
			case "during read":
				f.service.options.SpaceDecisions = activationFaultStore{DataAccessDecisionStore: facade4spaceus.NewDataAccessDecisionStore(), onRead: expire}
			case "during CAS":
				f.service.options.SpaceDecisions = activationFaultStore{DataAccessDecisionStore: facade4spaceus.NewDataAccessDecisionStore(), onCAS: expire}
			}
			f.service.options.Project.db = wrapper
			var view AccessDecisionActivationView
			var err error
			if which == "before read" || which == "during read" {
				view, err = f.service.ReadAccessDecisionActivation(context.Background(), f.owner, f.scope.SpaceID)
			} else {
				view, err = f.service.SetAccessDecisionActivation(context.Background(), f.owner, activationCommand(f, 1, false))
			}
			require.Error(t, err)
			require.Equal(t, AccessDecisionActivationView{}, view)
			if which != "after callback before commit" {
				require.Equal(t, original, activationState(t, f).DataAccessDecisions)
			}
		})
	}
}

type activationRetryDB struct {
	dal.DB
	between  func()
	attempts int
}

func (d *activationRetryDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	aborted := errors.New("simulated transaction conflict")
	err := d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		d.attempts++
		if err := worker(ctx, tx); err != nil {
			return err
		}
		return aborted
	}, options...)
	if !errors.Is(err, aborted) {
		return err
	}
	d.between()
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { d.attempts++; return worker(ctx, tx) }, options...)
}
func TestAccessActivationOFFRereadOnBusinessTransactionRetry(t *testing.T) {
	for _, operation := range []string{"configure", "approve", "refuse", "nonself revoke"} {
		t.Run(operation, func(t *testing.T) {
			f := newAccessUnitFixture(t)
			f.protect(t, 0)
			grant := f.request(t, "")
			retry := &activationRetryDB{DB: f.db, between: func() {
				activationUpdate(t, f, "dataAccessDecisions", contract4spaceus.DataAccessDecisionState{Enabled: false, Revision: 2})
			}}
			f.service.options.Project.db = retry
			var err error
			if operation == "configure" {
				command := f.protectionCommand()
				command.ExpectedRevision = 1
				_, err = f.service.SetAccessProtection(context.Background(), f.owner, command)
			} else {
				state := dataaccess.Approved
				if operation == "refuse" {
					state = dataaccess.Refused
				}
				if operation == "nonself revoke" {
					state = dataaccess.Revoked
				}
				_, err = f.service.DecideAccess(context.Background(), f.owner, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: grant.Grant.ID, ExpectedRevision: 1}, state)
			}
			require.ErrorIs(t, err, ErrAccessControlDenied)
			require.Equal(t, 2, retry.attempts)
			r, stored := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, grant.Grant.ID)
			require.NoError(t, f.db.Get(context.Background(), r))
			require.NoError(t, stored.DecodeGrant())
			require.Equal(t, dataaccess.Requested, stored.Grant.State)
		})
	}
}
