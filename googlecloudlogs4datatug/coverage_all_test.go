package googlecloudlogs4datatug

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

type testHookDB struct {
	*memoryDB
	beforeGet   func(r record.Record) error
	beforeSet   func(r record.Record) error
	beforeDel   func(k *record.Key) error
	beforeQuery func(q dal.Query) error
	beforeTx    func() error
}

func (h *testHookDB) Get(ctx context.Context, r record.Record) error {
	if h.beforeGet != nil {
		if err := h.beforeGet(r); err != nil {
			return err
		}
	}
	return h.memoryDB.Get(ctx, r)
}

func (h *testHookDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if h.beforeQuery != nil {
		if err := h.beforeQuery(q); err != nil {
			return nil, err
		}
	}
	return h.memoryDB.ExecuteQueryToRecordsReader(ctx, q)
}

func (h *testHookDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	if h.beforeTx != nil {
		if err := h.beforeTx(); err != nil {
			return err
		}
	}
	return h.memoryDB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &testHookTx{ReadwriteTransaction: tx, hook: h})
	}, opts...)
}

type testHookTx struct {
	dal.ReadwriteTransaction
	hook *testHookDB
}

func (t *testHookTx) Get(ctx context.Context, r record.Record) error {
	if t.hook.beforeGet != nil {
		if err := t.hook.beforeGet(r); err != nil {
			return err
		}
	}
	return t.ReadwriteTransaction.Get(ctx, r)
}

func (t *testHookTx) Set(ctx context.Context, r record.Record) error {
	if t.hook.beforeSet != nil {
		if err := t.hook.beforeSet(r); err != nil {
			return err
		}
	}
	return t.ReadwriteTransaction.Set(ctx, r)
}

func (t *testHookTx) Delete(ctx context.Context, k *record.Key) error {
	if t.hook.beforeDel != nil {
		if err := t.hook.beforeDel(k); err != nil {
			return err
		}
	}
	return t.ReadwriteTransaction.Delete(ctx, k)
}

func newHookDB() *testHookDB {
	return &testHookDB{memoryDB: newMemoryDB()}
}

