package googlecloudlogs4datatug

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

var errInjected = errors.New("injected Firestore failure")

type faultRule struct {
	method, collection string
	nth                int
	mu                 sync.Mutex
	seen               int
}

func (f *faultRule) hit(method, collection string) bool {
	if f == nil || f.method != method || (f.collection != "" && f.collection != collection) {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen++
	return f.seen == f.nth
}

type faultDB struct {
	dal.DB
	rule *faultRule
}

func (f faultDB) Get(ctx context.Context, r record.Record) error {
	if f.rule.hit("get", r.Key().Collection()) {
		return errInjected
	}
	return f.DB.Get(ctx, r)
}
func (f faultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return f.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, faultTx{ReadwriteTransaction: tx, rule: f.rule})
	}, opts...)
}
func (f faultDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if f.rule.hit("query", "") {
		return nil, errInjected
	}
	return f.DB.ExecuteQueryToRecordsReader(ctx, q)
}

type faultTx struct {
	dal.ReadwriteTransaction
	rule *faultRule
}

func (f faultTx) Get(ctx context.Context, r record.Record) error {
	if f.rule.hit("get", r.Key().Collection()) {
		return errInjected
	}
	return f.ReadwriteTransaction.Get(ctx, r)
}
func (f faultTx) Set(ctx context.Context, r record.Record) error {
	if f.rule.hit("set", r.Key().Collection()) {
		return errInjected
	}
	return f.ReadwriteTransaction.Set(ctx, r)
}
func (f faultTx) Insert(ctx context.Context, r record.Record, opts ...dal.InsertOption) error {
	if f.rule.hit("insert", r.Key().Collection()) {
		return errInjected
	}
	return f.ReadwriteTransaction.Insert(ctx, r, opts...)
}
func (f faultTx) Delete(ctx context.Context, k *record.Key) error {
	if f.rule.hit("delete", k.Collection()) {
		return errInjected
	}
	return f.ReadwriteTransaction.Delete(ctx, k)
}
func faultyRegistry(r *Registry, method, collection string, nth int) *Registry {
	c := *r
	c.db = faultDB{DB: r.db, rule: &faultRule{method: method, collection: collection, nth: nth}}
	return &c
}
func faultyOperations(o *Operations, method, collection string, nth int) *Operations {
	c := *o
	c.db = faultDB{DB: o.db, rule: &faultRule{method: method, collection: collection, nth: nth}}
	return &c
}
func expectInjected(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, errInjected) {
		t.Fatalf("wanted injected storage failure, got %v", err)
	}
}

