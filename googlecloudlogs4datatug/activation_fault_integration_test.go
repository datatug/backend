package googlecloudlogs4datatug

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

var errRetryCallbackAbort = errors.New("abort first callback pass")

type replaySavePendingDB struct {
	dal.DB
	registry *Registry
	uid      string
	epoch    uint64
}

func (d *replaySavePendingDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	err := d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := worker(ctx, tx); err != nil {
			return err
		}
		return errRetryCallbackAbort
	}, opts...)
	if !errors.Is(err, errRetryCallbackAbort) {
		return err
	}
	paused, err := d.registry.changeActivation(ctx, d.uid, d.epoch, true)
	if err != nil {
		return err
	}
	if _, err = d.registry.changeActivation(ctx, d.uid, paused.Epoch, false); err != nil {
		return err
	}
	return d.DB.RunReadwriteTransaction(ctx, worker, opts...)
}

func TestSavePendingCallbackReplayCannotCrossPauseAndResume(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	const uid = "activation-replayed-start"
	epoch := openActivationForTest(t, ctx, registry, uid)
	replayed := *registry
	replayed.db = &replaySavePendingDB{DB: registry.db, registry: registry, uid: uid, epoch: epoch}
	pending := logs.Pending{
		StateHash:     serviceHash("replayed-start-state"),
		UID:           uid,
		FinishKeyHash: serviceHash("replayed-start-finish"),
		Verifier:      "synthetic-verifier",
		Nonce:         "synthetic-nonce",
		ExpiresAt:     time.Now().Add(time.Minute),
	}
	if err := replayed.SavePending(ctx, pending); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("replayed SavePending result = %v, want conflict after pause/resume", err)
	}
	rows, err := registry.query(ctx, pendingCollection, "uid", dal.Equal, uid, 1, func() any { return new(pendingRow) })
	if err != nil || len(rows) != 0 {
		t.Fatalf("pending rows after rejected callback replay = %d, err=%v", len(rows), err)
	}
}

func TestActivationLifecycleInvalidInputsAndStorageFailures(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	if _, err := NewActivationLifecycle(nil, registry); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("nil service constructor error = %v", err)
	}
	if _, err := NewActivationLifecycle(nil, nil); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("nil constructor error = %v", err)
	}
	var revokes atomic.Int32
	service, _ := activationTestService(t, registry, &revokes)
	lifecycle, err := NewActivationLifecycle(service, registry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = lifecycle.Status(ctx, ""); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("empty status UID error = %v", err)
	}
	const uid = "activation-fault-user"
	if _, err = faultyRegistry(registry, "get", userCollection, 1).activationStatus(ctx, uid); !errors.Is(err, errInjected) {
		t.Fatalf("status read error = %v", err)
	}
	if _, err = registry.changeActivation(ctx, "", 0, true); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("empty pause UID error = %v", err)
	}
	if _, err = registry.changeActivation(ctx, uid, 0, false); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("zero resume epoch error = %v", err)
	}
	if _, err = registry.changeActivation(ctx, uid, maxActivationEpoch+1, true); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("oversized pause epoch error = %v", err)
	}
	if _, err = faultyRegistry(registry, "get", userCollection, 1).changeActivation(ctx, uid, 0, true); !errors.Is(err, errInjected) {
		t.Fatalf("pause read error = %v", err)
	}
	if _, err = faultyRegistry(registry, "set", userCollection, 1).changeActivation(ctx, uid, 0, true); !errors.Is(err, errInjected) {
		t.Fatalf("pause write error = %v", err)
	}
	status, err := lifecycle.Pause(ctx, uid, 0)
	if err != nil || status.Epoch != 1 || !status.Paused {
		t.Fatalf("initialize lifecycle = %+v, %v", status, err)
	}
	status, err = lifecycle.Resume(ctx, uid, status.Epoch)
	if err != nil || status.Epoch != 2 || status.Paused {
		t.Fatalf("resume lifecycle = %+v, %v", status, err)
	}
	if _, err = faultyRegistry(registry, "get", userCollection, 1).changeActivation(ctx, uid, status.Epoch, true); !errors.Is(err, errInjected) {
		t.Fatalf("transition read error = %v", err)
	}
	if _, err = faultyRegistry(registry, "set", userCollection, 1).changeActivation(ctx, uid, status.Epoch, true); !errors.Is(err, errInjected) {
		t.Fatalf("transition write error = %v", err)
	}
	if got, err := lifecycle.Pause(ctx, uid, status.Epoch); err != nil || got.Epoch != 3 || !got.Paused {
		t.Fatalf("pause lifecycle = %+v, %v", got, err)
	}
	if _, err = lifecycle.Pause(ctx, uid, status.Epoch); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("stale pause error = %v", err)
	}
	if _, err = lifecycle.Pause(ctx, uid, 3); err != nil {
		t.Fatalf("idempotent pause: %v", err)
	}
	if _, err = lifecycle.Resume(ctx, uid, 3); err != nil {
		t.Fatalf("resume lifecycle: %v", err)
	}
}