func TestActivationLifecycleFull(t *testing.T) {
	ctx := context.Background()
	db := newHookDB()
	reg, err := NewRegistry(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}

	var revokes atomic.Int32
	service, _ := activationTestService(t, reg, &revokes)

	// NewActivationLifecycle validation
	if _, err := NewActivationLifecycle(nil, reg); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	if _, err := NewActivationLifecycle(service, nil); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	lifecycle, err := NewActivationLifecycle(service, reg)
	if err != nil {
		t.Fatal(err)
	}

	// Status validation
	if _, err := lifecycle.Status(ctx, ""); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	st, err := lifecycle.Status(ctx, "nonexistent")
	if err != nil || st.Initialized || !st.Paused || st.Epoch != 0 {
		t.Fatalf("unexpected uninitialized status: %+v, %v", st, err)
	}

	// changeActivation validations
	if _, err := reg.changeActivation(ctx, "", 0, true); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("empty uid want ErrInvalid, got %v", err)
	}
	if _, err := reg.changeActivation(ctx, "alice", 0, false); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("expected 0 resume want ErrInvalid, got %v", err)
	}
	if _, err := reg.changeActivation(ctx, "alice", maxActivationEpoch+1, true); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("expected > maxActivationEpoch want ErrInvalid, got %v", err)
	}

	// get error in changeActivation
	db.beforeGet = func(r record.Record) error {
		return errors.New("db read fail")
	}
	if _, err := reg.changeActivation(ctx, "alice", 0, true); err == nil {
		t.Fatal("expected get error")
	}
	db.beforeGet = nil

	// Initial pause: expected=0, pause=true
	st, err = lifecycle.Pause(ctx, "alice", 0)
	if err != nil || !st.Initialized || !st.Paused || st.Epoch != 1 {
		t.Fatalf("initial pause failed: %+v, %v", st, err)
	}

	// Stale expected CAS
	if _, err := lifecycle.Pause(ctx, "alice", 0); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("stale expected want ErrConflict, got %v", err)
	}

	// Same-state no-op: pause when already paused
	st2, err := lifecycle.Pause(ctx, "alice", 1)
	if err != nil || st2 != st {
		t.Fatalf("same-state pause failed: %+v, %v", st2, err)
	}

	// Resume: pause=false
	st, err = lifecycle.Resume(ctx, "alice", 1)
	if err != nil || !st.Initialized || st.Paused || st.Epoch != 2 {
		t.Fatalf("resume failed: %+v, %v", st, err)
	}

	// Epoch overflow check at maxActivationEpoch
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		row.ActivationEpoch = maxActivationEpoch
		row.ActivationPaused = false
		return put(ctx, tx, userCollection, userID("alice"), row)
	})
	if _, err := lifecycle.Pause(ctx, "alice", uint64(maxActivationEpoch)); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("maxActivationEpoch want ErrUnavailable, got %v", err)
	}

	// put error in changeActivation
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		row.ActivationEpoch = 10
		row.ActivationPaused = true
		return put(ctx, tx, userCollection, userID("alice"), row)
	})
	db.beforeSet = func(r record.Record) error {
		return errors.New("db write fail")
	}
	if _, err := lifecycle.Resume(ctx, "alice", 10); err == nil {
		t.Fatal("expected put error")
	}
	db.beforeSet = nil

	// purgeUnclaimed validations
	if _, err := reg.purgeUnclaimed(ctx, "", 10, 5); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("empty uid want ErrInvalid, got %v", err)
	}
	if _, err := reg.purgeUnclaimed(ctx, "alice", 0, 5); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("0 expected want ErrInvalid, got %v", err)
	}
	if _, err := reg.purgeUnclaimed(ctx, "alice", 10, 0); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("0 limit want ErrInvalid, got %v", err)
	}
	if _, err := reg.purgeUnclaimed(ctx, "alice", 10, 11); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("11 limit want ErrInvalid, got %v", err)
	}

	// purgeUnclaimed with pending and completion rows
	now := time.Now()
	p := logs.Pending{StateHash: serviceHash("p1"), UID: "alice", FinishKeyHash: serviceHash("f1"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Minute)}
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, pendingCollection, p.StateHash, pendingRow{UID: p.UID, Secret: []byte("sec"), ExpiresAt: p.ExpiresAt, FinishKeyHash: p.FinishKeyHash})
	})
	c := logs.Completion{ReceiptHash: serviceHash("r1"), FinishKeyHash: p.FinishKeyHash, Grant: logs.Grant{ID: "g1", UID: "alice"}, ExpiresAt: now.Add(time.Minute), ActivationEpoch: 10}
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, completionCollection, c.ReceiptHash, completionRow{Grant: fromGrant(c.Grant), ExpiresAt: c.ExpiresAt, FinishKeyHash: c.FinishKeyHash, ActivationEpoch: 10})
	})

	// Query error in purgeUnclaimed
	db.beforeQuery = func(q dal.Query) error { return errors.New("query fail") }
	if _, err := reg.purgeUnclaimed(ctx, "alice", 10, 5); err == nil {
		t.Fatal("expected query error")
	}
	db.beforeQuery = nil

	// Success purgeUnclaimed
	purged, err := reg.purgeUnclaimed(ctx, "alice", 10, 5)
	if err != nil || purged != 2 {
		t.Fatalf("purgeUnclaimed want 2, got %d, err=%v", purged, err)
	}

	// Context cancel in purgeUnclaimed
	cancCtx, cancel := context.WithCancel(ctx)
	cancel()
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, pendingCollection, serviceHash("p2"), pendingRow{UID: "alice"})
	})
	if _, err := reg.purgeUnclaimed(cancCtx, "alice", 10, 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx want Canceled, got %v", err)
	}

	// User state mismatch during purgeUnclaimed transaction
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		row.ActivationPaused = false
		return put(ctx, tx, userCollection, userID("alice"), row)
	})
	if _, err := reg.purgeUnclaimed(ctx, "alice", 10, 5); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("user not paused want ErrConflict, got %v", err)
	}

	// Reset user to paused epoch 10
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		row.ActivationPaused = true
		row.ActivationEpoch = 10
		return put(ctx, tx, userCollection, userID("alice"), row)
	})

	// activationInventory checks
	if _, _, err := reg.activationInventory(ctx, "alice", 0); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("expected 0 want ErrConflict, got %v", err)
	}
	if _, _, err := reg.activationInventory(ctx, "alice", 999); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("epoch mismatch want ErrConflict, got %v", err)
	}

	// grant in user.GrantIDs but missing from store -> ErrUnavailable
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		row.GrantIDs = []string{"ghost-grant"}
		return put(ctx, tx, userCollection, userID("alice"), row)
	})
	if _, _, err := reg.activationInventory(ctx, "alice", 10); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("missing grant want ErrUnavailable, got %v", err)
	}

	// grant state invalid -> ErrUnavailable
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, grantCollection, grantID("ghost-grant"), grantRow{ID: "ghost-grant", UID: "alice", State: "invalid-state"})
	})
	if _, _, err := reg.activationInventory(ctx, "alice", 10); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("invalid grant state want ErrUnavailable, got %v", err)
	}

	// grant active and revoking
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		row.GrantIDs = []string{"g-active", "g-revoking"}
		_ = put(ctx, tx, userCollection, userID("alice"), row)
		_ = put(ctx, tx, grantCollection, grantID("g-active"), grantRow{ID: "g-active", UID: "alice", Generation: "gen-act", OAuthProject: "proj", Subject: "sub-act", State: logs.Active})
		_ = put(ctx, tx, subjectCollection, subjectID("proj", "sub-act"), subjectRow{GrantID: "g-active", Generation: "gen-act"})
		_ = put(ctx, tx, grantCollection, grantID("g-revoking"), grantRow{ID: "g-revoking", UID: "alice", Generation: "gen-rev", OAuthProject: "proj", Subject: "sub-rev", State: logs.Revoking})
		return put(ctx, tx, subjectCollection, subjectID("proj", "sub-rev"), subjectRow{GrantID: "g-revoking", Generation: "gen-rev"})
	})
	inv, grants, err := reg.activationInventory(ctx, "alice", 10)
	if err != nil || inv.ActiveGrants != 1 || inv.RevokingGrants != 1 || len(grants) != 1 {
		t.Fatalf("inventory mismatch: %+v, grants=%+v, err=%v", inv, grants, err)
	}

	// Reconcile validations
	if _, err := lifecycle.Reconcile(ctx, "", 10, 5); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("empty uid want ErrInvalid, got %v", err)
	}
	if _, err := lifecycle.Reconcile(ctx, "alice", 0, 5); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("0 expected want ErrInvalid, got %v", err)
	}
	if _, err := lifecycle.Reconcile(ctx, "alice", 10, 0); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("0 limit want ErrInvalid, got %v", err)
	}
	if _, err := lifecycle.Reconcile(ctx, "alice", 10, 11); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("11 limit want ErrInvalid, got %v", err)
	}

	// Reconcile success with revoking grant cleanup
	// Empty out active grant so reconciliation can reach DurableReconciled
	_ = reg.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		row.GrantIDs = []string{"g-revoking"}
		_ = put(ctx, tx, userCollection, userID("alice"), row)
		_ = tx.Delete(ctx, key(grantCollection, grantID("g-active")))
		_ = tx.Delete(ctx, key(pendingCollection, serviceHash("p2")))
		return nil
	})
	res, err := lifecycle.Reconcile(ctx, "alice", 10, 5)
	if err != nil {
		t.Fatalf("Reconcile failed: %v (res=%+v)", err, res)
	}
	if !res.DurableReconciled {
		t.Fatalf("expected DurableReconciled, got %+v", res)
	}

	// currentResult fallback
	cr := lifecycle.currentResult(ctx, "alice", 999)
	if cr.Status.Epoch != 10 {
		t.Fatalf("expected status epoch 10 from currentResult fallback, got %+v", cr)
	}
	crEmpty := lifecycle.currentResult(ctx, "", 999)
	if crEmpty.Status.Epoch != 0 {
		t.Fatalf("expected empty status from currentResult, got %+v", crEmpty)
	}
}

