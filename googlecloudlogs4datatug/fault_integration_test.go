//go:build integration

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

var injected = errors.New("injected Firestore failure")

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
		return injected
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
		return nil, injected
	}
	return f.DB.ExecuteQueryToRecordsReader(ctx, q)
}

type faultTx struct {
	dal.ReadwriteTransaction
	rule *faultRule
}

func (f faultTx) Get(ctx context.Context, r record.Record) error {
	if f.rule.hit("get", r.Key().Collection()) {
		return injected
	}
	return f.ReadwriteTransaction.Get(ctx, r)
}
func (f faultTx) Set(ctx context.Context, r record.Record) error {
	if f.rule.hit("set", r.Key().Collection()) {
		return injected
	}
	return f.ReadwriteTransaction.Set(ctx, r)
}
func (f faultTx) Insert(ctx context.Context, r record.Record, opts ...dal.InsertOption) error {
	if f.rule.hit("insert", r.Key().Collection()) {
		return injected
	}
	return f.ReadwriteTransaction.Insert(ctx, r, opts...)
}
func (f faultTx) Delete(ctx context.Context, k *record.Key) error {
	if f.rule.hit("delete", k.Collection()) {
		return injected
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
	if !errors.Is(err, injected) {
		t.Fatalf("wanted injected storage failure, got %v", err)
	}
}

func TestRegistryFirestoreStorageFailures(t *testing.T) {
	ctx, r, _, o, _ := emulatorAdapters(t)
	now := time.Now()
	p := logs.Pending{StateHash: digest("fault-state"), UID: "alice", FinishKeyHash: digest("fault-key"), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Minute)}
	expectInjected(t, faultyRegistry(r, "insert", pendingCollection, 1).SavePending(ctx, p))
	if err := r.SavePending(ctx, p); err != nil {
		t.Fatal(err)
	}
	_, err := faultyRegistry(r, "get", pendingCollection, 1).ConsumePending(ctx, p.StateHash, now)
	expectInjected(t, err)
	_, err = faultyRegistry(r, "delete", pendingCollection, 1).ConsumePending(ctx, p.StateHash, now)
	expectInjected(t, err)
	c := testCompletion("fault-grant", testGrant("fault-grant", "alice", "fault-subject"))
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
	exp := logs.Pending{StateHash: digest("fault-expiry"), UID: "alice", FinishKeyHash: digest("fault-expiry-key"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Second)}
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
		if err := put(ctx, tx, grantCollection, grantID(g.ID), fromGrant(g)); err != nil {
			return err
		}
		u := userRow{GrantIDs: []string{g.ID}, Connections: map[string]connectionRow{}}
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
		g := testGrant(fmt.Sprintf("op-acquire-%d", i), "alice", fmt.Sprintf("subject-%d", i))
		c := logs.Connection{ID: "view", UID: g.UID, GrantID: g.ID, Generation: g.Generation, Project: "project-abc", View: "projects/project-abc/locations/global/buckets/_Default/views/_AllLogs", Active: true}
		seedGrantRow(t, ctx, r, g, &c)
		_, _, err := faultyOperations(o, fault.method, fault.collection, 1).Acquire(ctx, g, &c)
		expectInjected(t, err)
	}
	for i, fault := range []struct {
		method, collection string
		nth                int
	}{{"get", grantCollection, 1}, {"get", operationsCollection, 1}, {"set", operationsCollection, 1}, {"get", operationsCollection, 2}, {"get", operationsCollection, 3}, {"set", operationsCollection, 2}, {"get", operationsCollection, 4}, {"set", operationsCollection, 3}} {
		g := testGrant(fmt.Sprintf("op-cleanup-%d", i), "alice", fmt.Sprintf("subject-%d", i))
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
	active := testGrant("negative-active", "alice", "negative-active-subject")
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

	revoking := testGrant("negative-revoking", "alice", "negative-revoking-subject")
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
		{"other-owner", func(row *operationRow) { row.RevokingOwner = "other"; row.RevokingUntil = time.Now().Add(time.Minute) }, logs.ErrUnavailable},
	} {
		g := testGrant(fmt.Sprintf("claim-race-%d", i), "alice", fmt.Sprintf("claim-subject-%d", i))
		g.State = logs.Revoking
		seedGrantRow(t, ctx, r, g, nil)
		race := *o
		race.db = &mutateAfterDirectGetDB{DB: o.db, change: func() { setOperation(t, ctx, o, g, scenario.change) }}
		if _, err := race.Cleanup(ctx, g); !errors.Is(err, scenario.want) {
			t.Errorf("%s: %v", scenario.name, err)
		}
	}
	// Provider failure is recorded as the unconfirmed terminal outcome.
	failed := testGrant("provider-failed", "alice", "provider-failed-subject")
	failed.State = logs.Revoking
	seedGrantRow(t, ctx, r, failed, nil)
	failing := *o
	failing.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) { return false, errors.New("provider unavailable") })
	if confirmed, err := failing.Cleanup(ctx, failed); err != nil || confirmed {
		t.Fatalf("provider failure outcome: %v %v", confirmed, err)
	}
	cancelled := testGrant("provider-cancelled", "alice", "provider-cancelled-subject")
	cancelled.State = logs.Revoking
	seedGrantRow(t, ctx, r, cancelled, nil)
	cancelCtx, cancelCleanup := context.WithCancel(ctx)
	cancelling := *o
	cancelling.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) { cancelCleanup(); return false, context.Canceled })
	if _, err := cancelling.Cleanup(cancelCtx, cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled revocation: %v", err)
	}
	for i, mutate := range []func(*operationRow){func(row *operationRow) { row.RevokingOwner = "other" }, func(row *operationRow) { yes := true; row.RevocationConfirmed = &yes }} {
		g := testGrant(fmt.Sprintf("persist-race-%d", i), "alice", fmt.Sprintf("persist-subject-%d", i))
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
	active := testGrant("finish-active", "alice", "finish-active-subject")
	seedGrantRow(t, ctx, r, active, nil)
	if err := r.FinishCleanup(ctx, active.ID, active.Generation, false); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("active grant: %v", err)
	}
	g := testGrant("finish-revoking", "alice", "finish-revoking-subject")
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
	expiredCompletion := testCompletion("expired-completion", testGrant("expired-completion", "alice", "expired-subject"))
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
			p := logs.Pending{StateHash: digest(id), UID: "alice", FinishKeyHash: digest("key", id), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Second)}
			if err := r.SavePending(ctx, p); err != nil {
				t.Fatal(err)
			}
		} else {
			c := testCompletion(id, testGrant(id, "alice", id))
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
	exp := logs.Pending{StateHash: digest("cancel-expiry"), UID: "alice", FinishKeyHash: digest("cancel-key"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Second)}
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

func (r cancelOnCloseReader) Close() error { err := r.RecordsReader.Close(); r.cancel(); return err }
func TestRegistryPurgeCancelsAfterQueryBeforeMutation(t *testing.T) {
	ctx, r, _, _, _ := emulatorAdapters(t)
	now := time.Now()
	p := logs.Pending{StateHash: digest("close-cancel"), UID: "alice", FinishKeyHash: digest("close-cancel-key"), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Second)}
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