func TestActivationAdmissionStorageFailures(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	const uid = "activation-admission-fault-user"
	status, err := registry.changeActivation(ctx, uid, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	status, err = registry.changeActivation(ctx, uid, status.Epoch, false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	pending := logs.Pending{StateHash: serviceHash("activation-admission-pending"), UID: uid, FinishKeyHash: serviceHash("activation-admission-finish"), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Minute)}
	if err := faultyRegistry(registry, "get", userCollection, 1).SavePending(ctx, pending); !errors.Is(err, errInjected) {
		t.Fatalf("pending admission read error = %v", err)
	}
	if err := registry.SavePending(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if _, err := faultyRegistry(registry, "get", userCollection, 1).ConsumePending(ctx, pending.StateHash, now); !errors.Is(err, errInjected) {
		t.Fatalf("pending consume admission read error = %v", err)
	}
	completion := testCompletion("activation-admission-completion", registryTestGrant("activation-admission-grant", uid, "activation-admission-subject"))
	if err := faultyRegistry(registry, "get", userCollection, 1).SaveCompletion(ctx, completion); !errors.Is(err, errInjected) {
		t.Fatalf("completion admission read error = %v", err)
	}
	if err := registry.SaveCompletion(ctx, completion); err != nil {
		t.Fatal(err)
	}
	if err := registry.SaveCompletion(ctx, logs.Completion{ReceiptHash: completion.ReceiptHash, FinishKeyHash: completion.FinishKeyHash, Grant: completion.Grant, ExpiresAt: completion.ExpiresAt}); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("zero epoch completion error = %v", err)
	}
}

func TestActivationPurgeUnclaimedFailureBranches(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	const uid = "activation-purge-fault-user"
	status, err := registry.changeActivation(ctx, uid, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	status, err = registry.changeActivation(ctx, uid, status.Epoch, false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	pending := logs.Pending{StateHash: serviceHash("activation-purge-pending"), UID: uid, FinishKeyHash: serviceHash("activation-purge-finish"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Hour)}
	if err := registry.SavePending(ctx, pending); err != nil {
		t.Fatal(err)
	}
	completion := testCompletion("activation-purge-completion", registryTestGrant("activation-purge-grant", uid, "activation-purge-subject"))
	if err := registry.SaveCompletion(ctx, completion); err != nil {
		t.Fatal(err)
	}
	status, err = registry.changeActivation(ctx, uid, status.Epoch, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		uid   string
		epoch uint64
		limit int
	}{
		{"", status.Epoch, 1}, {uid, 0, 1}, {uid, status.Epoch, 0}, {uid, status.Epoch, maxActivationReconcileBatch + 1},
	} {
		if _, err := registry.purgeUnclaimed(ctx, tc.uid, tc.epoch, tc.limit); !errors.Is(err, logs.ErrInvalid) {
			t.Errorf("invalid purge args %+v error = %v", tc, err)
		}
	}
	if _, err := faultyRegistry(registry, "query", "", 1).purgeUnclaimed(ctx, uid, status.Epoch, 10); !errors.Is(err, errInjected) {
		t.Fatalf("pending query error = %v", err)
	}
	if _, err := faultyRegistry(registry, "get", userCollection, 1).purgeUnclaimed(ctx, uid, status.Epoch, 10); !errors.Is(err, errInjected) {
		t.Fatalf("pending transaction user read error = %v", err)
	}
	if _, err := faultyRegistry(registry, "get", pendingCollection, 1).purgeUnclaimed(ctx, uid, status.Epoch, 10); !errors.Is(err, errInjected) && !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("pending transaction row read error = %v", err)
	}
	if _, err := faultyRegistry(registry, "delete", pendingCollection, 1).purgeUnclaimed(ctx, uid, status.Epoch, 10); !errors.Is(err, errInjected) && !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("pending delete error = %v", err)
	}
	if _, err := registry.purgeUnclaimed(ctx, uid, status.Epoch-1, 10); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("stale epoch purge error = %v", err)
	}
	if _, err := registry.purgeUnclaimed(ctx, uid, status.Epoch, 1); err != nil {
		t.Fatalf("purge pending before completion fault tests: %v", err)
	}
	if _, err := faultyRegistry(registry, "query", "", 2).purgeUnclaimed(ctx, uid, status.Epoch, 10); !errors.Is(err, errInjected) {
		t.Fatalf("completion query error = %v", err)
	}
	if _, err := faultyRegistry(registry, "get", completionCollection, 1).purgeUnclaimed(ctx, uid, status.Epoch, 10); !errors.Is(err, errInjected) {
		t.Fatalf("completion transaction row read error = %v", err)
	}
	if _, err := faultyRegistry(registry, "delete", completionCollection, 1).purgeUnclaimed(ctx, uid, status.Epoch, 10); !errors.Is(err, errInjected) {
		t.Fatalf("completion delete error = %v", err)
	}
	if _, err := registry.purgeUnclaimed(ctx, uid, status.Epoch, 10); err != nil {
		t.Fatalf("purge completion: %v", err)
	}
	if err := registry.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(ctx, record.NewRecordWithData(key(pendingCollection, "activation-purge-other-uid"), &pendingRow{StateHash: "activation-purge-other-uid", UID: "other-uid"}))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.purgeUnclaimed(ctx, uid, status.Epoch, 10); err != nil {
		t.Fatalf("other UID row should not block purge: %v", err)
	}
	status, err = registry.changeActivation(ctx, uid, status.Epoch, false)
	if err != nil {
		t.Fatal(err)
	}
	cancelPending := logs.Pending{StateHash: serviceHash("activation-purge-cancel"), UID: uid, FinishKeyHash: serviceHash("activation-purge-cancel-key"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Hour)}
	if err := registry.SavePending(ctx, cancelPending); err != nil {
		t.Fatal(err)
	}
	status, err = registry.changeActivation(ctx, uid, status.Epoch, true)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	wrapped := *registry
	wrapped.db = cancelOnQueryCloseDB{DB: registry.db, cancel: cancel}
	if _, err := wrapped.purgeUnclaimed(cancelled, uid, status.Epoch, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled purge error = %v", err)
	}
}

