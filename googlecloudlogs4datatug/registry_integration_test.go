package googlecloudlogs4datatug

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2firestore"
	"github.com/dal-go/record"
	logs "github.com/datatug/backend/personalcloudlogs4datatug"
	"google.golang.org/api/option"
)

func emulatorAdapters(t *testing.T) (context.Context, *Registry, *Registry, *Operations, *Operations) {
	t.Helper()
	host, project := os.Getenv("FIRESTORE_EMULATOR_HOST"), os.Getenv("GCLOUD_PROJECT")
	name, _, err := net.SplitHostPort(host)
	if err != nil || (name != "127.0.0.1" && name != "localhost") || !strings.HasPrefix(project, "demo-") {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		t.Cleanup(cancel)
		db := newMemoryDB()
		r1, _ := NewRegistry(db, make([]byte, 32))
		r2, _ := NewRegistry(db, make([]byte, 32))
		openActivationForTest(t, ctx, r1, "alice")
		openActivationForTest(t, ctx, r1, "bob")
		revoker := RevokeFunc(func(context.Context, logs.Grant) (bool, error) { return false, nil })
		o1, _ := NewOperations(db, revoker, nil)
		o2, _ := NewOperations(db, revoker, nil)
		return ctx, r1, r2, o1, o2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	project = fmt.Sprintf("%s-%d", project, time.Now().UnixNano())
	client1, err := firestore.NewClient(ctx, project, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client1.Close() })
	client2, err := firestore.NewClient(ctx, project, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client2.Close() })
	r1, _ := NewRegistry(dalgo2firestore.NewDatabase("(default)", client1), make([]byte, 32))
	r2, _ := NewRegistry(dalgo2firestore.NewDatabase("(default)", client2), make([]byte, 32))
	// Existing registry fixtures use these two owners for pre-lifecycle flows.
	openActivationForTest(t, ctx, r1, "alice")
	openActivationForTest(t, ctx, r1, "bob")
	revoker := RevokeFunc(func(context.Context, logs.Grant) (bool, error) { return false, nil })
	o1, _ := NewOperations(dalgo2firestore.NewDatabase("(default)", client1), revoker, nil)
	o2, _ := NewOperations(dalgo2firestore.NewDatabase("(default)", client2), revoker, nil)
	return ctx, r1, r2, o1, o2
}
func registryTestGrant(id, uid, subject string) logs.Grant {
	return logs.Grant{ID: id, UID: uid, OAuthProject: "isolated-oauth", Subject: subject, Email: "display@example.test", Generation: "gen-" + id, State: logs.Active, Ciphertext: []byte("opaque-encrypted-bytes"), CreatedAt: time.Now()}
}
func testCompletion(id string, g logs.Grant) logs.Completion {
	return logs.Completion{ReceiptHash: serviceHash("receipt", id), FinishKeyHash: serviceHash("key", id), Grant: g, ExpiresAt: time.Now().Add(time.Minute), ActivationEpoch: 2}
}

type gateUserReadDB struct {
	dal.DB
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (d *gateUserReadDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, gateUserReadTx{ReadwriteTransaction: tx, gate: d})
	}, opts...)
}

type gateUserReadTx struct {
	dal.ReadwriteTransaction
	gate *gateUserReadDB
}

func (tx gateUserReadTx) Get(ctx context.Context, row record.Record) error {
	err := tx.ReadwriteTransaction.Get(ctx, row)
	if err == nil && row.Key().Collection() == userCollection {
		tx.gate.once.Do(func() {
			close(tx.gate.entered)
			select {
			case <-tx.gate.release:
			case <-ctx.Done():
			}
		})
	}
	return err
}

func gatedUserRegistry(registry *Registry) (*Registry, *gateUserReadDB) {
	copy := *registry
	gate := &gateUserReadDB{DB: registry.db, entered: make(chan struct{}), release: make(chan struct{})}
	copy.db = gate
	return &copy, gate
}

type signalUserReadDB struct {
	dal.DB
	userReadAttempt chan struct{}
	once            sync.Once
}

func (d *signalUserReadDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, signalUserReadTx{ReadwriteTransaction: tx, signal: d})
	}, opts...)
}

