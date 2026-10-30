// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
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

// cloudMemberGates runs every gate that admits a cloud project's member, and
// returns the names of those that admitted user.
func (f *cloudFixture) cloudMemberGates(user, operation string) []string {
	f.t.Helper()
	ctx := context.Background()
	var admitted []string
	gate := func(name string, err error) {
		if err == nil {
			admitted = append(admitted, name)
		}
	}
	_, err := f.service.ReadSharedProjectSummary(ctx, user, cloudSpace, cloudProject)
	gate("summary", err)
	_, err = f.service.ListSharedProjectQueries(ctx, user, cloudSpace, cloudProject)
	gate("all_queries", err)
	_, err = f.service.SaveSharedProjectQuery(ctx, user, cloudSpace, sharedQuerySaveRequest(cloudProject, operation))
	gate("save_query", err)
	_, err = f.service.ReadProjectConnectionCatalog(ctx, user, cloudSpace, cloudProject)
	gate("connection_catalog", err)
	access, err := f.service.ReadCloudProjectAccess(ctx, user, cloudSpace, cloudProject)
	if err == nil && access.You != "" {
		admitted = append(admitted, "project_access")
	}
	ai, err := f.service.ReadSharedProjectAIEligibility(ctx, user, cloudSpace, cloudProject)
	if err == nil && ai.AIAllowed {
		admitted = append(admitted, "ai_eligibility")
	}
	if _, eligible, err := f.service.ReadQuickSearchAccess(ctx, user, cloudSpace, cloudProject, false); err == nil && eligible {
		admitted = append(admitted, "quick_search")
	}
	return admitted
}

// A member removed from the Space through Sneat keeps their contact, its
// user link and their role edge; every DataTug gate refuses them all the same.
func TestCloudProjectRemovedSpaceMemberLosesEveryGate(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	invite := f.invite(cloudOwner, "contributor")
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatal(err)
	}
	if got := f.cloudMemberGates(cloudFriend, "save-1"); len(got) < 6 {
		t.Fatalf("a joined member was admitted only by %v", got)
	}
	if err := removeCloudTestMember(context.Background(), f.db, cloudSpace, f.contact(1)); err != nil {
		t.Fatal(err)
	}
	if got := f.cloudMemberGates(cloudFriend, "save-2"); len(got) != 0 {
		t.Fatalf("a removed member was still admitted by %v", got)
	}
	if access := f.access(cloudOwner); len(access.Members) != 1 || access.Members[0].Basis != models4datatug.CloudJoinBasisOwner {
		t.Fatalf("the owner still sees the removed member: %+v", access.Members)
	}
	// Replaying the join is refused like an unknown invite, and writes nothing.
	before := f.snapshot(f.contact(1))
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectInviteInvalid) || f.snapshot(f.contact(1)) != before {
		t.Fatalf("replayed join of a removed member: %v", err)
	}
	if _, err := f.service.CloudProjectJoinEligibility(context.Background(), cloudFriend, CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID}); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("eligibility of a removed member: %v", err)
	}
	// Still a member through another contact is no replay of this invite's join.
	f.addEdge("other-contact", cloudFriend, "contributor", true)
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("replay through another contact: %v", err)
	}
	// The owner removed from the Space leaves no owner: every gate refuses.
	if err := removeCloudTestMember(context.Background(), f.db, cloudSpace, "owner-contact"); err != nil {
		t.Fatal(err)
	}
	if got := f.cloudMemberGates(cloudOwner, "save-3"); len(got) != 0 {
		t.Fatalf("an owner who left the Space was admitted by %v", got)
	}
}