func TestActivationInventoryAndReconcileFailureBranches(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	var revokes atomic.Int32
	service, operations := activationTestService(t, registry, &revokes)
	lifecycle, err := NewActivationLifecycle(service, registry)
	if err != nil {
		t.Fatal(err)
	}
	const uid = "activation-inventory-fault-user"
	status, err := lifecycle.Pause(ctx, uid, 0)
	if err != nil {
		t.Fatal(err)
	}
	status, err = lifecycle.Resume(ctx, uid, status.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	active := registryTestGrant("activation-inventory-active", uid, "activation-inventory-active-subject")
	completion := testCompletion("activation-inventory-active", active)
	if err := registry.SaveCompletion(ctx, completion); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ActivateCompletion(ctx, uid, completion.ReceiptHash, completion.FinishKeyHash, active.OAuthProject, time.Now()); err != nil {
		t.Fatal(err)
	}
	status, err = lifecycle.Pause(ctx, uid, status.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = registry.activationInventory(ctx, uid, 0); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("zero inventory epoch error = %v", err)
	}
	if _, _, err = registry.activationInventory(ctx, uid, status.Epoch-1); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("stale inventory epoch error = %v", err)
	}
	if _, _, err = faultyRegistry(registry, "get", userCollection, 1).activationInventory(ctx, uid, status.Epoch); !errors.Is(err, errInjected) {
		t.Fatalf("inventory user read error = %v", err)
	}
	if _, _, err = faultyRegistry(registry, "get", grantCollection, 1).activationInventory(ctx, uid, status.Epoch); !errors.Is(err, errInjected) {
		t.Fatalf("inventory grant read error = %v", err)
	}
	if _, _, err = faultyRegistry(registry, "query", "", 1).activationInventory(ctx, uid, status.Epoch); !errors.Is(err, errInjected) {
		t.Fatalf("pending inventory query error = %v", err)
	}
	if _, _, err = faultyRegistry(registry, "query", "", 2).activationInventory(ctx, uid, status.Epoch); !errors.Is(err, errInjected) {
		t.Fatalf("completion inventory query error = %v", err)
	}
	if _, err = lifecycle.Reconcile(ctx, "", status.Epoch, 1); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("empty reconcile UID error = %v", err)
	}
	if _, err = lifecycle.Reconcile(ctx, uid, 0, 1); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("zero reconcile epoch error = %v", err)
	}
	if _, err = lifecycle.Reconcile(ctx, uid, status.Epoch, 0); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("zero reconcile limit error = %v", err)
	}
	if _, err = lifecycle.Reconcile(ctx, uid, status.Epoch, maxActivationReconcileBatch+1); !errors.Is(err, logs.ErrInvalid) {
		t.Fatalf("oversized reconcile limit error = %v", err)
	}
	faulty := *lifecycle
	faulty.registry = faultyRegistry(registry, "get", userCollection, 1)
	if _, err = faulty.Reconcile(ctx, uid, status.Epoch, 1); !errors.Is(err, errInjected) {
		t.Fatalf("initial reconcile inventory error = %v", err)
	}
	faulty.registry = faultyRegistry(registry, "query", "", 3)
	result, err := faulty.Reconcile(ctx, uid, status.Epoch, 1)
	if !errors.Is(err, errInjected) || result.Status.Epoch != status.Epoch || !result.Status.Paused {
		t.Fatalf("reconcile purge failure result = %+v, %v", result, err)
	}
	if result := lifecycle.currentResult(ctx, uid, status.Epoch-1); result.Status.Epoch != status.Epoch {
		t.Fatalf("stale current result = %+v", result)
	}
	if err := service.Disconnect(ctx, logs.Identity{UID: uid, Browser: true}, active.ID, true); err != nil {
		t.Fatal(err)
	}

	revoking := active
	var providerCalls atomic.Int32
	operations.revoker = RevokeFunc(func(context.Context, logs.Grant) (bool, error) {
		providerCalls.Add(1)
		return false, errInjected
	})
	result, err = lifecycle.Reconcile(ctx, uid, status.Epoch, 10)
	if err != nil || !result.DurableReconciled || result.RevokingGrants != 0 {
		t.Fatalf("provider negative outcome should be durably fenced: %+v, %v (provider calls %d)", result, err, providerCalls.Load())
	}
	terminal, ok, err := get[terminalRow](ctx, registry.db, terminalCollection, subjectID(revoking.OAuthProject, revoking.Subject))
	if err != nil || !ok || terminal.RevocationConfirmed {
		t.Fatalf("provider-negative terminal row = %+v, %v", terminal, err)
	}

	second := registryTestGrant("activation-inventory-storage-failure", uid, "activation-inventory-storage-failure-subject")
	seedGrantRow(t, ctx, registry, second, nil)
	if err := service.Disconnect(ctx, logs.Identity{UID: uid, Browser: true}, second.ID, true); err != nil {
		t.Fatal(err)
	}
	operations.db = faultDB{DB: operations.db, rule: &faultRule{method: "get", collection: grantCollection, nth: 1}}
	result, err = lifecycle.Reconcile(ctx, uid, status.Epoch, 10)
	if (!errors.Is(err, logs.ErrConflict) && !errors.Is(err, errInjected)) || result.Status.Epoch != status.Epoch || result.RevokingGrants != 1 {
		t.Fatalf("reconcile cleanup storage error result = %+v, %v", result, err)
	}
}