type signalUserReadTx struct {
	dal.ReadwriteTransaction
	signal *signalUserReadDB
}

func (tx signalUserReadTx) Get(ctx context.Context, row record.Record) error {
	if row.Key().Collection() == userCollection {
		tx.signal.once.Do(func() {
			close(tx.signal.userReadAttempt)
		})
	}
	return tx.ReadwriteTransaction.Get(ctx, row)
}

func signalingUserRegistry(registry *Registry) (*Registry, <-chan struct{}) {
	copy := *registry
	signal := &signalUserReadDB{DB: registry.db, userReadAttempt: make(chan struct{})}
	copy.db = signal
	return &copy, signal.userReadAttempt
}

func TestActivationPauseFirestoreTransactionsOverlapSafely(t *testing.T) {
	for _, order := range []string{"activation-gated", "pause-gated"} {
		t.Run(order, func(t *testing.T) {
			ctx, r1, r2, _, _ := emulatorAdapters(t)
			uid := "activation-race-" + order
			epoch := openActivationForTest(t, ctx, r1, uid)
			completion := testCompletion(order, registryTestGrant("race-grant-"+order, uid, "race-subject-"+order))
			if completion.ActivationEpoch != epoch {
				t.Fatalf("fixture epoch %d, lifecycle epoch %d", completion.ActivationEpoch, epoch)
			}
			if err := r1.SaveCompletion(ctx, completion); err != nil {
				t.Fatal(err)
			}
			gated, gate := gatedUserRegistry(r1)
			signaling, readAttempt := signalingUserRegistry(r2)
			pauseResult := make(chan struct {
				status logs.ActivationStatus
				err    error
			}, 1)
			activateResult := make(chan error, 1)
			if order == "activation-gated" {
				go func() {
					activateResult <- func() error {
						_, err := gated.ActivateCompletion(ctx, uid, completion.ReceiptHash, completion.FinishKeyHash, completion.Grant.OAuthProject, time.Now())
						return err
					}()
				}()
				<-gate.entered
				go func() {
					status, err := signaling.changeActivation(ctx, uid, epoch, true)
					pauseResult <- struct {
						status logs.ActivationStatus
						err    error
					}{status, err}
				}()
				<-readAttempt
				close(gate.release)
			} else {
				go func() {
					status, err := gated.changeActivation(ctx, uid, epoch, true)
					pauseResult <- struct {
						status logs.ActivationStatus
						err    error
					}{status, err}
				}()
				<-gate.entered
				go func() {
					_, err := signaling.ActivateCompletion(ctx, uid, completion.ReceiptHash, completion.FinishKeyHash, completion.Grant.OAuthProject, time.Now())
					activateResult <- err
				}()
				<-readAttempt
				close(gate.release)
			}
			activationErr := <-activateResult
			paused := <-pauseResult
			if paused.err != nil || paused.status.Epoch != epoch+1 || !paused.status.Paused {
				t.Fatalf("pause after overlapping transactions: %+v, %v", paused.status, paused.err)
			}
			if activationErr != nil && !errors.Is(activationErr, logs.ErrUnauthorized) {
				t.Fatalf("overlapping activation result: %v", activationErr)
			}
			finalStatus, err := r1.activationStatus(ctx, uid)
			if err != nil || finalStatus.Epoch != epoch+1 || !finalStatus.Paused {
				t.Fatalf("final pause fence after overlap = %+v, %v", finalStatus, err)
			}
			listing, err := r1.List(ctx, uid)
			if err != nil {
				t.Fatal(err)
			}
			if activationErr == nil {
				if len(listing.Grants) != 1 || listing.Grants[0].ID != completion.Grant.ID {
					t.Fatalf("accepted activation inventory = %+v", listing)
				}
			} else if len(listing.Grants) != 0 {
				t.Fatalf("rejected activation inventory = %+v", listing)
			}
			if _, err = r1.ActivateCompletion(ctx, uid, completion.ReceiptHash, completion.FinishKeyHash, completion.Grant.OAuthProject, time.Now()); !errors.Is(err, logs.ErrUnauthorized) {
				t.Fatalf("completion replay after pause: %v", err)
			}
		})
	}
}