func TestRegistryFirestoreStorageFailures(t *testing.T) {
	ctx, r, _, o, _ := emulatorAdapters(t)
	now := time.Now()
	p := logs.Pending{StateHash: serviceHash("fault-state"), UID: "alice", FinishKeyHash: serviceHash("fault-key"), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Minute)}
	expectInjected(t, faultyRegistry(r, "insert", pendingCollection, 1).SavePending(ctx, p))
	if err := r.SavePending(ctx, p); err != nil {
		t.Fatal(err)
	}
	_, err := faultyRegistry(r, "get", pendingCollection, 1).ConsumePending(ctx, p.StateHash, now)
	expectInjected(t, err)
	_, err = faultyRegistry(r, "delete", pendingCollection, 1).ConsumePending(ctx, p.StateHash, now)
	expectInjected(t, err)
	c := testCompletion("fault-grant", registryTestGrant("fault-grant", "alice", "fault-subject"))
	expectInjected(t, faultyRegistry(r, "insert", completionCollection, 1).SaveCompletion(ctx, c))
	if err = r.SaveCompletion(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, fault := range []struct{ method, collection string }{{"get", completionCollection}, {"get", subjectCollection}, {"get", grantCollection}, {"get", userCollection}, {"get", terminalCollection}, {"set", subjectCollection}, {"set", grantCollection}, {"set", userCollection}, {"delete", completionCollection}} {
		t.Run("activate-"+fault.method+"-"+fault.collection, func(t *testing.T) {
			_, err := faultyRegistry(r, fault.method, fault.collection, 1).ActivateCompletion(ctx, "alice", c.ReceiptHash, c.FinishKeyHash, "isolated-oauth", now)
			expectInjected(t, err)
		})
	}
	grant, err := r.ActivateCompletion(ctx, "alice", c.ReceiptHash, c.FinishKeyHash, "isolated-oauth", now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = faultyRegistry(r, "get", grantCollection, 1).GetGrant(ctx, "alice", grant.ID)
	expectInjected(t, err)
	_, err = faultyRegistry(r, "get", userCollection, 1).List(ctx, "alice")
	expectInjected(t, err)
	_, err = faultyRegistry(r, "get", grantCollection, 1).List(ctx, "alice")
	expectInjected(t, err)
	_, err = faultyRegistry(r, "get", userCollection, 1).GetConnection(ctx, "alice", "missing")
	expectInjected(t, err)
	conn := logs.Connection{ID: "fault-connection", UID: "alice", GrantID: grant.ID, Generation: grant.Generation, Project: "project-abc", View: "projects/project-abc/locations/global/buckets/_Default/views/_AllLogs", Active: true}
	for _, fault := range []struct{ method, collection string }{{"get", grantCollection}, {"get", userCollection}, {"set", userCollection}} {
		t.Run("create-"+fault.method+"-"+fault.collection, func(t *testing.T) {
			expectInjected(t, faultyRegistry(r, fault.method, fault.collection, 1).CreateConnection(ctx, conn))
		})
	}
	if err = r.CreateConnection(ctx, conn); err != nil {
		t.Fatal(err)
	}
	_, err = faultyRegistry(r, "get", grantCollection, 1).GetConnection(ctx, "alice", conn.ID)
	expectInjected(t, err)
	for _, fault := range []struct{ method, collection string }{{"get", userCollection}, {"get", grantCollection}, {"set", userCollection}} {
		t.Run("remove-"+fault.method+"-"+fault.collection, func(t *testing.T) {
			expectInjected(t, faultyRegistry(r, fault.method, fault.collection, 1).RemoveConnection(ctx, "alice", conn.ID))
		})
	}
	for _, fault := range []struct{ method, collection string }{{"get", grantCollection}, {"get", userCollection}, {"set", grantCollection}, {"set", cleanupCollection}, {"set", userCollection}} {
		t.Run("disconnect-"+fault.method+"-"+fault.collection, func(t *testing.T) {
			_, err := faultyRegistry(r, fault.method, fault.collection, 1).BeginDisconnect(ctx, "alice", grant.ID, now)
			expectInjected(t, err)
		})
	}
	if _, err = r.BeginDisconnect(ctx, "alice", grant.ID, now); err != nil {
		t.Fatal(err)
	}
	for _, fault := range []struct{ method, collection string }{{"query", ""}, {"get", grantCollection}} {
		t.Run("scan-"+fault.method, func(t *testing.T) {
			_, err := faultyRegistry(r, fault.method, fault.collection, 1).PendingCleanup(ctx, 10)
			expectInjected(t, err)
		})
	}
	revoked, err := o.Cleanup(ctx, logs.Grant{ID: grant.ID, UID: grant.UID, Generation: grant.Generation, State: logs.Revoking})
	if err != nil || revoked {
		t.Fatalf("cleanup: %v %v", revoked, err)
	}
	for _, fault := range []struct{ method, collection string }{{"get", grantCollection}, {"get", operationsCollection}, {"get", subjectCollection}, {"set", grantCollection}, {"set", terminalCollection}, {"delete", subjectCollection}, {"delete", cleanupCollection}} {
		t.Run("finish-"+fault.method+"-"+fault.collection, func(t *testing.T) {
			expectInjected(t, faultyRegistry(r, fault.method, fault.collection, 1).FinishCleanup(ctx, grant.ID, grant.Generation, false))
		})
	}
	if err = r.FinishCleanup(ctx, grant.ID, grant.Generation, false); err != nil {
		t.Fatal(err)
	}
	exp := logs.Pending{StateHash: serviceHash("fault-expiry"), UID: "alice", FinishKeyHash: serviceHash("fault-expiry-key"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Second)}
	if err = r.SavePending(ctx, exp); err != nil {
		t.Fatal(err)
	}
	for _, fault := range []struct{ method, collection string }{{"query", ""}, {"get", pendingCollection}, {"delete", pendingCollection}} {
		t.Run("purge-"+fault.method+"-"+fault.collection, func(t *testing.T) {
			expectInjected(t, faultyRegistry(r, fault.method, fault.collection, 1).PurgeExpired(ctx, now.Add(2*time.Second), 10))
		})
	}
	if err = r.PurgeExpired(ctx, now.Add(2*time.Second), 10); err != nil {
		t.Fatal(err)
	}
}

func seedGrantRow(t *testing.T, ctx context.Context, r *Registry, g logs.Grant, connection *logs.Connection) {
	t.Helper()
	err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u, _, err := get[userRow](ctx, tx, userCollection, userID(g.UID))
		if err != nil {
			return err
		}
		if err := put(ctx, tx, grantCollection, grantID(g.ID), fromGrant(g)); err != nil {
			return err
		}
		if u.ActivationEpoch == 0 {
			u.ActivationEpoch = 2
		}
		if u.Connections == nil {
			u.Connections = map[string]connectionRow{}
		}
		u.GrantIDs = append(u.GrantIDs, g.ID)
		if connection != nil {
			u.Connections[connection.ID] = fromConnection(*connection)
		}
		return put(ctx, tx, userCollection, userID(g.UID), u)
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestOperationsFirestoreStorageFailures(t *testing.T) {
	ctx, r, _, o, _ := emulatorAdapters(t)
	for i, fault := range []struct{ method, collection string }{{"get", grantCollection}, {"get", userCollection}, {"get", operationsCollection}, {"set", operationsCollection}} {
		g := registryTestGrant(fmt.Sprintf("op-acquire-%d", i), "alice", fmt.Sprintf("subject-%d", i))
		c := logs.Connection{ID: "view", UID: g.UID, GrantID: g.ID, Generation: g.Generation, Project: "project-abc", View: "projects/project-abc/locations/global/buckets/_Default/views/_AllLogs", Active: true}
		seedGrantRow(t, ctx, r, g, &c)
		_, _, err := faultyOperations(o, fault.method, fault.collection, 1).Acquire(ctx, g, &c)
		expectInjected(t, err)
	}
	for i, fault := range []struct {
		method, collection string
		nth                int
	}{{"get", grantCollection, 1}, {"get", operationsCollection, 1}, {"set", operationsCollection, 1}, {"get", operationsCollection, 2}, {"get", operationsCollection, 3}, {"set", operationsCollection, 2}, {"get", operationsCollection, 4}, {"set", operationsCollection, 3}} {
		g := registryTestGrant(fmt.Sprintf("op-cleanup-%d", i), "alice", fmt.Sprintf("subject-%d", i))
		g.State = logs.Revoking
		seedGrantRow(t, ctx, r, g, nil)
		_, err := faultyOperations(o, fault.method, fault.collection, fault.nth).Cleanup(ctx, g)
		expectInjected(t, err)
	}
}

type afterFirstTxDB struct {
	dal.DB
	once   sync.Once
	change func()
}

func (d *afterFirstTxDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	err := d.DB.RunReadwriteTransaction(ctx, worker, opts...)
	if err == nil {
		d.once.Do(d.change)
	}
	return err
}

type mutateAfterDirectGetDB struct {
	dal.DB
	once   sync.Once
	change func()
}

func (d *mutateAfterDirectGetDB) Get(ctx context.Context, r record.Record) error {
	err := d.DB.Get(ctx, r)
	if err == nil && r.Key().Collection() == operationsCollection {
		d.once.Do(d.change)
	}
	return err
}
func setOperation(t *testing.T, ctx context.Context, o *Operations, g logs.Grant, change func(*operationRow)) {
	t.Helper()
	err := o.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, _, e := get[operationRow](ctx, tx, operationsCollection, operationID(g.ID, g.Generation))
		if e != nil {
			return e
		}
		change(&row)
		return put(ctx, tx, operationsCollection, operationID(g.ID, g.Generation), row)
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestOperationsFirestoreNegativeFences(t *testing.T) {
	ctx, r, _, o, _ := emulatorAdapters(t)
	active := registryTestGrant("negative-active", "alice", "negative-active-subject")
	conn := logs.Connection{ID: "view", UID: active.UID, GrantID: active.ID, Generation: active.Generation, Project: "project-abc", View: "projects/project-abc/locations/global/buckets/_Default/views/_AllLogs", Active: true}
	oBad := *o
	oBad.entropy = failingEntropy{}
	if _, _, err := oBad.Acquire(ctx, active, nil); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("lease entropy: %v", err)
	}
	if _, _, err := o.Acquire(ctx, active, nil); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing grant: %v", err)
	}
	seedGrantRow(t, ctx, r, active, nil)
	stale := active
	stale.Generation = "stale"
	if _, _, err := o.Acquire(ctx, stale, nil); !errors.Is(err, logs.ErrExpired) {
		t.Fatalf("stale generation: %v", err)
	}
	if _, _, err := o.Acquire(ctx, active, &conn); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing view: %v", err)
	}
	setOperation(t, ctx, o, active, func(row *operationRow) { row.Generation = active.Generation; row.Closed = true })
	if _, _, err := o.Acquire(ctx, active, nil); !errors.Is(err, logs.ErrExpired) {
		t.Fatalf("closed fence: %v", err)
	}
	setOperation(t, ctx, o, active, func(row *operationRow) {
		row.Closed = false
		row.Leases = map[string]time.Time{}
		for i := 0; i < 100; i++ {
			row.Leases[fmt.Sprintf("lease-%d", i)] = time.Now().Add(time.Minute)
		}
	})
	if _, _, err := o.Acquire(ctx, active, nil); !errors.Is(err, logs.ErrThrottled) {
		t.Fatalf("lease capacity: %v", err)
	}
	setOperation(t, ctx, o, active, func(row *operationRow) { row.Leases = nil })
	lease, release, err := o.Acquire(ctx, active, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = lease
	release()
	release()
	cctx, cancel := context.WithCancel(ctx)
	lease, release, err = o.Acquire(cctx, active, nil)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	<-lease.Done()
	time.Sleep(25 * time.Millisecond)
	release()
	fault := faultyOperations(o, "get", operationsCollection, 2)
	lease, release, err = fault.Acquire(ctx, active, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = lease
	release() // release read fault leaves the lease fenced.
	setOperation(t, ctx, o, active, func(row *operationRow) { row.Leases = nil })

	revoking := registryTestGrant("negative-revoking", "alice", "negative-revoking-subject")
	revoking.State = logs.Revoking
	if _, err := o.Cleanup(ctx, revoking); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("missing cleanup grant: %v", err)
	}
	seedGrantRow(t, ctx, r, revoking, nil)
	bad := revoking
	bad.Generation = "wrong"
	if _, err := o.Cleanup(ctx, bad); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("stale cleanup: %v", err)
	}
	setOperation(t, ctx, o, revoking, func(row *operationRow) { row.Generation = "wrong" })
	if _, err := o.Cleanup(ctx, revoking); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("stale operation: %v", err)
	}
	setOperation(t, ctx, o, revoking, func(row *operationRow) { row.Generation = revoking.Generation })
	// A disappearing fence cannot permit the reservation to be released.
	vanished := *o
	vanished.db = &afterFirstTxDB{DB: o.db, change: func() {
		err := o.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, key(operationsCollection, operationID(revoking.ID, revoking.Generation)))
		})
		if err != nil {
			t.Error(err)
		}
	}}
	if _, err := vanished.Cleanup(ctx, revoking); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("missing operation after closure: %v", err)
	}
	oBad = *o
	oBad.entropy = failingEntropy{}
	if _, err := oBad.Cleanup(ctx, revoking); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("cleanup entropy: %v", err)
	}
	for i, scenario := range []struct {
		name   string
		change func(*operationRow)
		want   error
	}{
		{"closed-lost", func(row *operationRow) { row.Closed = false }, logs.ErrConflict},
		{"outcome-raced", func(row *operationRow) { yes := true; row.RevocationConfirmed = &yes }, logs.ErrUnavailable},
		{"lease-raced", func(row *operationRow) { row.Leases = map[string]time.Time{"new": time.Now().Add(time.Minute)} }, logs.ErrConflict},
		{"other-owner-even-after-deadline", func(row *operationRow) { row.RevokingOwner = "other"; row.RevokingUntil = time.Now().Add(-time.Minute) }, logs.ErrUnavailable},
	} {
		g := registryTestGrant(fmt.Sprintf("claim-race-%d", i), "alice", fmt.Sprintf("claim-subject-%d", i))
		g.State = logs.Revoking
		seedGrantRow(t, ctx, r, g, nil)
		race := *o
		race.db = &mutateAfterDirectGetDB{DB: o.db, change: func() { setOperation(t, ctx, o, g, scenario.change) }}
		if _, err := race.Cleanup(ctx, g); !errors.Is(err, scenario.want) {
			t.Errorf("%s: %v", scenario.name, err)
		}
	}
	// Provider failure is recorded as the unconfirmed terminal outcome.
	failed := registryTestGrant("provider-failed", "alice", "provider-failed-subject")
	failed.State = logs.Revoking
	seedGrantRow(t, ctx, r, failed, nil)
	failing := *o
	failing.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) { return false, errors.New("provider unavailable") })
	if confirmed, err := failing.Cleanup(ctx, failed); err != nil || confirmed {
		t.Fatalf("provider failure outcome: %v %v", confirmed, err)
	}
	persistFault := registryTestGrant("persist-read-fault", "alice", "persist-read-fault-subject")
	persistFault.State = logs.Revoking
	seedGrantRow(t, ctx, r, persistFault, nil)
	_, persistErr := faultyOperations(o, "get", operationsCollection, 5).Cleanup(ctx, persistFault)
	expectInjected(t, persistErr)
	cancelled := registryTestGrant("provider-cancelled", "alice", "provider-cancelled-subject")
	cancelled.State = logs.Revoking
	seedGrantRow(t, ctx, r, cancelled, nil)
	cancelCtx, cancelCleanup := context.WithCancel(ctx)
	cancelling := *o
	cancelling.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) { cancelCleanup(); return false, context.Canceled })
	if confirmed, err := cancelling.Cleanup(cancelCtx, cancelled); err != nil || confirmed {
		t.Fatalf("cancelled revocation: %v", err)
	}
	for i, mutate := range []func(*operationRow){func(row *operationRow) { row.RevokingOwner = "other" }, func(row *operationRow) { yes := true; row.RevocationConfirmed = &yes }} {
		g := registryTestGrant(fmt.Sprintf("persist-race-%d", i), "alice", fmt.Sprintf("persist-subject-%d", i))
		g.State = logs.Revoking
		seedGrantRow(t, ctx, r, g, nil)
		racing := *o
		racing.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) { setOperation(t, ctx, o, g, mutate); return false, nil })
		_, err := racing.Cleanup(ctx, g)
		if i == 0 && !errors.Is(err, logs.ErrConflict) {
			t.Fatalf("lost owner: %v", err)
		}
		if i == 1 && err != nil {
			t.Fatalf("already persisted: %v", err)
		}
	}
}