func TestOperationsFullCoverage(t *testing.T) {
	ctx := context.Background()
	db := newHookDB()
	reg, err := NewRegistry(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	openActivationForTest(t, ctx, reg, "alice")

	g := logs.Grant{ID: "g-op", UID: "alice", Generation: "gen-1", State: logs.Active, Ciphertext: []byte{1, 2, 3}, CreatedAt: now}
	connRow := connectionRow{ID: "c-op", UID: "alice", GrantID: g.ID, Generation: g.Generation, Project: "my-project", View: "projects/my-project/locations/global/buckets/_Default/views/app", Active: true}
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		u.GrantIDs = []string{g.ID}
		u.Connections = map[string]connectionRow{"c-op": connRow}
		_ = put(ctx, tx, userCollection, userID("alice"), u)
		return put(ctx, tx, grantCollection, grantID(g.ID), fromGrant(g))
	})

	revoker := RevokeFunc(func(context.Context, logs.Grant) (bool, error) { return true, nil })
	ops, err := NewOperations(db, revoker, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Acquire validation: connection field invalid
	badConn := logs.Connection{ID: "c-op", UID: "wrong-user"}
	if _, _, err := ops.Acquire(ctx, g, &badConn); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("UID mismatch want ErrNotFound, got %v", err)
	}
	badConn = logs.Connection{ID: "c-op", UID: "alice", GrantID: "wrong-g"}
	if _, _, err := ops.Acquire(ctx, g, &badConn); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("GrantID mismatch want ErrNotFound, got %v", err)
	}
	badConn = logs.Connection{ID: "c-op", UID: "alice", GrantID: g.ID, Generation: "wrong-gen"}
	if _, _, err := ops.Acquire(ctx, g, &badConn); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("Gen mismatch want ErrNotFound, got %v", err)
	}
	badConn = logs.Connection{ID: "c-op", UID: "alice", GrantID: g.ID, Generation: g.Generation, Active: false}
	if _, _, err := ops.Acquire(ctx, g, &badConn); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("Active false want ErrNotFound, got %v", err)
	}
	badConn = logs.Connection{ID: "c-op", UID: "alice", GrantID: g.ID, Generation: g.Generation, Active: true, View: "invalid-view"}
	if _, _, err := ops.Acquire(ctx, g, &badConn); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("Invalid view want ErrNotFound, got %v", err)
	}

	// Grant not found in store
	badG := g
	badG.ID = "nonexistent"
	if _, _, err := ops.Acquire(ctx, badG, nil); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing grant want ErrNotFound, got %v", err)
	}

	// Grant generation or state mismatch
	badG = g
	badG.Generation = "wrong-gen"
	if _, _, err := ops.Acquire(ctx, badG, nil); !errors.Is(err, logs.ErrExpired) {
		t.Fatalf("gen mismatch want ErrExpired, got %v", err)
	}

	// Valid Acquire with connection
	validConn := logs.Connection{ID: "c-op", UID: "alice", GrantID: g.ID, Generation: g.Generation, Project: "my-project", View: "projects/my-project/locations/global/buckets/_Default/views/app", Active: true}
	leasedCtx, release, err := ops.Acquire(ctx, g, &validConn)
	if err != nil {
		t.Fatal(err)
	}
	if leasedCtx == nil || release == nil {
		t.Fatal("expected leased ctx and release")
	}

	// Release called multiple times is safe
	release()
	release()

	// Operation row closed or generation mismatch check
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		opID := operationID(g.ID, g.Generation)
		row, _, _ := get[operationRow](ctx, tx, operationsCollection, opID)
		row.Closed = true
		return putOperation(ctx, tx, opID, row)
	})
	if _, _, err := ops.Acquire(ctx, g, nil); !errors.Is(err, logs.ErrExpired) {
		t.Fatalf("closed operation want ErrExpired, got %v", err)
	}

	// Cleanup validation
	if _, err := ops.Cleanup(ctx, logs.Grant{State: logs.Active}); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("active grant cleanup want ErrConflict, got %v", err)
	}

	// Set grant to Revoking
	revokingG := g
	revokingG.State = logs.Revoking
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, grantCollection, grantID(revokingG.ID), fromGrant(revokingG))
	})

	// Successful cleanup
	confirmed, err := ops.Cleanup(ctx, revokingG)
	if err != nil || !confirmed {
		t.Fatalf("cleanup failed: %v, %v", confirmed, err)
	}

	// Calling Cleanup again returns cached RevocationConfirmed
	confirmed2, err := ops.Cleanup(ctx, revokingG)
	if err != nil || !confirmed2 {
		t.Fatalf("cached cleanup failed: %v, %v", confirmed2, err)
	}

	// Cleanup when revoker fails using separate grant
	revokingG2 := g
	revokingG2.ID = "g-op-fail"
	revokingG2.State = logs.Revoking
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, grantCollection, grantID(revokingG2.ID), fromGrant(revokingG2))
	})
	failingOps, _ := NewOperations(db, RevokeFunc(func(context.Context, logs.Grant) (bool, error) {
		return false, errors.New("provider revoke failed")
	}), nil)
	if conf, err := failingOps.Cleanup(ctx, revokingG2); err != nil || conf {
		t.Fatalf("expected unconfirmed outcome, got %v, %v", conf, err)
	}

	// ReconcileQuiesced tests
	// Missing recovery verifier -> ErrInvalid
	if err := ops.ReconcileQuiesced(ctx, revokingG, []byte("proof")); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("nil recovery want ErrInvalid, got %v", err)
	}

	recoveryOps, err := NewRecoveryOperations(db, revoker, nil, QuiescenceVerifierFunc(func(ctx context.Context, got logs.Grant, evidence []byte) error {
		if string(evidence) == "bad-proof" {
			return errors.New("invalid proof")
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}

	// Empty evidence -> ErrInvalid
	if err := recoveryOps.ReconcileQuiesced(ctx, revokingG, nil); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("nil evidence want ErrInvalid, got %v", err)
	}
	// Invalid grant -> ErrInvalid
	if err := recoveryOps.ReconcileQuiesced(ctx, logs.Grant{State: logs.Active}, []byte("proof")); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("active grant want ErrInvalid, got %v", err)
	}

	// Snapshot check: if RevocationConfirmed is already set, ReconcileQuiesced returns ErrConflict
	if err := recoveryOps.ReconcileQuiesced(ctx, revokingG, []byte("proof")); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("already confirmed want ErrConflict, got %v", err)
	}

	// Reset operation row to Closed=true, RevocationConfirmed=nil, with a lease
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		opID := operationID(revokingG.ID, revokingG.Generation)
		row, _, _ := get[operationRow](ctx, tx, operationsCollection, opID)
		row.RevocationConfirmed = nil
		row.Leases = map[string]time.Time{"lease-1": time.Now().Add(time.Hour)}
		row.RevokingOwner = "worker-1"
		row.RevokingUntil = time.Now().Add(time.Hour)
		row.Closed = true
		return putOperation(ctx, tx, opID, row)
	})

	// Verifier fails
	if err := recoveryOps.ReconcileQuiesced(ctx, revokingG, []byte("bad-proof")); err == nil {
		t.Fatal("expected verifier error")
	}

	// Success ReconcileQuiesced
	if err := recoveryOps.ReconcileQuiesced(ctx, revokingG, []byte("good-proof")); err != nil {
		t.Fatalf("ReconcileQuiesced failed: %v", err)
	}

	// Verify leases were cleared
	opRow, _, _ := get[operationRow](ctx, db, operationsCollection, operationID(revokingG.ID, revokingG.Generation))
	if len(opRow.Leases) != 0 || opRow.RevokingOwner != "" {
		t.Fatalf("leases not cleared: %+v", opRow)
	}
}

