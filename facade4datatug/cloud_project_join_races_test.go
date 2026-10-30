// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
)

func (f *cloudFixture) archiveProjectRecord() {
	f.t.Helper()
	f.updateProject(update.ByFieldPath([]string{"archived"}, &models4datatug.Created{At: f.now}))
}

// assertJoinUndone checks that a join refused after its claim left no Space
// member, no member record, role edge or brief, no reservation, and no
// pending invite a retry could finalize on.
func (f *cloudFixture) assertJoinUndone(invite CloudProjectInviteResult, contactID string) {
	f.t.Helper()
	if f.invites.member(cloudSpace, cloudFriend) {
		f.t.Fatal("a join refused after its claim left the joiner a Space member")
	}
	project := f.project(cloudSpace, cloudProject)
	if project.Members[contactID] != nil || project.Invites[invite.InviteID] != nil || len(project.QuotaReservations) != 0 || project.QuotaSlot != nil {
		f.t.Fatalf("refused join left %+v", project.CloudProjectSharing)
	}
	if hasProjectEdge(f.t, f, contactID, "viewer") || readBrief(f.t, f, cloudFriend) != nil {
		f.t.Fatal("a refused join wrote a role edge or a brief")
	}
	// The spent invite is refused (as unknown, or for the archived project),
	// and a retry claims nothing back.
	claims := f.invites.claims
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectInviteInvalid) && !errors.Is(err, ErrCloudProjectUnavailable) || f.invites.claims != claims || f.invites.member(cloudSpace, cloudFriend) {
		f.t.Fatalf("retry of a spent invite: %v", err)
	}
}

// AC: join-owner-quota (a joiner's own Pro wins over a stale reservation of theirs)
func TestCloudProjectStaleOwnReservationYieldsToJoinerPro(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(48*time.Hour), count(0))
	invite := f.invite(cloudOwner, "viewer")
	command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: invite.Pin}
	if _, _, err := f.service.reserveCloudJoin(context.Background(), cloudFriend, "acct-friend", "acct-owner", command, f.now); err != nil {
		t.Fatal(err)
	}
	if f.quota(cloudOwner).Allocated != 1 {
		t.Fatal("the reservation took no slot")
	}
	f.now = f.now.Add(time.Hour) // The reservation is stale; the joiner now has their own Pro.
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatal(err)
	}
	project := f.project(cloudSpace, cloudProject)
	if member := project.Members[f.contact(1)]; member == nil || member.Basis != models4datatug.CloudJoinBasisJoinerPro {
		t.Fatalf("member = %+v, want basis joiner_pro", member)
	}
	if len(project.QuotaReservations) != 0 || project.QuotaSlot != nil || f.quota(cloudOwner).Allocated != 0 || f.ownerAdmission() != nil {
		t.Fatalf("a Pro joiner was charged to the owner: %+v allocated=%d", project.CloudProjectSharing, f.quota(cloudOwner).Allocated)
	}

	// Finalize alone keeps the reservation step's joiner_pro decision over a
	// stale reservation of the caller's, and removes it.
	g := newCloudFixture(t)
	g.seedPro(cloudOwner, g.now.Add(48*time.Hour), count(0))
	second := g.invite(cloudOwner, "viewer")
	gc := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: second.InviteID, Pin: second.Pin}
	if _, _, err := g.service.reserveCloudJoin(context.Background(), cloudFriend, "acct-friend", "acct-owner", gc, g.now); err != nil {
		t.Fatal(err)
	}
	if err := g.invites.ClaimInvite(userCtx(cloudFriend), cloudSpace, second.InviteID, second.Pin); err != nil {
		t.Fatal(err)
	}
	if _, err := g.service.finalizeCloudJoin(context.Background(), cloudFriend, "acct-owner", models4datatug.CloudJoinBasisJoinerPro, gc, g.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if p := g.project(cloudSpace, cloudProject); p.Members[g.contact(1)].Basis != models4datatug.CloudJoinBasisJoinerPro || len(p.QuotaReservations) != 0 || g.ownerAdmission() != nil {
		t.Fatalf("finalize overrode joiner_pro: %+v", p.CloudProjectSharing)
	}
	// A basis the reservation step never decides is refused.
	third := g.invite(cloudOwner, "viewer")
	if err := g.invites.ClaimInvite(userCtx(cloudFriend2), cloudSpace, third.InviteID, third.Pin); err != nil {
		t.Fatal(err)
	}
	if _, err := g.service.finalizeCloudJoin(context.Background(), cloudFriend2, "acct-owner", "owner", CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: third.InviteID}, g.now); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("unknown basis: %v", err)
	}
}