type mutateResultDB struct {
	dal.DB
	once   sync.Once
	change func(record.Record)
}

func (d *mutateResultDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	reader, err := d.DB.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return nil, err
	}
	return &mutateResultReader{RecordsReader: reader, once: &d.once, change: d.change}, nil
}

type mutateResultReader struct {
	dal.RecordsReader
	once   *sync.Once
	change func(record.Record)
}

func (r *mutateResultReader) Next() (record.Record, error) {
	row, err := r.RecordsReader.Next()
	if err == nil && row != nil {
		r.once.Do(func() { r.change(row) })
	}
	return row, err
}
func TestRegistryFirestoreCleanupAndPurgeEdges(t *testing.T) {
	ctx, r, _, o, _ := emulatorAdapters(t)
	now := time.Now()
	if err := r.FinishCleanup(ctx, "missing", "generation", false); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing grant: %v", err)
	}
	active := registryTestGrant("finish-active", "alice", "finish-active-subject")
	seedGrantRow(t, ctx, r, active, nil)
	if err := r.FinishCleanup(ctx, active.ID, active.Generation, false); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("active grant: %v", err)
	}
	g := registryTestGrant("finish-revoking", "alice", "finish-revoking-subject")
	g.State = logs.Revoking
	g.DisconnectAt = now
	seedGrantRow(t, ctx, r, g, nil)
	setOperation(t, ctx, o, g, func(row *operationRow) {
		no := false
		row.Generation = g.Generation
		row.Closed = true
		row.RevocationConfirmed = &no
	})
	if err := r.FinishCleanup(ctx, g.ID, g.Generation, false); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("missing subject reservation: %v", err)
	}
	if err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, subjectCollection, subjectID(g.OAuthProject, g.Subject), subjectRow{g.ID, g.Generation})
	}); err != nil {
		t.Fatal(err)
	}
	expectInjected(t, faultyRegistry(r, "get", userCollection, 1).FinishCleanup(ctx, g.ID, g.Generation, false))
	expectInjected(t, faultyRegistry(r, "set", userCollection, 1).FinishCleanup(ctx, g.ID, g.Generation, false))
	updateRow[userRow](t, ctx, r, userCollection, userID(g.UID), func(row *userRow) { row.GrantIDs = nil })
	if err := r.FinishCleanup(ctx, g.ID, g.Generation, false); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("missing owner index: %v", err)
	}
	updateRow[userRow](t, ctx, r, userCollection, userID(g.UID), func(row *userRow) { row.GrantIDs = []string{g.ID} })
	if err := r.FinishCleanup(ctx, g.ID, g.Generation, false); err != nil {
		t.Fatal(err)
	}
	// A dangling queue is treated as corrupted recovery state, never skipped.
	if err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, cleanupCollection, "0000000000000000001-dangling", cleanupRow{"missing", "generation"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PendingCleanup(ctx, 10); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("dangling cleanup: %v", err)
	}
	if err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, key(cleanupCollection, "0000000000000000001-dangling"))
	}); err != nil {
		t.Fatal(err)
	}
	expiredCompletion := testCompletion("expired-completion", registryTestGrant("expired-completion", "alice", "expired-subject"))
	expiredCompletion.ExpiresAt = now.Add(time.Second)
	if err := r.SaveCompletion(ctx, expiredCompletion); err != nil {
		t.Fatal(err)
	}
	err := faultyRegistry(r, "get", completionCollection, 1).PurgeExpired(ctx, now.Add(2*time.Second), 1)
	expectInjected(t, err)
	if err := r.PurgeExpired(ctx, now.Add(2*time.Second), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ActivateCompletion(ctx, "alice", expiredCompletion.ReceiptHash, expiredCompletion.FinishKeyHash, "isolated-oauth", now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("purged completion: %v", err)
	}
	for i, collection := range []string{pendingCollection, completionCollection} {
		id := fmt.Sprintf("changed-expiry-%d", i)
		if i == 0 {
			p := logs.Pending{StateHash: serviceHash(id), UID: "alice", FinishKeyHash: serviceHash("key", id), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Second)}
			if err := r.SavePending(ctx, p); err != nil {
				t.Fatal(err)
			}
		} else {
			c := testCompletion(id, registryTestGrant(id, "alice", id))
			c.ExpiresAt = now.Add(time.Second)
			if err := r.SaveCompletion(ctx, c); err != nil {
				t.Fatal(err)
			}
		}
		modified := *r
		modified.db = &mutateResultDB{DB: r.db, change: func(row record.Record) {
			if row.Key().Collection() != collection {
				return
			}
			if collection == pendingCollection {
				updateRow[pendingRow](t, ctx, r, collection, row.Key().ID.(string), func(p *pendingRow) { p.ExpiresAt = now.Add(time.Hour) })
			} else {
				updateRow[completionRow](t, ctx, r, collection, row.Key().ID.(string), func(c *completionRow) { c.ExpiresAt = now.Add(time.Hour) })
			}
		}}
		if err := modified.PurgeExpired(ctx, now.Add(2*time.Second), 10); err != nil {
			t.Fatalf("changed expiry %s: %v", collection, err)
		}
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	exp := logs.Pending{StateHash: serviceHash("cancel-expiry"), UID: "alice", FinishKeyHash: serviceHash("cancel-key"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Second)}
	if err := r.SavePending(ctx, exp); err != nil {
		t.Fatal(err)
	}
	cancelled := *r
	cancelled.db = &mutateResultDB{DB: r.db, change: func(record.Record) { cancel() }}
	if err := cancelled.PurgeExpired(cancelCtx, now.Add(2*time.Second), 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled purge: %v", err)
	}
}

