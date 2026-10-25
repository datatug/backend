package googlecloudlogs4datatug

import (
	"context"
	"errors"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

type activationTestOAuth struct {
	entered chan struct{}
	release chan struct{}
}

func (o activationTestOAuth) AuthorizationURL(a logs.Authorization) (string, error) {
	return "https://accounts.example.test/authorize?state=" + url.QueryEscape(a.State), nil
}
func (o activationTestOAuth) Exchange(ctx context.Context, _ logs.Exchange) (logs.GoogleIdentity, error) {
	if o.entered != nil {
		close(o.entered)
	}
	if o.release != nil {
		select {
		case <-o.release:
		case <-ctx.Done():
			return logs.GoogleIdentity{}, ctx.Err()
		}
	}
	return logs.GoogleIdentity{Subject: "activation-subject", Email: "display@example.test", RefreshToken: "synthetic-refresh-token"}, nil
}

type activationTestVault struct{}

func (activationTestVault) Seal(context.Context, logs.Grant, string) ([]byte, error) {
	return []byte("synthetic-sealed-token"), nil
}

type activationTestReader struct{}

func (activationTestReader) Probe(context.Context, logs.Grant, logs.Connection) error { return nil }
func (activationTestReader) Query(context.Context, logs.Grant, logs.Connection, logs.Query) (logs.Result, error) {
	return logs.Result{}, nil
}

func activationTestService(t *testing.T, registry *Registry, revokes *atomic.Int32) (*logs.Service, *Operations) {
	return activationTestServiceWithOAuth(t, registry, revokes, activationTestOAuth{})
}

func activationTestServiceWithOAuth(t *testing.T, registry *Registry, revokes *atomic.Int32, oauth logs.OAuth) (*logs.Service, *Operations) {
	t.Helper()
	operations, err := NewOperations(registry.db, RevokeFunc(func(context.Context, logs.Grant) (bool, error) {
		revokes.Add(1)
		return true, nil
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	service, err := logs.New(logs.Config{
		OAuthProject: "activation-test-project",
		RedirectURI:  "https://api.example.test/callback",
		Registry:     registry,
		OAuth:        oauth,
		Vault:        activationTestVault{},
		Operations:   operations,
		Reader:       activationTestReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return service, operations
}

func TestActivationEpochCASAndLegacyRowsFailClosed(t *testing.T) {
	ctx := context.Background()
	registry, _, _, _ := memoryAdapters(t)
	const uid = "activation-cas-user"
	status, err := registry.activationStatus(ctx, uid)
	if err != nil || status != (logs.ActivationStatus{Paused: true}) {
		t.Fatalf("initial status = %+v, %v", status, err)
	}
	now := time.Now()
	pending := logs.Pending{StateHash: serviceHash("cas-state"), UID: uid, FinishKeyHash: serviceHash("cas-finish"), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Minute)}
	if err := registry.SavePending(ctx, pending); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("uninitialized write error = %v", err)
	}
	status, err = registry.changeActivation(ctx, uid, 0, true)
	if err != nil || status != (logs.ActivationStatus{Initialized: true, Paused: true, Epoch: 1}) {
		t.Fatalf("initial pause = %+v, %v", status, err)
	}
	if got, err := registry.changeActivation(ctx, uid, 1, true); err != nil || got != status {
		t.Fatalf("same-state pause = %+v, %v", got, err)
	}
	if got, err := registry.changeActivation(ctx, uid, 0, true); !errors.Is(err, logs.ErrConflict) || got != status {
		t.Fatalf("stale CAS = %+v, %v", got, err)
	}
	status, err = registry.changeActivation(ctx, uid, 1, false)
	if err != nil || status != (logs.ActivationStatus{Initialized: true, Epoch: 2}) {
		t.Fatalf("resume = %+v, %v", status, err)
	}
	if err := registry.SavePending(ctx, pending); err != nil {
		t.Fatal(err)
	}
	consumed, err := registry.ConsumePending(ctx, pending.StateHash, now)
	if err != nil || consumed.ActivationEpoch != 2 {
		t.Fatalf("consumed epoch = %d, %v", consumed.ActivationEpoch, err)
	}
	completion := logs.Completion{
		ReceiptHash: serviceHash("cas-receipt"), FinishKeyHash: pending.FinishKeyHash,
		Grant:     logs.Grant{ID: "cas-grant", UID: uid, OAuthProject: "activation-test-project", Subject: "cas-subject", Generation: "cas-generation", State: logs.Active, Ciphertext: []byte("sealed")},
		ExpiresAt: now.Add(time.Minute), ActivationEpoch: consumed.ActivationEpoch,
	}
	if err := registry.SaveCompletion(ctx, completion); err != nil {
		t.Fatal(err)
	}
	status, err = registry.changeActivation(ctx, uid, 2, true)
	if err != nil || status.Epoch != 3 || !status.Paused {
		t.Fatalf("pause = %+v, %v", status, err)
	}
	status, err = registry.changeActivation(ctx, uid, 3, false)
	if err != nil || status.Epoch != 4 || status.Paused {
		t.Fatalf("resume = %+v, %v", status, err)
	}
	if _, err := registry.ActivateCompletion(ctx, uid, completion.ReceiptHash, completion.FinishKeyHash, completion.Grant.OAuthProject, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("pre-pause completion after resume = %v", err)
	}
	completion.ReceiptHash = serviceHash("cas-fresh-receipt")
	completion.ActivationEpoch = 2
	if err := registry.SaveCompletion(ctx, completion); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("stale completion save = %v", err)
	}
	completion.ReceiptHash = serviceHash("cas-fresh-receipt")
	completion.ActivationEpoch = 4
	completion.Grant.ID = "cas-fresh-grant"
	completion.Grant.Generation = "cas-fresh-generation"
	completion.Grant.Subject = "cas-fresh-subject"
	if err := registry.SaveCompletion(ctx, completion); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ActivateCompletion(ctx, uid, completion.ReceiptHash, completion.FinishKeyHash, completion.Grant.OAuthProject, now); err != nil {
		t.Fatalf("fresh activation after resume: %v", err)
	}

	legacyUID := "activation-legacy-row"
	if err := registry.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, userCollection, userID(legacyUID), userRow{GrantIDs: []string{"preserved-legacy-grant"}, Connections: map[string]connectionRow{}})
	}); err != nil {
		t.Fatal(err)
	}
	if err := registry.SavePending(ctx, logs.Pending{StateHash: serviceHash("legacy-state"), UID: legacyUID, FinishKeyHash: serviceHash("legacy-finish"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Minute)}); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("legacy epoch-zero row accepted OAuth start: %v", err)
	}
	if status, err := registry.changeActivation(ctx, legacyUID, 0, true); err != nil || status.Epoch != 1 || !status.Paused {
		t.Fatalf("initialize legacy row: %+v, %v", status, err)
	}
	legacy, ok, err := get[userRow](ctx, registry.db, userCollection, userID(legacyUID))
	if err != nil || !ok || len(legacy.GrantIDs) != 1 || legacy.GrantIDs[0] != "preserved-legacy-grant" {
		t.Fatalf("legacy grant index lost: %+v, %v", legacy, err)
	}
	overflowUID := "activation-overflow-user"
	if err := registry.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, userCollection, userID(overflowUID), userRow{ActivationPaused: true, ActivationEpoch: int64(maxActivationEpoch)})
	}); err != nil {
		t.Fatal(err)
	}
	if status, err := registry.changeActivation(ctx, overflowUID, maxActivationEpoch, false); !errors.Is(err, logs.ErrUnavailable) || status.Epoch != maxActivationEpoch || !status.Paused {
		t.Fatalf("epoch overflow result = %+v, %v", status, err)
	}
}

