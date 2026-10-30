// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

const cloudAttacker = "attacker"

// guess asks join_eligibility, and join_project when viaJoin, with pin.
func (f *cloudFixture) guess(user string, invite CloudProjectInviteResult, pin string, viaJoin bool) error {
	command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: pin}
	if viaJoin {
		_, err := f.service.JoinCloudProject(userCtx(user), command)
		return err
	}
	_, err := f.service.CloudProjectJoinEligibility(context.Background(), user, command)
	return err
}

func (f *cloudFixture) attemptsExist(user, inviteID string) bool {
	f.t.Helper()
	r, _ := models4datatug.NewCloudInviteAttemptsRecord(cloudSpace, cloudProject, user, inviteID)
	err := f.db.Get(context.Background(), r)
	if err != nil && !record.IsNotFound(err) {
		f.t.Fatal(err)
	}
	return err == nil
}

// exhaust spends every attempt user has on the invite with wrong pins.
func (f *cloudFixture) exhaust(user string, invite CloudProjectInviteResult) {
	f.t.Helper()
	for i := range cloudInviteAttemptLimit {
		if err := f.guess(user, invite, "0000", i%2 == 0); !errors.Is(err, ErrCloudProjectInviteInvalid) {
			f.t.Fatalf("wrong pin %d = %v, want invite_invalid", i+1, err)
		}
	}
}

// Both routes that tell a right pin from a wrong one share one count, and the
// refusal is the same for a right pin, so it reveals nothing about either.
func TestCloudInviteAttemptsLimitSharedByBothRoutes(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	f.exhaust(cloudFriend, invite)
	for _, pin := range []string{"0000", invite.Pin} {
		for _, viaJoin := range []bool{false, true} {
			if err := f.guess(cloudFriend, invite, pin, viaJoin); !errors.Is(err, ErrCloudProjectInviteAttemptsExceeded) {
				t.Fatalf("pin %s, join %v = %v, want attempts exceeded", pin, viaJoin, err)
			}
		}
	}
	if f.invites.claims != 0 || f.invites.member(cloudSpace, cloudFriend) {
		t.Fatal("a refused attempt reached the claim")
	}
}

func TestCloudInviteAttemptsRightPinBelowLimit(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	for range cloudInviteAttemptLimit - 1 {
		if err := f.guess(cloudFriend, invite, "0000", false); !errors.Is(err, ErrCloudProjectInviteInvalid) {
			t.Fatalf("wrong pin = %v", err)
		}
	}
	if got := f.eligibility(cloudFriend, invite, invite.Pin); !got.Allowed {
		t.Fatalf("right pin on the last attempt = %+v", got)
	}
	if f.attemptsExist(cloudFriend, invite.InviteID) {
		t.Fatal("a valid pin left the count behind")
	}
	// Cleared, so the join page's eligibility check and join do not add up.
	for range 2 * cloudInviteAttemptLimit {
		if got := f.eligibility(cloudFriend, invite, invite.Pin); !got.Allowed {
			t.Fatalf("repeated right pin = %+v", got)
		}
	}
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatalf("join = %v", err)
	}
	if f.attemptsExist(cloudFriend, invite.InviteID) {
		t.Fatal("a join left the count behind")
	}
}

// An attacker who uses up their own attempts cannot lock out the real friend.
func TestCloudInviteAttemptsDoNotLockOutTheFriend(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	f.exhaust(cloudAttacker, invite)
	if err := f.guess(cloudAttacker, invite, invite.Pin, true); !errors.Is(err, ErrCloudProjectInviteAttemptsExceeded) {
		t.Fatalf("attacker = %v", err)
	}
	if got := f.eligibility(cloudFriend, invite, invite.Pin); !got.Allowed {
		t.Fatalf("friend's eligibility = %+v", got)
	}
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatalf("friend's join = %v", err)
	}
}

func TestCloudInviteAttemptsArePerInvite(t *testing.T) {
	f := newCloudFixture(t)
	first := f.invite(cloudOwner, "viewer")
	second := f.invite(cloudOwner, "viewer")
	f.exhaust(cloudFriend, first)
	if err := f.guess(cloudFriend, second, "0000", false); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("other invite = %v", err)
	}
}