// AC: join-owner-quota (a finalize refused after the claim leaves no Space member)
func TestCloudProjectRefusedFinalizeLeavesNoSpaceMember(t *testing.T) {
	for name, race := range map[string]func(*cloudFixture){
		"owner Pro lapsed": func(f *cloudFixture) { f.seedPro(cloudOwner, f.now.Add(-time.Hour), nil) },
		"project archived": func(f *cloudFixture) { f.archiveProjectRecord() },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCloudFixture(t)
			f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
			invite := f.invite(cloudOwner, "viewer")
			f.invites.afterClaim = func() { race(f) }
			_, err := f.join(cloudFriend, invite)
			var planRequired *CloudProjectPlanRequiredError
			if !errors.As(err, &planRequired) && !errors.Is(err, ErrCloudProjectUnavailable) {
				t.Fatalf("join = %v", err)
			}
			if f.invites.claims != 1 || f.invites.leaves != 1 {
				t.Fatalf("claims=%d leaves=%d", f.invites.claims, f.invites.leaves)
			}
			if f.quota(cloudOwner).Allocated != 0 || f.ownerAdmission() != nil {
				t.Fatalf("refused join kept the owner's quota: %+v", f.quota(cloudOwner))
			}
			f.invites.afterClaim = nil
			f.assertJoinUndone(invite, f.contact(1))
		})
	}

	// A project deleted after the claim has nothing left to release.
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	f.invites.afterClaim = func() { f.deleteRecord(f.projectKeyForTest()) }
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectUnavailable) || f.invites.member(cloudSpace, cloudFriend) {
		t.Fatalf("deleted after claim: %v member=%v", err, f.invites.member(cloudSpace, cloudFriend))
	}
}

// A failed leave keeps the refusal retryable: the pending invite stays until
// the joiner has left, and the retry repeats both steps.
func TestCloudProjectUndoneJoinIsRetryable(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	f.invites.afterClaim = func() { f.archiveProjectRecord() }
	f.invites.leaveErr = errInjected
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, errInjected) {
		t.Fatalf("failed leave: %v", err)
	}
	if !f.invites.member(cloudSpace, cloudFriend) || f.project(cloudSpace, cloudProject).Invites[invite.InviteID] == nil {
		t.Fatal("a failed leave spent the invite")
	}
	f.invites.afterClaim, f.invites.leaveErr = nil, nil
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectUnavailable) {
		t.Fatalf("retried refusal: %v", err)
	}
	if f.invites.member(cloudSpace, cloudFriend) || f.project(cloudSpace, cloudProject).Invites[invite.InviteID] != nil {
		t.Fatal("the retried refusal did not undo the claim")
	}

	// A failed release after the leave is returned, and the invite stays.
	g := newCloudFixture(t)
	g.seedPro(cloudFriend, g.now.Add(24*time.Hour), nil)
	second := g.invite(cloudOwner, "viewer")
	seen, triggered := 0, false
	g.invites.afterClaim = func() {
		g.archiveProjectRecord()
		g.service.db = shareFaultDB{DB: g.db, kind: "Update", seen: &seen, triggered: &triggered}
	}
	if _, err := g.join(cloudFriend, second); !errors.Is(err, errInjected) || !triggered {
		t.Fatalf("failed release: %v", err)
	}
	if g.project(cloudSpace, cloudProject).Invites[second.InviteID] == nil {
		t.Fatal("a failed release spent the invite")
	}
}