func TestActivationPauseResumePreservesExistingUserFields(t *testing.T) {
	ctx := context.Background()
	registry, _, _, _ := memoryAdapters(t)
	const uid = "activation-preserve-user"
	connection := connectionRow{ID: "saved-view", UID: uid, GrantID: "existing-grant", Generation: "existing-generation", Project: "project-a", View: "projects/project-a/locations/global/buckets/_Default/views/app", Active: true}
	if err := registry.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, userCollection, userID(uid), userRow{GrantIDs: []string{"existing-grant"}, Connections: map[string]connectionRow{connection.ID: connection}})
	}); err != nil {
		t.Fatal(err)
	}
	paused, err := registry.changeActivation(ctx, uid, 0, true)
	if err != nil || paused.Epoch != 1 {
		t.Fatalf("pause existing legacy row: %+v, %v", paused, err)
	}
	if _, err := registry.changeActivation(ctx, uid, 1, false); err != nil {
		t.Fatal(err)
	}
	row, ok, err := get[userRow](ctx, registry.db, userCollection, userID(uid))
	if err != nil || !ok || len(row.GrantIDs) != 1 || row.GrantIDs[0] != "existing-grant" || row.Connections[connection.ID] != connection || row.ActivationEpoch != 2 || row.ActivationPaused {
		t.Fatalf("user row after lifecycle change = %+v, %v", row, err)
	}
}