func TestActivationPurgeRechecksOwnershipAndConcurrentDeletes(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	const uid = "activation-purge-race-user"
	status, err := registry.changeActivation(ctx, uid, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	status, err = registry.changeActivation(ctx, uid, status.Epoch, false)
	if err != nil {
		t.Fatal(err)
	}
	pending := logs.Pending{StateHash: serviceHash("activation-purge-race-pending"), UID: uid, FinishKeyHash: serviceHash("activation-purge-race-key"), Verifier: "v", Nonce: "n", ExpiresAt: time.Now().Add(time.Hour)}
	if err := registry.SavePending(ctx, pending); err != nil {
		t.Fatal(err)
	}
	completion := testCompletion("activation-purge-race-completion", registryTestGrant("activation-purge-race-grant", uid, "activation-purge-race-subject"))
	if err := registry.SaveCompletion(ctx, completion); err != nil {
		t.Fatal(err)
	}
	status, err = registry.changeActivation(ctx, uid, status.Epoch, true)
	if err != nil {
		t.Fatal(err)
	}
	misrouted := *registry
	misrouted.db = &mutateResultDB{DB: registry.db, change: func(row record.Record) {
		row.Data().(*pendingRow).UID = "different-user"
	}}
	if _, err := misrouted.purgeUnclaimed(ctx, uid, status.Epoch, 10); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("mismatched query owner error = %v", err)
	}
	removedBeforeRead := *registry
	removedBeforeRead.db = &beforeTransactionDB{DB: registry.db, change: func() {
		if err := registry.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, key(pendingCollection, pending.StateHash))
		}); err != nil {
			t.Fatal(err)
		}
	}}
	if used, err := removedBeforeRead.purgeUnclaimed(ctx, uid, status.Epoch, 1); err != nil || used != 1 {
		t.Fatalf("missing pending reread result = %d, %v", used, err)
	}
	misrouted.db = &mutateResultDB{DB: registry.db, change: func(row record.Record) {
		row.Data().(*completionRow).Grant.UID = "different-user"
	}}
	if _, err := misrouted.purgeUnclaimed(ctx, uid, status.Epoch, 10); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("mismatched completion owner error = %v", err)
	}
	removedBeforeRead.db = &beforeTransactionDB{DB: registry.db, change: func() {
		if err := registry.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, key(completionCollection, completion.ReceiptHash))
		}); err != nil {
			t.Fatal(err)
		}
	}}
	if used, err := removedBeforeRead.purgeUnclaimed(ctx, uid, status.Epoch, 10); err != nil || used != 1 {
		t.Fatalf("missing completion reread result = %d, %v", used, err)
	}
}

