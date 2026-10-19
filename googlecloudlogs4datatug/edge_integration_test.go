//go:build integration

package googlecloudlogs4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

func updateRow[T any](t *testing.T, ctx context.Context, r *Registry, collection, id string, change func(*T)) {
	t.Helper()
	err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, ok, e := get[T](ctx, tx, collection, id)
		if e != nil {
			return e
		}
		if !ok {
			t.Fatal("missing fixture row")
		}
		change(&row)
		return put(ctx, tx, collection, id, row)
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestRegistryFirestoreCipherAndEdgeStates(t *testing.T) {
	ctx, r, _, _, _ := emulatorAdapters(t)
	now := time.Now()
	if _, err := NewRegistry(r.db, []byte("bad")); !errors.Is(err, logs.ErrInvalid) {
		t.Fatal(err)
	}
	p := logs.Pending{StateHash: serviceHash("cipher-state"), UID: "alice", FinishKeyHash: serviceHash("cipher-key"), Verifier: "secret-verifier", Nonce: "secret-nonce", ExpiresAt: now.Add(time.Minute)}
	rBad := *r
	rBad.entropy = failingEntropy{}
	if err := rBad.SavePending(ctx, p); !errors.Is(err, logs.ErrUnavailable) {
		t.Fatalf("entropy: %v", err)
	}
	if err := r.SavePending(ctx, p); err != nil {
		t.Fatal(err)
	}
	stored, ok, err := get[pendingRow](ctx, r.db, pendingCollection, p.StateHash)
	if err != nil || !ok || bytes.Contains(stored.Secret, []byte(p.Verifier)) || bytes.Contains(stored.Secret, []byte(p.Nonce)) {
		t.Fatalf("pending wire exposed verifier: %v", err)
	}
	updateRow[pendingRow](t, ctx, r, pendingCollection, p.StateHash, func(row *pendingRow) { row.Secret = []byte{1} })
	if _, err := r.ConsumePending(ctx, p.StateHash, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("short ciphertext: %v", err)
	}
	updateRow[pendingRow](t, ctx, r, pendingCollection, p.StateHash, func(row *pendingRow) {
		row.Secret = append([]byte(nil), stored.Secret...)
		row.Secret[len(row.Secret)-1] ^= 1
	})
	if _, err := r.ConsumePending(ctx, p.StateHash, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("tampered ciphertext: %v", err)
	}
	updateRow[pendingRow](t, ctx, r, pendingCollection, p.StateHash, func(row *pendingRow) {
		nonce := bytes.Repeat([]byte{7}, r.stateCipher.NonceSize())
		row.Secret = r.stateCipher.Seal(nonce, nonce, []byte("not-json"), []byte(row.StateHash+"\x00"+row.UID))
	})
	if _, err := r.ConsumePending(ctx, p.StateHash, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("malformed encrypted payload: %v", err)
	}
	clean, _ := json.Marshal([2]string{p.Verifier, p.Nonce})
	updateRow[pendingRow](t, ctx, r, pendingCollection, p.StateHash, func(row *pendingRow) {
		nonce := bytes.Repeat([]byte{8}, r.stateCipher.NonceSize())
		row.Secret = r.stateCipher.Seal(nonce, nonce, clean, []byte(row.StateHash+"\x00"+row.UID))
	})
	if got, err := r.ConsumePending(ctx, p.StateHash, now); err != nil || got.Verifier != p.Verifier {
		t.Fatalf("restored cipher: %+v %v", got, err)
	}

	g := registryTestGrant("edge-grant", "alice", "edge-subject")
	c := testCompletion("edge-receipt", g)
	if err := r.SaveCompletion(ctx, c); err != nil {
		t.Fatal(err)
	}
	// A duplicate grant identity cannot bypass its global subject reservation.
	if err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, grantCollection, grantID(g.ID), fromGrant(g))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ActivateCompletion(ctx, g.UID, c.ReceiptHash, c.FinishKeyHash, g.OAuthProject, now); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("duplicate grant ID: %v", err)
	}
	// The remaining edges use a distinct active grant fixture.
	active := registryTestGrant("edge-active", "alice", "edge-active-subject")
	seedGrantRow(t, ctx, r, active, nil)
	valid := logs.Connection{ID: "edge-view", UID: active.UID, GrantID: active.ID, Generation: active.Generation, Project: "project-abc", View: "projects/project-abc/locations/global/buckets/_Default/views/_AllLogs", Active: true}
	unknown := valid
	unknown.GrantID = "missing"
	if err := r.CreateConnection(ctx, unknown); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing grant: %v", err)
	}
	if err := r.CreateConnection(ctx, valid); err != nil {
		t.Fatal(err)
	}
	if err := r.CreateConnection(ctx, valid); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("duplicate connection: %v", err)
	}
	updateRow[userRow](t, ctx, r, userCollection, userID(active.UID), func(row *userRow) {
		row.Connections[valid.ID] = connectionRow{ID: valid.ID, UID: active.UID, GrantID: active.ID, Generation: "old", Project: valid.Project, View: valid.View, Active: true}
	})
	if _, err := r.GetConnection(ctx, active.UID, valid.ID); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("stale view read: %v", err)
	}
	if err := r.RemoveConnection(ctx, active.UID, valid.ID); !errors.Is(err, logs.ErrExpired) {
		t.Fatalf("stale view delete: %v", err)
	}
	updateRow[userRow](t, ctx, r, userCollection, userID(active.UID), func(row *userRow) { row.Connections[valid.ID] = fromConnection(valid) })
	updateRow[userRow](t, ctx, r, userCollection, userID(active.UID), func(row *userRow) {
		for i := 0; i < maxConnections; i++ {
			row.Connections[string(rune(1000+i))] = fromConnection(valid)
		}
	})
	full := valid
	full.ID = "new-when-full"
	if err := r.CreateConnection(ctx, full); !errors.Is(err, logs.ErrThrottled) {
		t.Fatalf("connection limit: %v", err)
	}
	if _, err := r.BeginDisconnect(ctx, "alice", "missing", now); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("missing disconnect: %v", err)
	}
	if _, err := r.BeginDisconnect(ctx, "alice", active.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := r.BeginDisconnect(ctx, "alice", active.ID, now); err != nil {
		t.Fatal(err)
	}
	updateRow[grantRow](t, ctx, r, grantCollection, grantID(active.ID), func(row *grantRow) { row.State = logs.Retired })
	if _, err := r.BeginDisconnect(ctx, "alice", active.ID, now); !errors.Is(err, logs.ErrExpired) {
		t.Fatalf("retired disconnect: %v", err)
	}
}

func TestRegistryActiveGrantIndexIsBounded(t *testing.T) {
	ctx, r, _, _, _ := emulatorAdapters(t)
	g := registryTestGrant("index-bounded", "capped-owner", "index-bounded-subject")
	openActivationForTest(t, ctx, r, g.UID)
	c := testCompletion("index-bounded", g)
	if err := r.SaveCompletion(ctx, c); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, maxActiveGrants)
	for i := range ids {
		ids[i] = "existing"
	}
	if err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, userCollection, userID(g.UID), userRow{GrantIDs: ids, ActivationEpoch: 2})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ActivateCompletion(ctx, g.UID, c.ReceiptHash, c.FinishKeyHash, g.OAuthProject, time.Now()); !errors.Is(err, logs.ErrThrottled) {
		t.Fatalf("unbounded index: %v", err)
	}
	updateRow[userRow](t, ctx, r, userCollection, userID(g.UID), func(row *userRow) { row.GrantIDs = nil })
	if _, err := r.ActivateCompletion(ctx, g.UID, c.ReceiptHash, c.FinishKeyHash, g.OAuthProject, time.Now()); err != nil {
		t.Fatalf("retry after capacity clears: %v", err)
	}
}