func TestActivationReconcileBoundsPurgeAndOnlyCleansRequestedRevocation(t *testing.T) {
	ctx := context.Background()
	registry, _, _, _ := memoryAdapters(t)
	var revokeCalls atomic.Int32
	service, _ := activationTestService(t, registry, &revokeCalls)
	lifecycle, err := NewActivationLifecycle(service, registry)
	if err != nil {
		t.Fatal(err)
	}
	const uid = "activation-reconcile-user"
	status, err := lifecycle.Pause(ctx, uid, 0)
	if err != nil {
		t.Fatal(err)
	}
	status, err = lifecycle.Resume(ctx, uid, status.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	p := logs.Pending{StateHash: serviceHash("reconcile-pending"), UID: uid, FinishKeyHash: serviceHash("reconcile-finish"), Verifier: "v", Nonce: "n", ExpiresAt: now.Add(time.Hour)}
	if err := registry.SavePending(ctx, p); err != nil {
		t.Fatal(err)
	}
	c := logs.Completion{ReceiptHash: serviceHash("reconcile-completion"), FinishKeyHash: p.FinishKeyHash, ActivationEpoch: status.Epoch, ExpiresAt: now.Add(time.Hour), Grant: logs.Grant{ID: "reconcile-grant", UID: uid, OAuthProject: "activation-test-project", Subject: "reconcile-subject", Generation: "reconcile-generation", State: logs.Active, Ciphertext: []byte("sealed")}}
	if err := registry.SaveCompletion(ctx, c); err != nil {
		t.Fatal(err)
	}
	unclaimed := logs.Completion{ReceiptHash: serviceHash("reconcile-unclaimed-completion"), FinishKeyHash: p.FinishKeyHash, ActivationEpoch: status.Epoch, ExpiresAt: now.Add(time.Hour), Grant: logs.Grant{ID: "reconcile-unclaimed-grant", UID: uid, OAuthProject: "activation-test-project", Subject: "reconcile-unclaimed-subject", Generation: "reconcile-unclaimed-generation", State: logs.Active, Ciphertext: []byte("sealed")}}
	if err := registry.SaveCompletion(ctx, unclaimed); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ActivateCompletion(ctx, uid, c.ReceiptHash, c.FinishKeyHash, c.Grant.OAuthProject, now); err != nil {
		t.Fatal(err)
	}
	status, err = lifecycle.Pause(ctx, uid, status.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	result, err := lifecycle.Reconcile(ctx, uid, status.Epoch, 1)
	if err != nil || result.DurableReconciled || !result.CompletionsRemaining || result.ActiveGrants != 1 || revokeCalls.Load() != 0 {
		t.Fatalf("first bounded reconcile = %+v, err=%v, revokes=%d", result, err, revokeCalls.Load())
	}
	result, err = lifecycle.Reconcile(ctx, uid, status.Epoch, 1)
	if err != nil || result.DurableReconciled || result.ActiveGrants != 1 || result.PendingRemaining || result.CompletionsRemaining || revokeCalls.Load() != 0 {
		t.Fatalf("second bounded reconcile = %+v, err=%v, revokes=%d", result, err, revokeCalls.Load())
	}
	if err := service.Disconnect(ctx, logs.Identity{UID: uid, Browser: true}, "reconcile-grant", true); err != nil {
		t.Fatal(err)
	}
	result, err = lifecycle.Reconcile(ctx, uid, status.Epoch, 10)
	if err != nil || !result.DurableReconciled || result.ActiveGrants != 0 || result.RevokingGrants != 0 || result.PendingRemaining || result.CompletionsRemaining || revokeCalls.Load() != 1 {
		t.Fatalf("final reconcile = %+v, err=%v, revokes=%d", result, err, revokeCalls.Load())
	}
}

func TestActivationEpochHeldExchangeCannotCompleteAfterPauseAndResume(t *testing.T) {
	ctx := context.Background()
	registry, _, _, _ := memoryAdapters(t)
	var revokes atomic.Int32
	const uid = "activation-held-exchange"
	status, err := registry.changeActivation(ctx, uid, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	status, err = registry.changeActivation(ctx, uid, status.Epoch, false)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	service, _ := activationTestServiceWithOAuth(t, registry, &revokes, activationTestOAuth{entered: entered, release: release})
	start, err := service.Begin(ctx, logs.Identity{UID: uid, Browser: true})
	if err != nil {
		t.Fatal(err)
	}
	authorizationURL, err := url.Parse(start.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	state := authorizationURL.Query().Get("state")
	complete := make(chan error, 1)
	go func() {
		_, err := service.Complete(ctx, state, "synthetic-provider-code")
		complete <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("OAuth exchange did not start")
	}
	paused, err := registry.changeActivation(ctx, uid, status.Epoch, true)
	if err != nil || paused.Epoch != status.Epoch+1 || !paused.Paused {
		t.Fatalf("pause during exchange = %+v, %v", paused, err)
	}
	resumed, err := registry.changeActivation(ctx, uid, paused.Epoch, false)
	if err != nil || resumed.Epoch != paused.Epoch+1 || resumed.Paused {
		t.Fatalf("resume during exchange = %+v, %v", resumed, err)
	}
	close(release)
	if err := <-complete; !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("pre-pause exchange completion = %v", err)
	}
	rows, err := registry.query(ctx, completionCollection, "grant.uid", dal.Equal, uid, 1, func() any { return new(completionRow) })
	if err != nil || len(rows) != 0 {
		t.Fatalf("stale exchange persisted completion: rows=%d err=%v", len(rows), err)
	}
}

func TestActivationConsumeRejectsPendingAttemptAfterPause(t *testing.T) {
	ctx := context.Background()
	registry, _, _, _ := memoryAdapters(t)
	const uid = "activation-consume-after-pause"
	epoch := openActivationForTest(t, ctx, registry, uid)
	now := time.Now()
	pending := logs.Pending{StateHash: serviceHash("activation-consume-after-pause-state"), UID: uid, FinishKeyHash: serviceHash("activation-consume-after-pause-key"), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Minute)}
	if err := registry.SavePending(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.changeActivation(ctx, uid, epoch, true); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ConsumePending(ctx, pending.StateHash, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("consume after pause error = %v", err)
	}
}

func TestActivationNegativeLegacyEpochFailsClosed(t *testing.T) {
	ctx := context.Background()
	registry, _, _, _ := memoryAdapters(t)
	const uid = "activation-negative-legacy-epoch"
	if err := registry.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, userCollection, userID(uid), userRow{ActivationEpoch: -1, Connections: map[string]connectionRow{}})
	}); err != nil {
		t.Fatal(err)
	}
	status, err := registry.activationStatus(ctx, uid)
	if err != nil || status != (logs.ActivationStatus{Paused: true}) {
		t.Fatalf("negative epoch status = %+v, %v", status, err)
	}
	status, err = registry.changeActivation(ctx, uid, 0, true)
	if err != nil || status != (logs.ActivationStatus{Initialized: true, Paused: true, Epoch: 1}) {
		t.Fatalf("negative epoch initialization = %+v, %v", status, err)
	}
}