func TestRegistryFullCoverage(t *testing.T) {
	ctx := context.Background()
	db := newHookDB()
	reg, err := NewRegistry(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	openActivationForTest(t, ctx, reg, "alice")

	// SavePending validation errors
	pBad := logs.Pending{StateHash: "short", UID: "alice", FinishKeyHash: serviceHash("f"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Minute)}
	if err := reg.SavePending(ctx, pBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("bad stateHash want ErrInvalid, got %v", err)
	}
	pBad.StateHash = serviceHash("s")
	pBad.FinishKeyHash = "short"
	if err := reg.SavePending(ctx, pBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("bad finishKeyHash want ErrInvalid, got %v", err)
	}
	pBad.FinishKeyHash = serviceHash("f")
	pBad.Verifier = ""
	if err := reg.SavePending(ctx, pBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("empty verifier want ErrInvalid, got %v", err)
	}
	pBad.Verifier = "v"
	pBad.Nonce = ""
	if err := reg.SavePending(ctx, pBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("empty nonce want ErrInvalid, got %v", err)
	}
	pBad.Nonce = "n"
	pBad.ExpiresAt = time.Time{}
	if err := reg.SavePending(ctx, pBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("zero expiresAt want ErrInvalid, got %v", err)
	}

	// Valid SavePending & ConsumePending
	pGood := logs.Pending{StateHash: serviceHash("s-good"), UID: "alice", FinishKeyHash: serviceHash("f-good"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Minute)}
	if err := reg.SavePending(ctx, pGood); err != nil {
		t.Fatal(err)
	}
	// Save duplicate pending -> ErrRecordExists
	if err := reg.SavePending(ctx, pGood); !errors.Is(err, record.ErrRecordExists) {
		t.Fatalf("duplicate pending want ErrRecordExists, got %v", err)
	}

	// ConsumePending with invalid hash
	if _, err := reg.ConsumePending(ctx, "short", now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("short hash want ErrUnauthorized, got %v", err)
	}

	// ConsumePending after expired
	if _, err := reg.ConsumePending(ctx, pGood.StateHash, now.Add(2*time.Minute)); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("expired pending want ErrUnauthorized, got %v", err)
	}

	// Corrupt sealed pending payload
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, pendingCollection, pGood.StateHash, pendingRow{UID: "alice", Secret: []byte("corrupt-data")})
	})
	if _, err := reg.ConsumePending(ctx, pGood.StateHash, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("corrupted pending want ErrUnauthorized, got %v", err)
	}

	// SaveCompletion validation errors
	g := logs.Grant{ID: "g-test", UID: "alice", OAuthProject: "proj", Subject: "sub-1", Generation: "gen-1", State: logs.Active, Ciphertext: []byte{1, 2}, CreatedAt: now}
	cBad := logs.Completion{ReceiptHash: "short", FinishKeyHash: serviceHash("f"), Grant: g, ExpiresAt: now.Add(time.Minute), ActivationEpoch: 2}
	if err := reg.SaveCompletion(ctx, cBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("bad receiptHash want ErrInvalid, got %v", err)
	}
	cBad.ReceiptHash = serviceHash("r")
	cBad.FinishKeyHash = "short"
	if err := reg.SaveCompletion(ctx, cBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("bad finishKeyHash want ErrInvalid, got %v", err)
	}
	cBad.FinishKeyHash = serviceHash("f")
	cBad.Grant.ID = ""
	if err := reg.SaveCompletion(ctx, cBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("empty grant id want ErrInvalid, got %v", err)
	}
	cBad.Grant.ID = "g"
	cBad.Grant.Generation = ""
	if err := reg.SaveCompletion(ctx, cBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("empty generation want ErrInvalid, got %v", err)
	}
	cBad.Grant.Generation = "gen"
	cBad.Grant.State = logs.Revoking
	if err := reg.SaveCompletion(ctx, cBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("state not active want ErrInvalid, got %v", err)
	}
	cBad.Grant.State = logs.Active
	cBad.Grant.Ciphertext = nil
	if err := reg.SaveCompletion(ctx, cBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("nil ciphertext want ErrInvalid, got %v", err)
	}
	cBad.Grant.Ciphertext = []byte{1}
	cBad.ExpiresAt = time.Time{}
	if err := reg.SaveCompletion(ctx, cBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("zero expiresAt want ErrInvalid, got %v", err)
	}
	cBad.ExpiresAt = now.Add(time.Minute)
	cBad.ActivationEpoch = 0
	if err := reg.SaveCompletion(ctx, cBad); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("zero epoch want ErrInvalid, got %v", err)
	}

	// Valid SaveCompletion
	cGood := logs.Completion{ReceiptHash: serviceHash("r-good"), FinishKeyHash: serviceHash("f-good"), Grant: g, ExpiresAt: now.Add(time.Minute), ActivationEpoch: 2}
	if err := reg.SaveCompletion(ctx, cGood); err != nil {
		t.Fatal(err)
	}
	// Duplicate completion -> ErrRecordExists
	if err := reg.SaveCompletion(ctx, cGood); !errors.Is(err, record.ErrRecordExists) {
		t.Fatalf("duplicate completion want ErrRecordExists, got %v", err)
	}

	// ActivateCompletion validation & edge cases
	if _, err := reg.ActivateCompletion(ctx, "alice", "short", cGood.FinishKeyHash, g.OAuthProject, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("short receipt want ErrUnauthorized, got %v", err)
	}
	if _, err := reg.ActivateCompletion(ctx, "alice", cGood.ReceiptHash, "short", g.OAuthProject, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("short finishKey want ErrUnauthorized, got %v", err)
	}
	if _, err := reg.ActivateCompletion(ctx, "", cGood.ReceiptHash, cGood.FinishKeyHash, g.OAuthProject, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("empty uid want ErrUnauthorized, got %v", err)
	}
	if _, err := reg.ActivateCompletion(ctx, "alice", cGood.ReceiptHash, cGood.FinishKeyHash, "", now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("empty proj want ErrUnauthorized, got %v", err)
	}
	// Expired completion
	if _, err := reg.ActivateCompletion(ctx, "alice", cGood.ReceiptHash, cGood.FinishKeyHash, g.OAuthProject, now.Add(2*time.Minute)); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("expired completion want ErrUnauthorized, got %v", err)
	}

	// FinishKeyHash mismatch
	if _, err := reg.ActivateCompletion(ctx, "alice", cGood.ReceiptHash, serviceHash("f-wrong"), g.OAuthProject, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("finishKey mismatch want ErrUnauthorized, got %v", err)
	}

	// OAuthProject mismatch
	if _, err := reg.ActivateCompletion(ctx, "alice", cGood.ReceiptHash, cGood.FinishKeyHash, "wrong-proj", now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("project mismatch want ErrUnauthorized, got %v", err)
	}

	// Terminal row unconfirmed revocation
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, terminalCollection, subjectID(g.OAuthProject, g.Subject), terminalRow{RevocationConfirmed: false, GrantID: "prev", Generation: "prev-gen"})
	})

	// Successful ActivateCompletion
	activatedGrant, err := reg.ActivateCompletion(ctx, "alice", cGood.ReceiptHash, cGood.FinishKeyHash, g.OAuthProject, now)
	if err != nil {
		t.Fatal(err)
	}
	if !activatedGrant.PreviousRevocationUnconfirmed {
		t.Fatal("expected PreviousRevocationUnconfirmed to be true")
	}

	// GetGrant / List / GetConnection / CreateConnection / RemoveConnection / BeginDisconnect / FinishCleanup
	if _, err := reg.GetGrant(ctx, "", g.ID); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("empty uid want ErrNotFound, got %v", err)
	}
	if _, err := reg.GetGrant(ctx, "alice", ""); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("empty id want ErrNotFound, got %v", err)
	}
	if _, err := reg.GetGrant(ctx, "alice", "nonexistent"); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing id want ErrNotFound, got %v", err)
	}

	listing, err := reg.List(ctx, "alice")
	if err != nil || len(listing.Grants) != 1 {
		t.Fatalf("List error: %+v, %v", listing, err)
	}

	// CreateConnection validation
	conn := logs.Connection{ID: "conn-1", UID: "alice", GrantID: g.ID, Generation: g.Generation, Project: "my-project", View: "projects/my-project/locations/global/buckets/_Default/views/app", Active: true}
	if err := reg.CreateConnection(ctx, conn); err != nil {
		t.Fatal(err)
	}
	// Duplicate connection ID -> ErrConflict
	if err := reg.CreateConnection(ctx, conn); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("duplicate id want ErrConflict, got %v", err)
	}

	// GetConnection
	gotConn, err := reg.GetConnection(ctx, "alice", "conn-1")
	if err != nil || gotConn.ID != "conn-1" {
		t.Fatalf("GetConnection error: %+v, %v", gotConn, err)
	}
	if _, err := reg.GetConnection(ctx, "alice", "nonexistent"); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing conn want ErrNotFound, got %v", err)
	}

	// RemoveConnection nonexistent
	if err := reg.RemoveConnection(ctx, "alice", "nonexistent"); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing conn want ErrNotFound, got %v", err)
	}

	// BeginDisconnect validation
	if _, err := reg.BeginDisconnect(ctx, "", g.ID, now); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("empty uid want ErrNotFound, got %v", err)
	}
	if _, err := reg.BeginDisconnect(ctx, "alice", "", now); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("empty id want ErrNotFound, got %v", err)
	}
	if _, err := reg.BeginDisconnect(ctx, "alice", "nonexistent", now); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing id want ErrNotFound, got %v", err)
	}

	// BeginDisconnect success
	discGrant, err := reg.BeginDisconnect(ctx, "alice", g.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if discGrant.State != logs.Revoking {
		t.Fatalf("expected revoking state, got %v", discGrant.State)
	}
	// Calling BeginDisconnect again on revoking grant returns it idempotently
	discGrant2, err := reg.BeginDisconnect(ctx, "alice", g.ID, now)
	if err != nil || discGrant2.ID != discGrant.ID {
		t.Fatalf("idempotent disconnect failed: %+v, %v", discGrant2, err)
	}

	// PendingCleanup tests
	if _, err := reg.PendingCleanup(ctx, 0); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("limit 0 want ErrInvalid, got %v", err)
	}
	if _, err := reg.PendingCleanup(ctx, 101); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("limit 101 want ErrInvalid, got %v", err)
	}

	pendingGrants, err := reg.PendingCleanup(ctx, 10)
	if err != nil || len(pendingGrants) != 1 {
		t.Fatalf("PendingCleanup failed: %d grants, err=%v", len(pendingGrants), err)
	}

	// FinishCleanup
	if err := reg.FinishCleanup(ctx, "", discGrant.Generation, true); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("empty id want ErrNotFound, got %v", err)
	}
	if err := reg.FinishCleanup(ctx, discGrant.ID, "", true); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("empty gen want ErrNotFound, got %v", err)
	}
	if err := reg.FinishCleanup(ctx, "nonexistent", discGrant.Generation, true); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing id want ErrNotFound, got %v", err)
	}

	// Seed confirmed operationRow for FinishCleanup
	conf := true
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		opID := operationID(discGrant.ID, discGrant.Generation)
		return putOperation(ctx, tx, opID, operationRow{Closed: true, Generation: discGrant.Generation, RevocationConfirmed: &conf})
	})

	if err := reg.FinishCleanup(ctx, discGrant.ID, discGrant.Generation, true); err != nil {
		t.Fatalf("FinishCleanup failed: %v", err)
	}

	// PurgeExpired tests
	if err := reg.PurgeExpired(ctx, now, 0); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("limit 0 want ErrInvalid, got %v", err)
	}
	if err := reg.PurgeExpired(ctx, now, 101); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("limit 101 want ErrInvalid, got %v", err)
	}

	// Insert an expired pending row and an expired completion row
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		_ = put(ctx, tx, pendingCollection, "exp-p", pendingRow{UID: "alice", ExpiresAt: now.Add(-time.Hour)})
		return put(ctx, tx, completionCollection, "exp-c", completionRow{ExpiresAt: now.Add(-time.Hour)})
	})
	if err := reg.PurgeExpired(ctx, now, 10); err != nil {
		t.Fatalf("PurgeExpired failed: %v", err)
	}

	// Verify rows were purged
	_, foundP, _ := get[pendingRow](ctx, db, pendingCollection, "exp-p")
	_, foundC, _ := get[completionRow](ctx, db, completionCollection, "exp-c")
	if foundP || foundC {
		t.Fatalf("expected rows purged, foundP=%v, foundC=%v", foundP, foundC)
	}
}