type cancelOnQueryCloseDB struct {
	dal.DB
	cancel context.CancelFunc
}

func (d cancelOnQueryCloseDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	reader, err := d.DB.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return nil, err
	}
	return cancelOnCloseReader{RecordsReader: reader, cancel: d.cancel}, nil
}

type cancelOnCloseReader struct {
	dal.RecordsReader
	cancel context.CancelFunc
}

type beforeTransactionDB struct {
	dal.DB
	once   sync.Once
	change func()
}

func (d *beforeTransactionDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	d.once.Do(d.change)
	return d.DB.RunReadwriteTransaction(ctx, worker, opts...)
}

func TestPendingCleanupCursorFaultsAndConcurrentAdvance(t *testing.T) {
	ctx, r, _, _, _ := emulatorAdapters(t)
	g := registryTestGrant("cursor-fault", "alice", "cursor-fault-subject")
	g.State, g.DisconnectAt = logs.Revoking, time.Now()
	seedGrantRow(t, ctx, r, g, nil)
	if err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, cleanupCollection, cleanupID(fromGrant(g)), cleanupRow{GrantID: g.ID, Generation: g.Generation})
	}); err != nil {
		t.Fatal(err)
	}
	expectInjected(t, func() error {
		_, err := faultyRegistry(r, "get", cleanupCursorCollection, 1).PendingCleanup(ctx, 1)
		return err
	}())
	expectInjected(t, func() error {
		_, err := faultyRegistry(r, "get", cleanupCursorCollection, 2).PendingCleanup(ctx, 1)
		return err
	}())
	concurrent := *r
	concurrent.db = &beforeTransactionDB{DB: r.db, change: func() {
		if err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return put(ctx, tx, cleanupCursorCollection, "global", cleanupCursorRow{LastID: "newer-sweep"})
		}); err != nil {
			t.Error(err)
		}
	}}
	if _, err := concurrent.PendingCleanup(ctx, 1); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("lost cursor update: %v", err)
	}
	if err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, cleanupCursorCollection, "global", cleanupCursorRow{LastID: "zzzzzzzzzzzzzz"})
	}); err != nil {
		t.Fatal(err)
	}
	expectInjected(t, func() error { _, err := faultyRegistry(r, "query", "", 2).PendingCleanup(ctx, 1); return err }())
	grants, err := r.PendingCleanup(ctx, 1)
	if err != nil || len(grants) != 1 || grants[0].ID != g.ID {
		t.Fatalf("wrapped cursor: %+v %v", grants, err)
	}
}

