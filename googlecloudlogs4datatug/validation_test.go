package googlecloudlogs4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

func serviceHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "/")))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestConstructorsAndValidation(t *testing.T) {
	if _, err := NewRegistry(nil, nil); !errors.Is(err, logs.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := NewOperations(nil, nil, nil); !errors.Is(err, logs.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := NewRecoveryOperations(nil, nil, nil, nil); !errors.Is(err, logs.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := NewRecoveryOperations(nil, nil, nil, QuiescenceVerifierFunc(func(context.Context, logs.Grant, []byte) error { return nil })); !errors.Is(err, logs.ErrInvalid) {
		t.Fatal(err)
	}
	if validHash("short") || validHash("zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz") || !validHash(serviceHash("good")) {
		t.Fatal("hash validation")
	}
	ctx := context.Background()
	r := &Registry{}
	if err := r.SavePending(ctx, logs.Pending{}); !errors.Is(err, logs.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := r.ConsumePending(ctx, "bad", time.Now()); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatal(err)
	}
	if err := r.SaveCompletion(ctx, logs.Completion{}); !errors.Is(err, logs.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := r.ActivateCompletion(ctx, "", "", "", "", time.Now()); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatal(err)
	}
	if _, err := r.GetGrant(ctx, "", ""); !errors.Is(err, logs.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := r.List(ctx, ""); !errors.Is(err, logs.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := r.GetConnection(ctx, "", ""); !errors.Is(err, logs.ErrNotFound) {
		t.Fatal(err)
	}
	if err := r.CreateConnection(ctx, logs.Connection{}); !errors.Is(err, logs.ErrInvalid) {
		t.Fatal(err)
	}
	if err := r.RemoveConnection(ctx, "", ""); !errors.Is(err, logs.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := r.BeginDisconnect(ctx, "", "", time.Now()); !errors.Is(err, logs.ErrNotFound) {
		t.Fatal(err)
	}
	if err := r.FinishCleanup(ctx, "", "", false); !errors.Is(err, logs.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := r.PendingCleanup(ctx, 0); !errors.Is(err, logs.ErrInvalid) {
		t.Fatal(err)
	}
	if err := r.PurgeExpired(ctx, time.Now(), 0); !errors.Is(err, logs.ErrInvalid) {
		t.Fatal(err)
	}
	o := &Operations{}
	if _, _, err := o.Acquire(ctx, logs.Grant{}, nil); !errors.Is(err, logs.ErrExpired) {
		t.Fatal(err)
	}
	g := testUnitGrant()
	if _, _, err := o.Acquire(ctx, g, &logs.Connection{}); !errors.Is(err, logs.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := o.Cleanup(ctx, g); !errors.Is(err, logs.ErrConflict) {
		t.Fatal(err)
	}
}
func testUnitGrant() logs.Grant {
	return logs.Grant{ID: "id", UID: "uid", Generation: "generation", State: logs.Active, Ciphertext: []byte{1}}
}

type failingEntropy struct{}

func (failingEntropy) Read([]byte) (int, error) { return 0, errors.New("entropy unavailable") }
func TestRandomIDFailure(t *testing.T) {
	if _, err := randomID(failingEntropy{}); err == nil {
		t.Fatal("expected entropy error")
	}
}