// The two windows an undone join leaves: the leave succeeded and the release
// failed, then the retry finalizes; and a same-user second request undoes
// after the first finalized. Neither ends with an admitted member.
func TestCloudProjectUndoWindowsAdmitNoMember(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "contributor")
	seen, triggered := 0, false
	f.invites.afterClaim = func() {
		f.archiveProjectRecord()
		f.service.db = shareFaultDB{DB: f.db, kind: "Update", seen: &seen, triggered: &triggered}
	}
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, errInjected) || !triggered || f.invites.leaves != 1 {
		t.Fatalf("leave then failed release: %v", err)
	}
	// The archive is lifted before the retry, so only the membership check
	// stands between the retry and a finalized member.
	f.invites.afterClaim, f.service.db = nil, f.db
	f.updateProject(update.DeleteByFieldPath("archived"))
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("retry after the leave: %v", err)
	}
	project := f.project(cloudSpace, cloudProject)
	if len(project.Members) != 0 || project.Invites[invite.InviteID] != nil || hasProjectEdge(t, f, f.contact(1), "contributor") {
		t.Fatalf("the retry admitted a member who left: %+v", project.CloudProjectSharing)
	}
	if got := f.cloudMemberGates(cloudFriend, "save-1"); len(got) != 0 {
		t.Fatalf("admitted by %v", got)
	}

	// A same-user second request refused and undone after the first finalized.
	g := newCloudFixture(t)
	g.seedPro(cloudFriend, g.now.Add(24*time.Hour), nil)
	second := g.invite(cloudOwner, "contributor")
	if _, err := g.join(cloudFriend, second); err != nil {
		t.Fatal(err)
	}
	command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: second.InviteID, Pin: second.Pin}
	if err := g.service.undoCloudJoinClaim(userCtx(cloudFriend), cloudFriend, "acct-owner", g.contact(1), command, g.now, ErrCloudProjectUnavailable); !errors.Is(err, ErrCloudProjectUnavailable) {
		t.Fatalf("late undo: %v", err)
	}
	if got := g.cloudMemberGates(cloudFriend, "save-1"); len(got) != 0 {
		t.Fatalf("a member undone by a second request was admitted by %v", got)
	}
}

// AC join-owner-quota (a removed member frees their place; the same person
// invited again counts once). The owner's plan allows two collaborators.
func TestCloudProjectRemovedOwnerQuotaMemberFreesTheirPlace(t *testing.T) {
	f := newCloudFixture(t)
	three := int64(3)
	f.service.paid.Config.ProLimits.ProtectedProjectUsers = &three
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	join := func(user string) error {
		f.t.Helper()
		_, err := f.join(user, f.invite(cloudOwner, "viewer"))
		return err
	}
	for _, user := range []string{cloudFriend, cloudFriend2} {
		if err := join(user); err != nil {
			t.Fatalf("%s: %v", user, err)
		}
	}
	var planRequired *CloudProjectPlanRequiredError
	if err := join("friend3"); !errors.As(err, &planRequired) {
		t.Fatalf("a third collaborator over the limit: %v", err)
	}
	firstContact := f.contact(1)
	if err := removeCloudTestMember(context.Background(), f.db, cloudSpace, firstContact); err != nil {
		t.Fatal(err)
	}
	// The removed member's place is free again: the same person, invited
	// again, joins through a new contact.
	if err := join(cloudFriend); err != nil {
		t.Fatalf("re-invited member: %v", err)
	}
	project := f.project(cloudSpace, cloudProject)
	if project.Members[firstContact] != nil || hasProjectEdge(t, f, firstContact, "viewer") || f.contactEdge(firstContact) != nil {
		t.Fatalf("the earlier member record or edge stayed: %+v", project.Members[firstContact])
	}
	if project.OwnerQuotaMembers() != 2 || f.quota(cloudOwner).Allocated != 1 || len(f.access(cloudOwner).Members) != 3 {
		t.Fatalf("owner-quota members = %d, allocated = %d", project.OwnerQuotaMembers(), f.quota(cloudOwner).Allocated)
	}
	// Counted once: the limit is reached again, not exceeded.
	if err := join("friend3"); !errors.As(err, &planRequired) {
		t.Fatalf("a third collaborator after the re-join: %v", err)
	}
	if got := f.cloudMemberGates(cloudFriend, "save-1"); len(got) < 5 {
		t.Fatalf("the re-joined member was admitted only by %v", got)
	}

	// An earlier contact whose record is gone leaves only the project side.
	g := newCloudFixture(t)
	g.seedPro(cloudFriend, g.now.Add(24*time.Hour), nil)
	if _, err := g.join(cloudFriend, g.invite(cloudOwner, "viewer")); err != nil {
		t.Fatal(err)
	}
	if err := removeCloudTestMember(context.Background(), g.db, cloudSpace, g.contact(1)); err != nil {
		t.Fatal(err)
	}
	r, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(cloudSpace, g.contact(1)))
	g.deleteRecord(r.Key())
	if _, err := g.join(cloudFriend, g.invite(cloudOwner, "viewer")); err != nil {
		t.Fatalf("re-join with the earlier contact gone: %v", err)
	}
	if p := g.project(cloudSpace, cloudProject); len(p.Members) != 1 || hasProjectEdge(t, g, g.contact(1), "viewer") {
		t.Fatalf("members after the re-join = %+v", p.Members)
	}
}

// keyFaultDB fails every Get or Update of one key in its read-write
// transactions, after letting skipGets Gets through.
type keyFaultDB struct {
	dal.DB
	key      string
	kind     string // Get or Update
	skipGets *int
}