func (r cancelOnCloseReader) Close() error { err := r.RecordsReader.Close(); r.cancel(); return err }
func TestRegistryPurgeCancelsAfterQueryBeforeMutation(t *testing.T) {
	ctx, r, _, _, _ := emulatorAdapters(t)
	now := time.Now()
	p := logs.Pending{StateHash: serviceHash("close-cancel"), UID: "alice", FinishKeyHash: serviceHash("close-cancel-key"), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Second)}
	if err := r.SavePending(ctx, p); err != nil {
		t.Fatal(err)
	}
	cancelledCtx, cancel := context.WithCancel(ctx)
	guarded := *r
	guarded.db = cancelOnQueryCloseDB{DB: r.db, cancel: cancel}
	if err := guarded.PurgeExpired(cancelledCtx, now.Add(2*time.Second), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("late cancellation: %v", err)
	}
	if _, err := r.ConsumePending(ctx, p.StateHash, now); err != nil {
		t.Fatalf("cancelled purge mutated row: %v", err)
	}
}

type retryClaimDB struct {
	dal.DB
	transactions int
	afterAbort   func()
}

func (d *retryClaimDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	d.transactions++
	if d.transactions != 2 {
		return d.DB.RunReadwriteTransaction(ctx, worker, opts...)
	}
	_ = d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := worker(ctx, tx); err != nil {
			return err
		}
		return errInjected // Abort after callback staged the owner write.
	}, opts...)
	d.afterAbort()
	return d.DB.RunReadwriteTransaction(ctx, worker, opts...)
}