// The window ends 24 hours after the first attempt, however the attempts are
// spaced, and a refused attempt does not extend it.
func TestCloudInviteAttemptsWindow(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(96*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	start := f.now
	wrong := func(after time.Duration) {
		t.Helper()
		f.now = start.Add(after)
		if err := f.guess(cloudFriend, invite, "0000", false); !errors.Is(err, ErrCloudProjectInviteInvalid) {
			t.Fatalf("wrong pin at +%s = %v, want invite_invalid", after, err)
		}
	}
	refused := func(after time.Duration) {
		t.Helper()
		f.now = start.Add(after)
		if err := f.guess(cloudFriend, invite, invite.Pin, false); !errors.Is(err, ErrCloudProjectInviteAttemptsExceeded) {
			t.Fatalf("right pin at +%s = %v, want attempts exceeded", after, err)
		}
	}
	for i := range cloudInviteAttemptLimit {
		wrong(time.Duration(i) * 5 * time.Hour) // The last is at +20h.
	}
	refused(21 * time.Hour)
	refused(cloudInviteAttemptWindow - time.Second)
	// 24 hours after the first attempt, not the last or the refused one.
	wrong(cloudInviteAttemptWindow)
	for i := 1; i < cloudInviteAttemptLimit; i++ {
		wrong(cloudInviteAttemptWindow + time.Duration(i)*time.Hour)
	}
	refused(2*cloudInviteAttemptWindow - time.Second)
	f.now = start.Add(2 * cloudInviteAttemptWindow)
	if got := f.eligibility(cloudFriend, invite, invite.Pin); !got.Allowed {
		t.Fatalf("right pin in the next window = %+v", got)
	}
}

// Parallel guesses cannot pass together: exactly the limit reach the compare.
func TestCloudInviteAttemptsCountParallelGuesses(t *testing.T) {
	f := newCloudFixture(t)
	invite := f.invite(cloudOwner, "viewer")
	var wg sync.WaitGroup
	results := make([]error, 8*cloudInviteAttemptLimit)
	for i := range results {
		wg.Go(func() { results[i] = f.guess(cloudAttacker, invite, "0000", false) })
	}
	wg.Wait()
	compared := 0
	for _, err := range results {
		switch {
		case errors.Is(err, ErrCloudProjectInviteInvalid):
			compared++
		case !errors.Is(err, ErrCloudProjectInviteAttemptsExceeded):
			t.Fatalf("parallel guess = %v", err)
		}
	}
	if compared != cloudInviteAttemptLimit {
		t.Fatalf("%d guesses reached the compare, want %d", compared, cloudInviteAttemptLimit)
	}
}

// A dead invite counts as a wrong pin does, so its answers do not tell a right
// pin from a wrong one either.
func TestCloudInviteAttemptsCountRightPinOnDeadInvite(t *testing.T) {
	f := newCloudFixture(t)
	invite := f.invite(cloudOwner, "viewer")
	f.invites.invites[invite.InviteID].Status = "revoked"
	for range cloudInviteAttemptLimit {
		if err := f.guess(cloudFriend, invite, invite.Pin, false); !errors.Is(err, ErrCloudProjectInviteInvalid) {
			t.Fatalf("revoked = %v", err)
		}
	}
	if err := f.guess(cloudFriend, invite, invite.Pin, false); !errors.Is(err, ErrCloudProjectInviteAttemptsExceeded) {
		t.Fatalf("revoked after the limit = %v", err)
	}
}

// Nothing was compared, so neither an outage nor a missing pin spends an attempt.
func TestCloudInviteAttemptsNotSpentWithoutCompare(t *testing.T) {
	f := newCloudFixture(t)
	invite := f.invite(cloudOwner, "viewer")
	if err := f.guess(cloudFriend, invite, "", false); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("missing pin = %v", err)
	}
	f.invites.readErr = errInjected
	if err := f.guess(cloudFriend, invite, invite.Pin, false); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("invitus outage = %v", err)
	}
	if f.attemptsExist(cloudFriend, invite.InviteID) {
		t.Fatal("an attempt was spent with nothing compared")
	}
}