// A join refused before its claim, after an earlier call of the same joiner
// claimed and then failed, also takes the joiner back out of the Space.
func TestCloudProjectEarlierClaimIsUndoneOnRefusal(t *testing.T) {
	for name, refuse := range map[string]func(*cloudFixture, CloudProjectInviteResult){
		"archived": func(f *cloudFixture, _ CloudProjectInviteResult) { f.archiveProjectRecord() },
		"unknown role": func(f *cloudFixture, i CloudProjectInviteResult) {
			f.updateProject(update.ByFieldPath([]string{"invites", i.InviteID, "role"}, "admin"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCloudFixture(t)
			f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
			invite := f.invite(cloudOwner, "viewer")
			f.invites.acceptThenFail = true
			if _, err := f.join(cloudFriend, invite); !errors.Is(err, errInjected) || !f.invites.member(cloudSpace, cloudFriend) {
				t.Fatalf("crashed claim: %v", err)
			}
			f.invites.acceptThenFail = false
			refuse(f, invite)
			if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectUnavailable) && !errors.Is(err, ErrSharedProjectConflict) {
				t.Fatalf("refused retry: %v", err)
			}
			if f.invites.member(cloudSpace, cloudFriend) || f.invites.leaves != 1 || f.project(cloudSpace, cloudProject).Invites[invite.InviteID] != nil {
				t.Fatalf("the earlier claim was not undone: leaves=%d", f.invites.leaves)
			}
		})
	}

	// Without an earlier claim the same refusals claim nothing and keep the invite.
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	f.updateProject(update.ByFieldPath([]string{"invites", invite.InviteID, "role"}, "admin"))
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrSharedProjectConflict) || f.invites.claims != 0 || f.invites.leaves != 0 {
		t.Fatalf("unknown role before any claim: %v claims=%d", err, f.invites.claims)
	}
	f.archiveProjectRecord()
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectUnavailable) || f.invites.leaves != 0 || f.project(cloudSpace, cloudProject).Invites[invite.InviteID] == nil {
		t.Fatalf("archived before any claim: %v", err)
	}
	// A fault after the claim is no refusal: the joiner stays a member and a
	// retry resumes the join.
	g := newCloudFixture(t)
	g.seedPro(cloudFriend, g.now.Add(24*time.Hour), nil)
	second := g.invite(cloudOwner, "viewer")
	seen, triggered := 0, false
	g.invites.afterClaim = func() { g.service.db = shareFaultDB{DB: g.db, kind: "Get", seen: &seen, triggered: &triggered} }
	if _, err := g.join(cloudFriend, second); !errors.Is(err, errInjected) || g.invites.leaves != 0 || !g.invites.member(cloudSpace, cloudFriend) {
		t.Fatalf("faulted finalize: %v leaves=%d", err, g.invites.leaves)
	}
	g.invites.afterClaim, g.service.db = nil, g.db
	if _, err := g.join(cloudFriend, second); err != nil {
		t.Fatalf("resumed join: %v", err)
	}
}

// AC: join-refused-for-unavailable-project (an archive that races the join)
func TestCloudProjectFinalizeRechecksArchived(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: invite.Pin}
	if err := f.invites.ClaimInvite(userCtx(cloudFriend), cloudSpace, invite.InviteID, invite.Pin); err != nil {
		t.Fatal(err)
	}
	f.archiveProjectRecord()
	if _, err := f.service.finalizeCloudJoin(context.Background(), cloudFriend, "acct-owner", models4datatug.CloudJoinBasisJoinerPro, command, f.now); !errors.Is(err, ErrCloudProjectUnavailable) {
		t.Fatalf("finalize on an archived project: %v", err)
	}
	if project := f.project(cloudSpace, cloudProject); len(project.Members) != 0 || project.Access != models4datatug.AccessPrivate || hasProjectEdge(t, f, f.contact(1), "viewer") {
		t.Fatalf("an archived project admitted a member: %+v", project.CloudProjectSharing)
	}

	// A member who joined before the archive is finalized again idempotently,
	// and the brief keeps the archived flag.
	g := newCloudFixture(t)
	g.joinedFriend()
	g.archiveProjectRecord()
	if _, err := g.service.finalizeCloudJoin(context.Background(), cloudFriend, "", models4datatug.CloudJoinBasisJoinerPro, CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: "inv1"}, g.now); err != nil {
		t.Fatal(err)
	}
	if brief := readBrief(t, g, cloudFriend); brief == nil || !brief.Archived {
		t.Fatalf("re-finalized brief = %+v", brief)
	}
}

// join_eligibility reveals the owner's quota and the join basis only to a
// caller holding the invite's valid pin.
func TestCloudProjectJoinEligibilityNeedsTheInvitePin(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	invite := f.invite(cloudOwner, "viewer")
	ask := func(inviteID, pin string) (CloudProjectJoinEligibility, error) {
		return f.service.CloudProjectJoinEligibility(context.Background(), cloudFriend2, CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: inviteID, Pin: pin})
	}
	unknown, unknownErr := ask("nope", invite.Pin)
	if !errors.Is(unknownErr, ErrCloudProjectInviteInvalid) {
		t.Fatalf("unknown invite: %+v, %v", unknown, unknownErr)
	}
	for _, pin := range []string{"", "0000"} {
		got, err := ask(invite.InviteID, pin)
		if !errors.Is(err, ErrCloudProjectInviteInvalid) || got != unknown || err.Error() != unknownErr.Error() {
			t.Fatalf("pin %q: %+v, %v; want the unknown-invite refusal", pin, got, err)
		}
	}
	if got, err := ask(invite.InviteID, invite.Pin); err != nil || !got.Allowed || got.Basis != models4datatug.CloudJoinBasisOwnerQuota || got.Title != cloudTitle {
		t.Fatalf("valid pin: %+v, %v", got, err)
	}
}