func TestActivationInventoryRejectsCorruptGrantIndexes(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	for _, tc := range []struct {
		name  string
		grant *logs.Grant
	}{
		{name: "missing grant"},
		{name: "foreign grant", grant: func() *logs.Grant {
			g := registryTestGrant("activation-foreign-grant", "foreign-uid", "foreign-subject")
			return &g
		}()},
		{name: "unknown state", grant: func() *logs.Grant {
			g := registryTestGrant("activation-unknown-state", "activation-unknown-state-user", "unknown-subject")
			g.State = "unknown"
			return &g
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uid := "activation-inventory-corrupt-" + strings.ReplaceAll(tc.name, " ", "-")
			status, err := registry.changeActivation(ctx, uid, 0, true)
			if err != nil {
				t.Fatal(err)
			}
			status, err = registry.changeActivation(ctx, uid, status.Epoch, false)
			if err != nil {
				t.Fatal(err)
			}
			status, err = registry.changeActivation(ctx, uid, status.Epoch, true)
			if err != nil {
				t.Fatal(err)
			}
			grantIDValue := "missing-grant"
			var grantValue *logs.Grant
			if tc.grant != nil {
				copy := *tc.grant
				if tc.name == "unknown state" {
					copy.UID = uid
				}
				grantValue = &copy
				grantIDValue = copy.ID
			}
			if err := registry.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				user, _, err := get[userRow](ctx, tx, userCollection, userID(uid))
				if err != nil {
					return err
				}
				user.GrantIDs = []string{grantIDValue}
				if grantValue != nil {
					if err := put(ctx, tx, grantCollection, grantID(grantValue.ID), fromGrant(*grantValue)); err != nil {
						return err
					}
				}
				return put(ctx, tx, userCollection, userID(uid), user)
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := registry.activationInventory(ctx, uid, status.Epoch); !errors.Is(err, logs.ErrUnavailable) {
				t.Fatalf("corrupt inventory error = %v", err)
			}
		})
	}
}

type callbackNthQueryCloseDB struct {
	dal.DB
	target int32
	seen   atomic.Int32
	once   sync.Once
	close  func()
}

func (d *callbackNthQueryCloseDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	reader, err := d.DB.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return nil, err
	}
	return callbackOnNthCloseReader{RecordsReader: reader, db: d}, nil
}

type callbackOnNthCloseReader struct {
	dal.RecordsReader
	db *callbackNthQueryCloseDB
}

func (r callbackOnNthCloseReader) Close() error {
	err := r.RecordsReader.Close()
	if r.db.seen.Add(1) == r.db.target {
		r.db.once.Do(r.db.close)
	}
	return err
}

type cancelNthDirectUserGetDB struct {
	dal.DB
	seen   atomic.Int32
	target int32
	cancel context.CancelFunc
}

func (d *cancelNthDirectUserGetDB) Get(ctx context.Context, row record.Record) error {
	if err := d.DB.Get(ctx, row); err != nil {
		return err
	}
	if row.Key().Collection() == userCollection && d.seen.Add(1) == d.target {
		d.cancel()
	}
	return nil
}