func TestActivationCompletionAfterCommittedPauseRejected(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	const uid = "activation-after-committed-pause"
	epoch := openActivationForTest(t, ctx, registry, uid)
	completion := testCompletion("committed-pause", registryTestGrant("committed-pause-grant", uid, "committed-pause-subject"))
	if err := registry.SaveCompletion(ctx, completion); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.changeActivation(ctx, uid, epoch, true); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ActivateCompletion(ctx, uid, completion.ReceiptHash, completion.FinishKeyHash, completion.Grant.OAuthProject, time.Now()); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("activation after committed pause = %v", err)
	}
	listing, err := registry.List(ctx, uid)
	if err != nil || len(listing.Grants) != 0 {
		t.Fatalf("post-pause inventory = %+v, %v", listing, err)
	}
}

func TestActivationReconcileFirestoreBoundedDrain(t *testing.T) {
	ctx, registry, _, _, _ := emulatorAdapters(t)
	const uid = "activation-reconcile-firestore"
	var revokeCalls atomic.Int32
	service, _ := activationTestService(t, registry, &revokeCalls)
	lifecycle, err := NewActivationLifecycle(service, registry)
	if err != nil {
		t.Fatal(err)
	}
	status, err := lifecycle.Status(ctx, uid)
	if err != nil || status.Initialized || !status.Paused || status.Epoch != 0 {
		t.Fatalf("initial lifecycle status = %+v, %v", status, err)
	}
	status, err = lifecycle.Pause(ctx, uid, 0)
	if err != nil || status.Epoch != 1 || !status.Paused {
		t.Fatalf("initialize pause = %+v, %v", status, err)
	}
	status, err = lifecycle.Resume(ctx, uid, status.Epoch)
	if err != nil || status.Epoch != 2 || status.Paused {
		t.Fatalf("open lifecycle = %+v, %v", status, err)
	}
	now := time.Now()
	pending := logs.Pending{StateHash: serviceHash("firestore-reconcile-pending"), UID: uid, FinishKeyHash: serviceHash("firestore-reconcile-key"), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Hour)}
	if err := registry.SavePending(ctx, pending); err != nil {
		t.Fatal(err)
	}
	activeCompletion := testCompletion("firestore-reconcile-active", registryTestGrant("firestore-reconcile-active", uid, "firestore-reconcile-active-subject"))
	if err := registry.SaveCompletion(ctx, activeCompletion); err != nil {
		t.Fatal(err)
	}
	unclaimedCompletion := testCompletion("firestore-reconcile-unclaimed", registryTestGrant("firestore-reconcile-unclaimed", uid, "firestore-reconcile-unclaimed-subject"))
	if err := registry.SaveCompletion(ctx, unclaimedCompletion); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ActivateCompletion(ctx, uid, activeCompletion.ReceiptHash, activeCompletion.FinishKeyHash, activeCompletion.Grant.OAuthProject, now); err != nil {
		t.Fatal(err)
	}
	if err := service.Disconnect(ctx, logs.Identity{UID: uid, Browser: true}, activeCompletion.Grant.ID, true); err != nil {
		t.Fatal(err)
	}
	status, err = lifecycle.Pause(ctx, uid, status.Epoch)
	if err != nil || status.Epoch != 3 || !status.Paused {
		t.Fatalf("pause before reconcile = %+v, %v", status, err)
	}
	var result logs.ActivationReconciliation
	for pass := 1; pass <= 3; pass++ {
		result, err = lifecycle.Reconcile(ctx, uid, status.Epoch, 1)
		if err != nil {
			t.Fatalf("reconcile pass %d: %v", pass, err)
		}
		if result.DurableReconciled != (pass == 3) {
			t.Fatalf("pass %d reconciliation = %+v", pass, result)
		}
		switch pass {
		case 1:
			if result.PendingRemaining || !result.CompletionsRemaining || result.RevokingGrants != 1 || revokeCalls.Load() != 0 {
				t.Fatalf("first bounded pass = %+v, revokes=%d", result, revokeCalls.Load())
			}
		case 2:
			if result.PendingRemaining || result.CompletionsRemaining || result.RevokingGrants != 1 || revokeCalls.Load() != 0 {
				t.Fatalf("second bounded pass = %+v, revokes=%d", result, revokeCalls.Load())
			}
		}
	}
	if err != nil || !result.DurableReconciled || result.ActiveGrants != 0 || result.RevokingGrants != 0 || result.PendingRemaining || result.CompletionsRemaining || revokeCalls.Load() != 1 {
		t.Fatalf("final reconciliation = %+v, err=%v, revokes=%d", result, err, revokeCalls.Load())
	}
}

