//go:build integration

// Copyright 2026 Sneat.co
package facade4datatug

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// On Firestore a contended count either commits or fails its transaction, so
// parallel guesses never reach the compare beyond the limit, and a right pin
// still works for another caller.
func TestCloudInviteAttemptsFirestoreParallelGuesses(t *testing.T) {
	db, _, _, _ := paidFirestore(t)
	f := newCloudFixtureWith(t, db, transactionalCloudPlans{db: db})
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	var wg sync.WaitGroup
	results := make([]error, 4*cloudInviteAttemptLimit)
	for i := range results {
		wg.Go(func() { results[i] = f.guess(cloudAttacker, invite, "0000", false) })
	}
	wg.Wait()
	compared := 0
	for _, err := range results {
		if errors.Is(err, ErrCloudProjectInviteInvalid) {
			compared++
		}
	}
	if compared > cloudInviteAttemptLimit {
		t.Fatalf("%d guesses reached the compare, want at most %d", compared, cloudInviteAttemptLimit)
	}
	for range cloudInviteAttemptLimit {
		_ = f.guess(cloudAttacker, invite, "0000", false)
	}
	if err := f.guess(cloudAttacker, invite, invite.Pin, false); !errors.Is(err, ErrCloudProjectInviteAttemptsExceeded) {
		t.Fatalf("attacker after the limit = %v", err)
	}
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatalf("friend's join = %v", err)
	}
	if f.attemptsExist(cloudFriend, invite.InviteID) {
		t.Fatal("the friend's join left a count")
	}
}