func TestActivationReconcileStopsAtBudgetAndSurfacesLateErrors(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	var revokes atomic.Int32
	service, _ := activationTestService(t, registry, &revokes)
	const uid = "activation-reconcile-budget-user"
	status, err := registry.changeActivation(ctx, uid, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	status, err = registry.changeActivation(ctx, uid, status.Epoch, false)
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 2; index++ {
		grant := registryTestGrant("activation-budget-"+string(rune('a'+index)), uid, "activation-budget-subject-"+string(rune('a'+index)))
		completion := testCompletion(grant.ID, grant)
		if err := registry.SaveCompletion(ctx, completion); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.ActivateCompletion(ctx, uid, completion.ReceiptHash, completion.FinishKeyHash, grant.OAuthProject, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := service.Disconnect(ctx, logs.Identity{UID: uid, Browser: true}, grant.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	status, err = registry.changeActivation(ctx, uid, status.Epoch, true)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, err := NewActivationLifecycle(service, registry)
	if err != nil {
		t.Fatal(err)
	}
	bounded, err := lifecycle.Reconcile(ctx, uid, status.Epoch, 1)
	if err != nil || bounded.DurableReconciled || bounded.RevokingGrants != 1 || revokes.Load() != 1 {
		t.Fatalf("one-operation budget result = %+v, err=%v, revokes=%d", bounded, err, revokes.Load())
	}

	// Error in the second inventory, after the initial snapshot and both purge queries.
	faulted := *registry
	faulted.db = faultDB{DB: registry.db, rule: &faultRule{method: "query", nth: 5}}
	faultedLifecycle := *lifecycle
	faultedLifecycle.registry = &faulted
	if _, err := faultedLifecycle.Reconcile(ctx, uid, status.Epoch, 1); !errors.Is(err, errInjected) {
		t.Fatalf("second inventory query error = %v", err)
	}

	// A query close after the second inventory cancels before the next revoke call.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancelled := *registry
	cancelled.db = &cancelNthDirectUserGetDB{DB: registry.db, target: 4, cancel: cancel}
	cancelledLifecycle := *lifecycle
	cancelledLifecycle.registry = &cancelled
	if _, err := cancelledLifecycle.Reconcile(cancelCtx, uid, status.Epoch, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("late cancellation result = %v", err)
	}
	cancel()

	// Post-cleanup inventory failure returns its partial safe status with the storage error.
	postFailure := *registry
	postFailure.db = faultDB{DB: registry.db, rule: &faultRule{method: "query", nth: 7}}
	postFailureLifecycle := *lifecycle
	postFailureLifecycle.registry = &postFailure
	if _, err := postFailureLifecycle.Reconcile(ctx, uid, status.Epoch, 10); !errors.Is(err, errInjected) {
		t.Fatalf("final inventory query error = %v", err)
	}

	finalStatusFailure := *registry
	finalStatusFailure.db = faultDB{DB: registry.db, rule: &faultRule{method: "get", collection: userCollection, nth: 4}}
	finalStatusFailureLifecycle := *lifecycle
	finalStatusFailureLifecycle.registry = &finalStatusFailure
	if _, err := finalStatusFailureLifecycle.Reconcile(ctx, uid, status.Epoch, 10); !errors.Is(err, errInjected) {
		t.Fatalf("final inventory status error = %v", err)
	}
}

func TestActivationFinalInventoryRejectsConcurrentResume(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	var revokes atomic.Int32
	service, _ := activationTestService(t, registry, &revokes)
	lifecycle, err := NewActivationLifecycle(service, registry)
	if err != nil {
		t.Fatal(err)
	}
	const uid = "activation-final-inventory-resume"
	status, err := lifecycle.Pause(ctx, uid, 0)
	if err != nil {
		t.Fatal(err)
	}
	status, err = lifecycle.Resume(ctx, uid, status.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	status, err = lifecycle.Pause(ctx, uid, status.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := *registry
	wrapped.db = &callbackNthQueryCloseDB{DB: registry.db, target: 8, close: func() {
		if _, err := lifecycle.Resume(ctx, uid, status.Epoch); err != nil {
			t.Errorf("resume during final inventory: %v", err)
		}
	}}
	wrappedLifecycle := *lifecycle
	wrappedLifecycle.registry = &wrapped
	result, err := wrappedLifecycle.Reconcile(ctx, uid, status.Epoch, 10)
	if !errors.Is(err, logs.ErrConflict) || result.DurableReconciled || result.Status.Paused || result.Status.Epoch != status.Epoch+1 {
		t.Fatalf("final inventory after concurrent resume = %+v, %v", result, err)
	}
}