func TestRemainingBranchesAndErrors(t *testing.T) {
	ctx := context.Background()
	db := newHookDB()
	reg, err := NewRegistry(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	openActivationForTest(t, ctx, reg, "alice")

	// 1. sealPending entropy failure
	rBadEntropy := &Registry{db: db, stateCipher: reg.stateCipher, entropy: failingEntropy{}}
	pGood := logs.Pending{StateHash: serviceHash("s-ent"), UID: "alice", FinishKeyHash: serviceHash("f-ent"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Minute)}
	if _, err := rBadEntropy.sealPending(pGood); err == nil {
		t.Fatal("expected entropy error")
	}
	if err := rBadEntropy.SavePending(ctx, pGood); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}

	// 2. openPending: short secret
	if _, _, err := reg.openPending(pendingRow{Secret: []byte{1}}); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("want ErrUnauthorized, got %v", err)
	}
	// openPending: corrupted ciphertext
	badSecret := make([]byte, reg.stateCipher.NonceSize()+16)
	if _, _, err := reg.openPending(pendingRow{Secret: badSecret}); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("want ErrUnauthorized, got %v", err)
	}
	// openPending: empty values in json
	n := reg.stateCipher.NonceSize()
	nonce := make([]byte, n)
	plain := []byte(`["",""]`)
	sealed := reg.stateCipher.Seal(nonce, nonce, plain, []byte("hash\x00alice"))
	if _, _, err := reg.openPending(pendingRow{StateHash: "hash", UID: "alice", Secret: sealed}); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("want ErrUnauthorized, got %v", err)
	}
	// openPending: bad json
	badJsonSealed := reg.stateCipher.Seal(nonce, nonce, []byte(`not-json`), []byte("hash\x00alice"))
	if _, _, err := reg.openPending(pendingRow{StateHash: "hash", UID: "alice", Secret: badJsonSealed}); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("want ErrUnauthorized, got %v", err)
	}

	// 3. SavePending retry admission epoch conflict
	rRetryDB := &testHookDB{memoryDB: newMemoryDB()}
	rRetry, _ := NewRegistry(rRetryDB, make([]byte, 32))
	openActivationForTest(t, ctx, rRetry, "user-retry")
	pRetry := logs.Pending{StateHash: serviceHash("s-retry"), UID: "user-retry", FinishKeyHash: serviceHash("f-retry"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Minute)}
	passCount := 0
	rRetryDB.beforeTx = func() error {
		passCount++
		if passCount == 2 {
			_ = rRetryDB.memoryDB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u, _, _ := get[userRow](ctx, tx, userCollection, userID("user-retry"))
				u.ActivationEpoch = 999
				return put(ctx, tx, userCollection, userID("user-retry"), u)
			})
		}
		return nil
	}
	// Trigger retry via transient get error on first pass
	firstGet := true
	rRetryDB.beforeGet = func(r record.Record) error {
		if firstGet && r.Key().Collection() == pendingCollection {
			firstGet = false
			return errors.New("transient error to trigger retry")
		}
		return nil
	}
	_ = rRetry.SavePending(ctx, pRetry)
	rRetryDB.beforeGet = nil
	rRetryDB.beforeTx = nil

	// 4. ActivateCompletion branches
	gBase := logs.Grant{ID: "g-act-base", UID: "alice", OAuthProject: "proj", Subject: "sub-base", Generation: "gen-base", State: logs.Active, Ciphertext: []byte{1, 2}, CreatedAt: now}
	cBase := logs.Completion{ReceiptHash: serviceHash("r-base"), FinishKeyHash: serviceHash("f-base"), Grant: gBase, ExpiresAt: now.Add(time.Minute), ActivationEpoch: 2}
	_ = reg.SaveCompletion(ctx, cBase)

	// Subject collision (held && GrantID != "")
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, subjectCollection, subjectID("proj", "sub-base"), subjectRow{GrantID: "colliding-grant", Generation: "gen-1"})
	})
	if _, err := reg.ActivateCompletion(ctx, "alice", cBase.ReceiptHash, cBase.FinishKeyHash, "proj", now); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("subject collision want ErrConflict, got %v", err)
	}

	// Grant already exists
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		_ = tx.Delete(ctx, key(subjectCollection, subjectID("proj", "sub-base")))
		return put(ctx, tx, grantCollection, grantID(gBase.ID), fromGrant(gBase))
	})
	if _, err := reg.ActivateCompletion(ctx, "alice", cBase.ReceiptHash, cBase.FinishKeyHash, "proj", now); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("grant exists want ErrConflict, got %v", err)
	}

	// User maxActiveGrants reached
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		_ = tx.Delete(ctx, key(grantCollection, grantID(gBase.ID)))
		u, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		u.GrantIDs = make([]string, maxActiveGrants)
		for i := 0; i < maxActiveGrants; i++ {
			u.GrantIDs[i] = fmt.Sprintf("g-%d", i)
		}
		return put(ctx, tx, userCollection, userID("alice"), u)
	})
	if _, err := reg.ActivateCompletion(ctx, "alice", cBase.ReceiptHash, cBase.FinishKeyHash, "proj", now); !errors.Is(err, logs.ErrThrottled) {
		t.Fatalf("maxActiveGrants want ErrThrottled, got %v", err)
	}

	// Reset user grantIDs
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		u.GrantIDs = nil
		return put(ctx, tx, userCollection, userID("alice"), u)
	})

	// 5. List with missing grant or connection
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		u.GrantIDs = []string{"nonexistent-grant"}
		return put(ctx, tx, userCollection, userID("alice"), u)
	})
	if _, err := reg.List(ctx, "alice"); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing grant in list want ErrNotFound, got %v", err)
	}

	// 6. CreateConnection maxConnections reached
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		u.GrantIDs = []string{gBase.ID}
		u.Connections = make(map[string]connectionRow)
		for i := 0; i < maxConnections; i++ {
			u.Connections[fmt.Sprintf("conn-%d", i)] = connectionRow{ID: fmt.Sprintf("conn-%d", i), Active: true}
		}
		_ = put(ctx, tx, userCollection, userID("alice"), u)
		return put(ctx, tx, grantCollection, grantID(gBase.ID), fromGrant(gBase))
	})
	connThrottled := logs.Connection{ID: "new-conn", UID: "alice", GrantID: gBase.ID, Generation: gBase.Generation, Project: "my-project", View: "projects/my-project/locations/global/buckets/_Default/views/app", Active: true}
	if err := reg.CreateConnection(ctx, connThrottled); !errors.Is(err, logs.ErrThrottled) {
		t.Fatalf("maxConnections want ErrThrottled, got %v", err)
	}

	// Reset connections
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u, _, _ := get[userRow](ctx, tx, userCollection, userID("alice"))
		u.Connections = nil
		return put(ctx, tx, userCollection, userID("alice"), u)
	})

	// 7. BeginDisconnect with retired grant -> ErrExpired
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		gRet := fromGrant(gBase)
		gRet.State = logs.Retired
		return put(ctx, tx, grantCollection, grantID(gBase.ID), gRet)
	})
	if _, err := reg.BeginDisconnect(ctx, "alice", gBase.ID, now); !errors.Is(err, logs.ErrExpired) {
		t.Fatalf("retired grant want ErrExpired, got %v", err)
	}

	// 8. FinishCleanup edge cases
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		gRev := fromGrant(gBase)
		gRev.State = logs.Revoking
		_ = put(ctx, tx, grantCollection, grantID(gBase.ID), gRev)
		opID := operationID(gBase.ID, gBase.Generation)
		// Operation row not closed
		return putOperation(ctx, tx, opID, operationRow{Closed: false, Generation: gBase.Generation})
	})
	if err := reg.FinishCleanup(ctx, gBase.ID, gBase.Generation, true); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("unclosed operation want ErrConflict, got %v", err)
	}

	// Idempotent FinishCleanup on already retired grant
	confVal := true
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		gRet := fromGrant(gBase)
		gRet.State = logs.Retired
		gRet.RevocationConfirmed = &confVal
		return put(ctx, tx, grantCollection, grantID(gBase.ID), gRet)
	})
	if err := reg.FinishCleanup(ctx, gBase.ID, gBase.Generation, true); err != nil {
		t.Fatalf("idempotent FinishCleanup should return nil, got %v", err)
	}

	// 9. Operations throttled (16 leases)
	revoker := RevokeFunc(func(context.Context, logs.Grant) (bool, error) { return true, nil })
	ops, _ := NewOperations(db, revoker, nil)
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		gActive := fromGrant(gBase)
		gActive.State = logs.Active
		_ = put(ctx, tx, grantCollection, grantID(gBase.ID), gActive)
		opID := operationID(gBase.ID, gBase.Generation)
		leases := make(map[string]time.Time)
		for i := 0; i < 100; i++ {
			leases[fmt.Sprintf("l-%d", i)] = time.Now().Add(time.Hour)
		}
		return putOperation(ctx, tx, opID, operationRow{Closed: false, Generation: gBase.Generation, Leases: leases})
	})
	if _, _, err := ops.Acquire(ctx, gBase, nil); !errors.Is(err, logs.ErrThrottled) {
		t.Fatalf("max concurrent operations want ErrThrottled, got %v", err)
	}

	// 10. Operations bad entropy
	badOps := &Operations{db: db, revoker: revoker, now: time.Now, entropy: failingEntropy{}}
	if _, _, err := badOps.Acquire(ctx, gBase, nil); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("entropy failure want ErrUnavailable, got %v", err)
	}
	revokingGBase := gBase
	revokingGBase.ID = "g-entropy-fail"
	revokingGBase.State = logs.Revoking
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, grantCollection, grantID(revokingGBase.ID), fromGrant(revokingGBase))
	})
	if _, err := badOps.Cleanup(ctx, revokingGBase); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("entropy failure want ErrUnavailable, got %v", err)
	}

	// 11. PendingCleanup cursor update race / unavailable
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		_ = put(ctx, tx, cleanupCursorCollection, "global", cleanupCursorRow{LastID: "cursor-1"})
		return put(ctx, tx, cleanupCollection, "001-item", cleanupRow{GrantID: gBase.ID, Generation: gBase.Generation})
	})
	// Intercept tx to simulate another sweep advancing cursor
	db.beforeTx = func() error {
		_ = db.memoryDB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return put(ctx, tx, cleanupCursorCollection, "global", cleanupCursorRow{LastID: "cursor-advanced"})
		})
		return nil
	}
	if _, err := reg.PendingCleanup(ctx, 10); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("concurrent cursor advance want ErrUnavailable, got %v", err)
	}
	db.beforeTx = nil

	// 12. PurgeExpired with unexpired row
	_ = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, pendingCollection, "unexp-p", pendingRow{UID: "alice", ExpiresAt: now.Add(time.Hour)})
	})
	if err := reg.PurgeExpired(ctx, now, 10); err != nil {
		t.Fatalf("PurgeExpired failed: %v", err)
	}
}