func TestCleanupTransactionRetryDoesNotReuseAbortedOwner(t *testing.T) {
	ctx, r, _, o, _ := emulatorAdapters(t)
	g := registryTestGrant("retry-owner", "alice", "retry-subject")
	g.State = logs.Revoking
	seedGrantRow(t, ctx, r, g, nil)
	called := false
	probe := *o
	probe.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) { called = true; return false, nil })
	probe.db = &retryClaimDB{DB: o.db, afterAbort: func() {
		setOperation(t, ctx, o, g, func(row *operationRow) { row.RevokingOwner = "other" })
	}}
	if _, err := probe.Cleanup(ctx, g); !errors.Is(err, logs.ErrUnavailable) || called {
		t.Fatalf("aborted ownership was reused: err=%v called=%v", err, called)
	}
}

func TestReconcileQuiescedRequiresAuthoritativeProof(t *testing.T) {
	ctx, r, _, o, _ := emulatorAdapters(t)
	g := registryTestGrant("stranded-lease", "alice", "stranded-subject")
	seedGrantRow(t, ctx, r, g, nil)
	_, release, err := o.Acquire(ctx, g, nil)
	if err != nil {
		t.Fatal(err)
	}
	g.State = logs.Revoking
	updateRow[grantRow](t, ctx, r, grantCollection, grantID(g.ID), func(row *grantRow) { row.State = logs.Revoking })
	shortCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if _, err = o.Cleanup(shortCtx, g); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cleanup must wait for durable lease: %v", err)
	}
	evidence := []byte("operator-stop-receipt")
	if err = o.ReconcileQuiesced(ctx, g, evidence); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("ordinary worker has recovery capability: %v", err)
	}
	denied := QuiescenceVerifierFunc(func(context.Context, logs.Grant, []byte) error { return logs.ErrUnavailable })
	deniedRecovery, err := NewRecoveryOperations(r.db, o.revoker, nil, denied)
	if err != nil {
		t.Fatal(err)
	}
	if err = deniedRecovery.ReconcileQuiesced(ctx, g, evidence); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("unverified proof: %v", err)
	}
	row, _, err := get[operationRow](ctx, o.db, operationsCollection, operationID(g.ID, g.Generation))
	if err != nil || len(row.Leases) != 1 {
		t.Fatalf("rejected proof changed lease: %+v %v", row, err)
	}
	// In production this callback is supplied only after an authenticated operator
	// has stopped and verified every worker that could hold the generation.
	verified := QuiescenceVerifierFunc(func(_ context.Context, got logs.Grant, supplied []byte) error {
		if got.ID != g.ID || got.Generation != g.Generation || string(supplied) != string(evidence) {
			return logs.ErrInvalid
		}
		return nil
	})
	recovery, err := NewRecoveryOperations(r.db, o.revoker, nil, verified)
	if err != nil {
		t.Fatal(err)
	}
	if err = recovery.ReconcileQuiesced(ctx, g, nil); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("missing evidence: %v", err)
	}
	if err = recovery.ReconcileQuiesced(ctx, g, evidence); err != nil {
		t.Fatal(err)
	}
	if confirmed, err := o.Cleanup(ctx, g); err != nil || confirmed {
		t.Fatalf("recovered cleanup: %v %v", confirmed, err)
	}
	release()
	if err := recovery.ReconcileQuiesced(ctx, g, evidence); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("completed operation cannot be reset: %v", err)
	}
}

func TestReconcileQuiescedRejectsStaleOrFaultyState(t *testing.T) {
	ctx, r, _, o, _ := emulatorAdapters(t)
	proof := QuiescenceVerifierFunc(func(context.Context, logs.Grant, []byte) error { return nil })
	recovery, err := NewRecoveryOperations(r.db, o.revoker, nil, proof)
	if err != nil {
		t.Fatal(err)
	}
	evidence := []byte("operator-stop-receipt")
	if err := recovery.ReconcileQuiesced(ctx, logs.Grant{}, evidence); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("invalid grant: %v", err)
	}
	g := registryTestGrant("reconcile-stale", "alice", "reconcile-stale-subject")
	g.State = logs.Revoking
	if err := recovery.ReconcileQuiesced(ctx, g, evidence); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("missing grant: %v", err)
	}
	seedGrantRow(t, ctx, r, g, nil)
	setOperation(t, ctx, o, g, func(row *operationRow) { row.Generation = g.Generation; row.Closed = true })
	expectInjected(t, faultyOperations(recovery, "get", grantCollection, 1).ReconcileQuiesced(ctx, g, evidence))
	expectInjected(t, faultyOperations(recovery, "get", operationsCollection, 2).ReconcileQuiesced(ctx, g, evidence))
	updateRow[grantRow](t, ctx, r, grantCollection, grantID(g.ID), func(row *grantRow) { row.State = logs.Active })
	if err := recovery.ReconcileQuiesced(ctx, g, evidence); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("grant resumed: %v", err)
	}
	updateRow[grantRow](t, ctx, r, grantCollection, grantID(g.ID), func(row *grantRow) { row.State = logs.Revoking })
	stale := g
	stale.Generation = "old-generation"
	if err := recovery.ReconcileQuiesced(ctx, stale, evidence); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("stale generation: %v", err)
	}
	if err := o.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, key(operationsCollection, operationID(g.ID, g.Generation)))
	}); err != nil {
		t.Fatal(err)
	}
	if err := recovery.ReconcileQuiesced(ctx, g, evidence); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("missing fence: %v", err)
	}
	setOperation(t, ctx, o, g, func(row *operationRow) { row.Generation = g.Generation; row.Closed = true })
	expectInjected(t, faultyOperations(recovery, "get", operationsCollection, 1).ReconcileQuiesced(ctx, g, evidence))
	expectInjected(t, faultyOperations(recovery, "set", operationsCollection, 1).ReconcileQuiesced(ctx, g, evidence))
	setOperation(t, ctx, o, g, func(row *operationRow) { row.Closed = false })
	if err := recovery.ReconcileQuiesced(ctx, g, evidence); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("open fence: %v", err)
	}
}