func TestRegistryFirestoreAcrossClients(t *testing.T) {
	ctx, r1, r2, o1, o2 := emulatorAdapters(t)
	now := time.Now()
	p := logs.Pending{StateHash: serviceHash("state"), UID: "alice", FinishKeyHash: serviceHash("finish"), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Minute)}
	if err := r1.SavePending(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got, err := r2.ConsumePending(ctx, p.StateHash, now); err != nil || got.UID != "alice" {
		t.Fatalf("consume: %+v %v", got, err)
	}
	if _, err := r1.ConsumePending(ctx, p.StateHash, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("replay: %v", err)
	}
	c := testCompletion("grant-one", registryTestGrant("grant-one", "alice", "subject-one"))
	if err := r1.SaveCompletion(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.ActivateCompletion(ctx, "bob", c.ReceiptHash, c.FinishKeyHash, "isolated-oauth", now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("foreign UID: %v", err)
	}
	grant, err := r2.ActivateCompletion(ctx, "alice", c.ReceiptHash, c.FinishKeyHash, "isolated-oauth", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r1.ActivateCompletion(ctx, "alice", c.ReceiptHash, c.FinishKeyHash, "isolated-oauth", now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("receipt replay: %v", err)
	}
	if _, err := r1.GetGrant(ctx, "bob", grant.ID); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("foreign grant: %v", err)
	}
	c2 := testCompletion("grant-two", registryTestGrant("grant-two", "bob", "subject-one"))
	if err = r2.SaveCompletion(ctx, c2); err != nil {
		t.Fatal(err)
	}
	if _, err = r1.ActivateCompletion(ctx, "bob", c2.ReceiptHash, c2.FinishKeyHash, "isolated-oauth", now); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("subject conflict: %v", err)
	}
	conn := logs.Connection{ID: "connection-1", UID: "alice", GrantID: grant.ID, Generation: grant.Generation, Project: "project-abc", View: "projects/project-abc/locations/global/buckets/_Default/views/_AllLogs", Active: true}
	if err = r1.CreateConnection(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if listing, err := r2.List(ctx, "alice"); err != nil || len(listing.Connections) != 1 || listing.Connections[0].ID != conn.ID {
		t.Fatalf("active listing: %+v %v", listing, err)
	}
	if got, err := r2.GetConnection(ctx, "alice", conn.ID); err != nil || got.View != conn.View {
		t.Fatalf("owned connection: %+v %v", got, err)
	}
	temporary := conn
	temporary.ID = "temporary"
	if err = r2.CreateConnection(ctx, temporary); err != nil {
		t.Fatal(err)
	}
	if listing, err := r1.List(ctx, "alice"); err != nil || len(listing.Connections) != 2 {
		t.Fatalf("sorted listing: %+v %v", listing, err)
	}
	if err = r1.RemoveConnection(ctx, "alice", temporary.ID); err != nil {
		t.Fatal(err)
	}
	if err = r2.RemoveConnection(ctx, "bob", conn.ID); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("foreign remove: %v", err)
	}
	if _, err = r2.GetConnection(ctx, "bob", conn.ID); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("foreign connection: %v", err)
	}
	lease, release, err := o1.Acquire(ctx, grant, &conn)
	if err != nil {
		t.Fatal(err)
	}
	firstDisconnect, err := r2.BeginDisconnect(ctx, "alice", grant.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if !firstDisconnect.DisconnectAt.Equal(now.UTC().Truncate(time.Microsecond)) {
		t.Fatalf("disconnect precision: got %s want %s", firstDisconnect.DisconnectAt, now.UTC().Truncate(time.Microsecond))
	}
	if again, err := r1.BeginDisconnect(ctx, "alice", grant.ID, now.Add(time.Second)); err != nil || !again.DisconnectAt.Equal(firstDisconnect.DisconnectAt) || again.State != logs.Revoking {
		t.Fatalf("disconnect replay: first=%+v replay=%+v err=%v", firstDisconnect, again, err)
	}
	pending, err := r1.PendingCleanup(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != grant.ID {
		t.Fatalf("cleanup queue: %+v %v", pending, err)
	}
	if err = r1.FinishCleanup(ctx, grant.ID, grant.Generation, false); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("early cleanup release: %v", err)
	}
	if _, err = r1.GetConnection(ctx, "alice", conn.ID); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("disconnected view: %v", err)
	}
	if err = r1.CreateConnection(ctx, conn); !errors.Is(err, logs.ErrExpired) {
		t.Fatalf("stale generation: %v", err)
	}
	cleanupCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if _, err = o2.Cleanup(cleanupCtx, logs.Grant{ID: grant.ID, UID: grant.UID, Generation: grant.Generation, State: logs.Revoking}); err == nil {
		t.Fatal("cleanup crossed live lease")
	}
	select {
	case <-lease.Done():
	case <-time.After(time.Second):
		t.Fatal("cross-client cancel not observed")
	}
	release()
	revoking, err := r2.GetGrant(ctx, "alice", grant.ID)
	if err != nil {
		t.Fatal(err)
	}
	confirmed, err := o2.Cleanup(ctx, revoking)
	if err != nil || confirmed {
		t.Fatalf("cleanup: %v %v", confirmed, err)
	}
	confirmed, err = o1.Cleanup(ctx, revoking)
	if err != nil || confirmed {
		t.Fatalf("cleanup replay: %v %v", confirmed, err)
	}
	if err = r1.FinishCleanup(ctx, grant.ID, grant.Generation, true); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("wrong cleanup outcome: %v", err)
	}
	if err = r1.FinishCleanup(ctx, grant.ID, grant.Generation, false); err != nil {
		t.Fatal(err)
	}
	if err = r2.FinishCleanup(ctx, grant.ID, grant.Generation, false); err != nil {
		t.Fatalf("finish replay: %v", err)
	}
	if pending, err := r1.PendingCleanup(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("cleanup drained: %+v %v", pending, err)
	}
	retired, err := r2.GetGrant(ctx, "alice", grant.ID)
	if err != nil || retired.State != logs.Retired || len(retired.Ciphertext) != 0 || retired.RevocationConfirmed == nil || *retired.RevocationConfirmed {
		t.Fatalf("retired: %+v %v", retired, err)
	}
	next, err := r1.ActivateCompletion(ctx, "bob", c2.ReceiptHash, c2.FinishKeyHash, "isolated-oauth", now)
	if err != nil || !next.PreviousRevocationUnconfirmed {
		t.Fatalf("reclaim: %+v %v", next, err)
	}
	listing, err := r2.List(ctx, "alice")
	if err != nil || len(listing.Grants) != 0 || len(listing.Connections) != 0 {
		t.Fatalf("list: %+v %v", listing, err)
	}
}
func TestRegistryFirestoreExpiryAndConcurrentClaim(t *testing.T) {
	ctx, r1, r2, _, _ := emulatorAdapters(t)
	now := time.Now()
	var success atomic.Int32
	for i := 0; i < 2; i++ {
		c := testCompletion(fmt.Sprintf("race-%d", i), registryTestGrant(fmt.Sprintf("race-%d", i), fmt.Sprintf("user-%d", i), "race-subject"))
		openActivationForTest(t, ctx, r1, c.Grant.UID)
		if err := r1.SaveCompletion(ctx, c); err != nil {
			t.Fatal(err)
		}
		t.Run(fmt.Sprintf("claim-%d", i), func(t *testing.T) {
			t.Parallel()
			r := r1
			if i == 1 {
				r = r2
			}
			if _, err := r.ActivateCompletion(ctx, c.Grant.UID, c.ReceiptHash, c.FinishKeyHash, "isolated-oauth", now); err == nil {
				success.Add(1)
			} else if !errors.Is(err, logs.ErrConflict) {
				t.Errorf("claim: %v", err)
			}
		})
	}
	t.Cleanup(func() {
		if success.Load() != 1 {
			t.Errorf("successful claims=%d", success.Load())
		}
	})
	expired := logs.Pending{StateHash: serviceHash("expired-state"), UID: "alice", FinishKeyHash: serviceHash("expired-key"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Second)}
	if err := r1.SavePending(ctx, expired); err != nil {
		t.Fatal(err)
	}
	if err := r2.PurgeExpired(ctx, now.Add(2*time.Second), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := r1.ConsumePending(ctx, expired.StateHash, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("expired pending: %v", err)
	}
}

func TestCleanupPendingCursorPassesStrandedOldestGrant(t *testing.T) {
	ctx, r1, r2, o1, o2 := emulatorAdapters(t)
	now := time.Now()
	for _, id := range []string{"orphan-oldest", "orphan-second", "healthy-later"} {
		g := registryTestGrant(id, "alice", "subject-"+id)
		c := testCompletion(id, g)
		if err := r1.SaveCompletion(ctx, c); err != nil {
			t.Fatal(err)
		}
		if _, err := r2.ActivateCompletion(ctx, g.UID, c.ReceiptHash, c.FinishKeyHash, g.OAuthProject, now); err != nil {
			t.Fatal(err)
		}
	}
	var releases []func()
	for i, id := range []string{"orphan-oldest", "orphan-second"} {
		orphan, err := r1.GetGrant(ctx, "alice", id)
		if err != nil {
			t.Fatal(err)
		}
		_, release, err := o1.Acquire(ctx, orphan, nil)
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
		if _, err := r1.BeginDisconnect(ctx, "alice", id, now.Add(time.Duration(i-2)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r1.BeginDisconnect(ctx, "alice", "healthy-later", now); err != nil {
		t.Fatal(err)
	}
	s, err := logs.New(logs.Config{OAuthProject: "isolated-oauth", RedirectURI: "https://api.example.test/callback", Registry: r2, OAuth: &serviceOAuth{}, Vault: serviceVault{}, Operations: o2, Reader: serviceReader{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"orphan-oldest", "orphan-second"} {
		attempt, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		if err := s.CleanupPending(attempt, 1); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s must remain fenced: %v", id, err)
		}
		cancel()
		if g, err := r2.GetGrant(ctx, "alice", id); err != nil || g.State != logs.Revoking {
			t.Fatalf("%s state: %+v %v", id, g, err)
		}
		// A new service/client must resume the durable cursor after each failed sweep.
		s, err = logs.New(logs.Config{OAuthProject: "isolated-oauth", RedirectURI: "https://api.example.test/callback", Registry: r1, OAuth: &serviceOAuth{}, Vault: serviceVault{}, Operations: o1, Reader: serviceReader{}})
		if err != nil {
			t.Fatal(err)
		}
	}
	third, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if err := s.CleanupPending(third, 1); err != nil {
		t.Fatalf("later grant starved: %v", err)
	}
	if g, err := r1.GetGrant(ctx, "alice", "healthy-later"); err != nil || g.State != logs.Retired {
		t.Fatalf("later grant not retired: %+v %v", g, err)
	}
	for _, id := range []string{"orphan-oldest", "orphan-second"} {
		if g, err := r1.GetGrant(ctx, "alice", id); err != nil || g.State != logs.Revoking {
			t.Fatalf("%s reservation unlocked: %+v %v", id, g, err)
		}
	}
	for _, release := range releases {
		release()
	}
	for _, id := range []string{"orphan-oldest", "orphan-second"} {
		if err := s.CleanupPending(ctx, 1); err != nil {
			t.Fatalf("%s after release: %v", id, err)
		}
		if g, err := r1.GetGrant(ctx, "alice", id); err != nil || g.State != logs.Retired {
			t.Fatalf("%s not retired: %+v %v", id, g, err)
		}
	}
}