type attemptDeleteFaultDB struct{ dal.DB }

func (db attemptDeleteFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, attemptDeleteFaultTx{tx})
	}, options...)
}

type attemptDeleteFaultTx struct{ dal.ReadwriteTransaction }

func (attemptDeleteFaultTx) Delete(context.Context, *record.Key) error { return errInjected }

// A valid pin with nothing to clear writes nothing, so the fault never fires.
func TestCloudInviteAttemptsValidPinWithoutCountWritesNothing(t *testing.T) {
	f := newCloudFixture(t)
	invite := f.invite(cloudOwner, "viewer")
	raw := f.service.db
	f.service.db = attemptDeleteFaultDB{raw}
	if err := f.guess(cloudFriend, invite, invite.Pin, false); err != nil {
		t.Fatalf("valid pin = %v", err)
	}
	if f.attemptsExist(cloudFriend, invite.InviteID) {
		t.Fatal("a valid pin wrote a count")
	}
}

// A clear that fails fails the whole attempt without spending one, so a retry
// is not refused: 4 wrong pins, a right pin whose delete fails, then the right
// pin again works.
func TestCloudInviteAttemptsClearFaultDoesNotStrandTheFriend(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	for range cloudInviteAttemptLimit - 1 {
		if err := f.guess(cloudFriend, invite, "0000", false); !errors.Is(err, ErrCloudProjectInviteInvalid) {
			t.Fatalf("wrong pin = %v", err)
		}
	}
	raw := f.service.db
	f.service.db = attemptDeleteFaultDB{raw}
	command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: invite.Pin}
	if _, err := f.service.verifyCloudInvitePinAttempt(context.Background(), cloudFriend, f.contact(1), command, f.now); !errors.Is(err, errInjected) {
		t.Fatalf("failed clear = %v", err)
	}
	f.service.db = raw
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatalf("join after the failed clear = %v", err)
	}
	if f.attemptsExist(cloudFriend, invite.InviteID) {
		t.Fatal("the join left the count behind")
	}
}

// A store fault while reading the count refuses the guess, so it never runs
// uncounted.
func TestCloudInviteAttemptsStoreFaultRefuses(t *testing.T) {
	f := newCloudFixture(t)
	invite := f.invite(cloudOwner, "viewer")
	raw, seen, triggered := f.service.db, 0, false
	f.service.db = shareFaultDB{DB: raw, kind: "Get", seen: &seen, triggered: &triggered}
	command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: invite.Pin}
	if _, err := f.service.verifyCloudInvitePinAttempt(context.Background(), cloudFriend, f.contact(1), command, f.now); !errors.Is(err, errInjected) || !triggered {
		t.Fatalf("store fault = %v (triggered %v)", err, triggered)
	}
}

// On an archived project nobody's pin is judged, so no pin spends an attempt,
// with invitus readable or not. A caller who has not claimed the invite is told
// only that the project is gone, and nothing is undone.
func TestCloudInviteAttemptsArchivedProjectSpendsNone(t *testing.T) {
	f := newCloudFixture(t)
	invite := f.invite(cloudOwner, "viewer")
	f.archiveProjectRecord()
	for _, pin := range []string{"0000", invite.Pin} {
		if err := f.guess(cloudFriend, invite, pin, true); !errors.Is(err, ErrCloudProjectUnavailable) {
			t.Fatalf("archived, pin %s = %v", pin, err)
		}
		if f.attemptsExist(cloudFriend, invite.InviteID) {
			t.Fatalf("archived, pin %s wrote an attempt", pin)
		}
	}
	f.invites.readErr = errInjected
	if err := f.guess(cloudFriend, invite, invite.Pin, true); !errors.Is(err, ErrCloudProjectUnavailable) {
		t.Fatalf("archived, invitus outage = %v", err)
	}
	if f.invites.leaves != 0 || f.attemptsExist(cloudFriend, invite.InviteID) {
		t.Fatalf("leaves = %d, attempts written = %v", f.invites.leaves, f.attemptsExist(cloudFriend, invite.InviteID))
	}
}