func TestFailedReleaseRemainsFencedUntilVerifiedQuiescence(t *testing.T) {
	ctx, r, _, o, _ := emulatorAdapters(t)
	g := registryTestGrant("failed-release", "alice", "failed-release-subject")
	seedGrantRow(t, ctx, r, g, nil)
	faulty := faultyOperations(o, "set", operationsCollection, 2)
	_, release, err := faulty.Acquire(ctx, g, nil)
	if err != nil {
		t.Fatal(err)
	}
	release() // The injected Set failure prevents the durable lease deletion.
	g.State = logs.Revoking
	updateRow[grantRow](t, ctx, r, grantCollection, grantID(g.ID), func(row *grantRow) { row.State = logs.Revoking })
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := o.Cleanup(short, g); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("failed release unlocked cleanup: %v", err)
	}
	row, ok, err := get[operationRow](ctx, o.db, operationsCollection, operationID(g.ID, g.Generation))
	if err != nil || !ok || len(row.Leases) != 1 {
		t.Fatalf("durable failed release was lost: %+v %v", row, err)
	}
	verifier := QuiescenceVerifierFunc(func(_ context.Context, got logs.Grant, evidence []byte) error {
		if got.ID != g.ID || string(evidence) != "verified-deployment-stop" {
			return logs.ErrUnauthorized
		}
		return nil
	})
	recovery, err := NewRecoveryOperations(r.db, o.revoker, nil, verifier)
	if err != nil {
		t.Fatal(err)
	}
	if err := recovery.ReconcileQuiesced(ctx, g, []byte("verified-deployment-stop")); err != nil {
		t.Fatal(err)
	}
	if confirmed, err := o.Cleanup(ctx, g); err != nil || confirmed {
		t.Fatalf("cleanup after verified stop: %v %v", confirmed, err)
	}
}

func TestDelayedRecoveryCannotClearFreshRevoker(t *testing.T) {
	ctx, r, _, o, _ := emulatorAdapters(t)
	g := registryTestGrant("recovery-version", "alice", "recovery-version-subject")
	g.State = logs.Revoking
	seedGrantRow(t, ctx, r, g, nil)
	setOperation(t, ctx, o, g, func(row *operationRow) {
		row.Generation, row.Closed, row.RevokingOwner = g.Generation, true, "dead-worker"
	})
	evidence := []byte("deployment-stopped")
	entered, resume := make(chan struct{}), make(chan struct{})
	deferredVerifier := QuiescenceVerifierFunc(func(context.Context, logs.Grant, []byte) error {
		close(entered)
		<-resume
		return nil
	})
	delayed, err := NewRecoveryOperations(r.db, o.revoker, nil, deferredVerifier)
	if err != nil {
		t.Fatal(err)
	}
	delayedResult := make(chan error, 1)
	go func() { delayedResult <- delayed.ReconcileQuiesced(ctx, g, evidence) }()
	<-entered // The stale operation version was read before this point.
	immediate, err := NewRecoveryOperations(r.db, o.revoker, nil, QuiescenceVerifierFunc(func(context.Context, logs.Grant, []byte) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	if err := immediate.ReconcileQuiesced(ctx, g, evidence); err != nil {
		t.Fatal(err)
	}
	revokerEntered, finishRevoke := make(chan struct{}), make(chan struct{})
	worker := *o
	worker.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) {
		close(revokerEntered)
		<-finishRevoke
		return true, nil
	})
	workerResult := make(chan error, 1)
	go func() { _, err := worker.Cleanup(ctx, g); workerResult <- err }()
	select {
	case <-revokerEntered:
	case <-time.After(3 * time.Second):
		close(finishRevoke)
		t.Fatal("fresh revoker did not claim")
	}
	claimed, _, err := get[operationRow](ctx, o.db, operationsCollection, operationID(g.ID, g.Generation))
	if err != nil || claimed.RevokingOwner == "" {
		t.Fatalf("missing new owner: %+v %v", claimed, err)
	}
	close(resume)
	if err := <-delayedResult; !errors.Is(err, logs.ErrConflict) {
		close(finishRevoke)
		t.Fatalf("stale proof cleared fresh owner: %v", err)
	}
	still, _, err := get[operationRow](ctx, o.db, operationsCollection, operationID(g.ID, g.Generation))
	if err != nil || still.RevokingOwner != claimed.RevokingOwner || still.Version != claimed.Version {
		close(finishRevoke)
		t.Fatalf("new revoker was changed: %+v %v", still, err)
	}
	close(finishRevoke)
	if err := <-workerResult; err != nil {
		t.Fatal(err)
	}
}