type keyFaultTx struct {
	dal.ReadwriteTransaction
	db keyFaultDB
}

func (db keyFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, keyFaultTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}
func (tx keyFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.db.kind == "Get" && r.Key().String() == tx.db.key {
		if *tx.db.skipGets == 0 {
			return errInjected
		}
		*tx.db.skipGets--
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx keyFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	if tx.db.kind == "Update" && key.String() == tx.db.key {
		return errInjected
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

// A re-join that cannot read or rewrite the earlier contact's role edge fails
// as a fault before the claim, writes nothing, and resumes once the fault is
// gone.
func TestCloudProjectRejoinFailsClosedOnEarlierContactFaults(t *testing.T) {
	for _, kind := range []string{"Get", "Update"} {
		t.Run(kind, func(t *testing.T) {
			f := newCloudFixture(t)
			f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
			if _, err := f.join(cloudFriend, f.invite(cloudOwner, "viewer")); err != nil {
				t.Fatal(err)
			}
			earlier := f.contact(1)
			if err := removeCloudTestMember(context.Background(), f.db, cloudSpace, earlier); err != nil {
				t.Fatal(err)
			}
			again := f.invite(cloudOwner, "viewer")
			earlierKey, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(cloudSpace, earlier))
			// The parties read comes first and is let through, so the fault
			// meets the read that removes the earlier member.
			skipGets := 2
			f.service.db = keyFaultDB{DB: f.db, key: earlierKey.Key().String(), kind: kind, skipGets: &skipGets}
			claims := f.invites.claims
			if _, err := f.join(cloudFriend, again); !errors.Is(err, errInjected) || f.invites.claims != claims || f.invites.leaves != 0 {
				t.Fatalf("%s fault on the earlier contact: %v claims=%d leaves=%d", kind, err, f.invites.claims-claims, f.invites.leaves)
			}
			if project := f.project(cloudSpace, cloudProject); project.Members[earlier] == nil || project.Members[f.contact(2)] != nil || project.Invites[again.InviteID] == nil {
				t.Fatalf("a faulted re-join wrote: %+v", project.Members)
			}
			f.service.db = f.db
			if _, err := f.join(cloudFriend, again); err != nil {
				t.Fatalf("resumed re-join: %v", err)
			}
			if project := f.project(cloudSpace, cloudProject); project.Members[earlier] != nil || project.Members[f.contact(2)] == nil {
				t.Fatalf("resumed re-join members = %+v", project.Members)
			}
		})
	}
}

// Between a re-join's claim and its finalize the caller is back in the Space's
// userIDs. Their old contact must by then hold no edge and no member record, so
// a refused finalize whose undo fails leaves them with no access, not their old
// role.
func TestCloudProjectRejoinHoldsNoOldAccessFromClaimToFinalize(t *testing.T) {
	for name, seed := range map[string]func(f *cloudFixture){
		"joiner Pro":  func(f *cloudFixture) { f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil) },
		"owner quota": func(f *cloudFixture) { f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCloudFixture(t)
			seed(f)
			if _, err := f.join(cloudFriend, f.invite(cloudOwner, "contributor")); err != nil {
				t.Fatal(err)
			}
			earlier := f.contact(1)
			if err := removeCloudTestMember(context.Background(), f.db, cloudSpace, earlier); err != nil {
				t.Fatal(err)
			}
			again := f.invite(cloudOwner, "viewer")
			f.invites.afterClaim = func() {
				f.t.Helper()
				if !f.invites.member(cloudSpace, cloudFriend) {
					t.Fatal("the claim did not put the caller back in the Space")
				}
				project := f.project(cloudSpace, cloudProject)
				if project.Members[earlier] != nil || hasProjectEdge(t, f, earlier, "contributor") || f.contactEdge(earlier) != nil {
					t.Fatalf("the old member record or edge survived the claim: %+v", project.Members[earlier])
				}
				if got := f.cloudMemberGates(cloudFriend, "save-1"); len(got) != 0 {
					t.Fatalf("the old role admitted the caller after the claim: %v", got)
				}
				f.archiveProjectRecord()
			}
			f.invites.leaveErr = errInjected
			if _, err := f.join(cloudFriend, again); !errors.Is(err, errInjected) {
				t.Fatalf("refused finalize with a failed undo: %v", err)
			}
			if !f.invites.member(cloudSpace, cloudFriend) {
				t.Fatal("the failed undo should leave the caller in the Space")
			}
			if got := f.cloudMemberGates(cloudFriend, "save-1"); len(got) != 0 {
				t.Fatalf("a failed undo left the old access: %v", got)
			}
		})
	}
}