// Cancellation occurs after the durable claim, before its verification read.
type cancelAfterClaimDB struct {
	dal.DB
	transactions int
	cancel       context.CancelFunc
}

func (d *cancelAfterClaimDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	err := d.DB.RunReadwriteTransaction(ctx, worker, opts...)
	d.transactions++
	if err == nil && d.transactions == 2 {
		d.cancel()
	}
	return err
}

func TestCleanupCancellationAfterClaimFinalizesReturnedOutcome(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		t.Run(fmt.Sprint(confirmed), func(t *testing.T) {
			ctx, r, _, o, retry := emulatorAdapters(t)
			g := registryTestGrant("cancel-after-claim", "alice", "cancel-after-claim-subject")
			g.State = logs.Revoking
			seedGrantRow(t, ctx, r, g, nil)
			caller, cancel := context.WithCancel(ctx)
			defer cancel()
			worker := *o
			worker.db = &cancelAfterClaimDB{DB: o.db, cancel: cancel}
			calls := 0
			worker.revoker = RevokeFunc(func(providerCtx context.Context, _ logs.Grant) (bool, error) {
				calls++
				if !errors.Is(providerCtx.Err(), context.Canceled) {
					t.Errorf("provider must see cancellation: %v", providerCtx.Err())
				}
				if !confirmed {
					return true, context.Canceled
				}
				return true, nil
			})
			got, err := worker.Cleanup(caller, g)
			if err != nil || got != confirmed || calls != 1 {
				t.Fatalf("outcome %v calls %d: %v", got, calls, err)
			}
			row, _, err := get[operationRow](ctx, o.db, operationsCollection, operationID(g.ID, g.Generation))
			if err != nil || row.RevokingOwner != "" || row.RevocationConfirmed == nil || *row.RevocationConfirmed != confirmed {
				t.Fatalf("durable outcome %+v: %v", row, err)
			}
			retry.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) {
				t.Error("completed provider called again")
				return false, nil
			})
			if got, err := retry.Cleanup(ctx, g); err != nil || got != confirmed {
				t.Fatalf("retry %v: %v", got, err)
			}
		})
	}
}

func TestCleanupCanceledProviderStaysFencedUntilReturn(t *testing.T) {
	ctx, r, _, o, retry := emulatorAdapters(t)
	g := registryTestGrant("ignores-cancellation", "alice", "ignores-cancellation-subject")
	g.State = logs.Revoking
	seedGrantRow(t, ctx, r, g, nil)
	caller, cancel := context.WithCancel(ctx)
	defer cancel()
	entered, finish := make(chan struct{}), make(chan struct{})
	worker := *o
	worker.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) { close(entered); <-finish; return true, nil })
	result := make(chan error, 1)
	go func() {
		confirmed, err := worker.Cleanup(caller, g)
		if err == nil && !confirmed {
			err = errors.New("lost confirmed outcome")
		}
		result <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	// A diagnostic deadline in the past never authorizes taking over a live call.
	setOperation(t, ctx, o, g, func(row *operationRow) { row.RevokingUntil = time.Now().Add(-time.Hour) })
	retry.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) {
		t.Error("overlapping provider call")
		return false, nil
	})
	_, err := retry.Cleanup(ctx, g)
	if !errors.Is(err, logs.ErrUnavailable) {
		close(finish)
		t.Fatalf("live owner reused: %v", err)
	}
	row, _, err := get[operationRow](ctx, o.db, operationsCollection, operationID(g.ID, g.Generation))
	if err != nil || row.RevokingOwner == "" || row.RevocationConfirmed != nil {
		close(finish)
		t.Fatalf("live owner lost: %+v %v", row, err)
	}
	close(finish)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if confirmed, err := retry.Cleanup(ctx, g); err != nil || !confirmed {
		t.Fatalf("persisted result: %v %v", confirmed, err)
	}
}

func TestCleanupCanceledFinalizationFailureNeedsVerifiedRecovery(t *testing.T) {
	ctx, r, _, o, retry := emulatorAdapters(t)
	g := registryTestGrant("canceled-write-failure", "alice", "canceled-write-failure-subject")
	g.State = logs.Revoking
	seedGrantRow(t, ctx, r, g, nil)
	caller, cancel := context.WithCancel(ctx)
	defer cancel()
	worker := faultyOperations(o, "set", operationsCollection, 3)
	worker.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) { cancel(); return true, nil })
	_, err := worker.Cleanup(caller, g)
	expectInjected(t, err)
	row, _, err := get[operationRow](ctx, o.db, operationsCollection, operationID(g.ID, g.Generation))
	if err != nil || row.RevokingOwner == "" || row.RevocationConfirmed != nil {
		t.Fatalf("failed finalization lost fence: %+v %v", row, err)
	}
	if _, err := retry.Cleanup(ctx, g); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("unverified retry: %v", err)
	}
	recovery, err := NewRecoveryOperations(r.db, o.revoker, nil, QuiescenceVerifierFunc(func(_ context.Context, got logs.Grant, evidence []byte) error {
		if got.Generation != g.Generation || string(evidence) != "verified-worker-stop" {
			return logs.ErrUnauthorized
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := recovery.ReconcileQuiesced(ctx, g, []byte("unverified")); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("bad proof: %v", err)
	}
	if err := recovery.ReconcileQuiesced(ctx, g, []byte("verified-worker-stop")); err != nil {
		t.Fatal(err)
	}
	if confirmed, err := retry.Cleanup(ctx, g); err != nil || confirmed {
		t.Fatalf("recovered unconfirmed outcome: %v %v", confirmed, err)
	}
}
