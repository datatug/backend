// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
)

func hasProjectEdge(t *testing.T, f *cloudFixture, contactID, role string) bool {
	t.Helper()
	project := f.project(cloudSpace, cloudProject)
	roles, err := readProjectContactRoles(cloudSpace, project.WithRelatedAndIDs, f.service.ownerLinks.catalog)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Contains(roles[cloudContactRef(cloudSpace, contactID)], role)
}

func readBrief(t *testing.T, f *cloudFixture, user string) *models4datatug.ProjectBrief {
	t.Helper()
	r, value := models4datatug.NewUserExtRecord(user, "datatug")
	if err := f.db.Get(context.Background(), r); err != nil {
		return nil
	}
	store := value.Stores[models4datatug.FirestoreStoreID]
	if store == nil {
		return nil
	}
	return store.Projects[models4datatug.SpaceProjectBriefKey(cloudSpace, cloudProject)]
}

// AC: invite-without-plan
func TestCloudProjectInviteWithoutPlan(t *testing.T) {
	f := newCloudFixture(t)
	invite := f.invite(cloudOwner, "")
	if invite.JoinURL != "https://datatug.app/join/group?id="+invite.InviteID+"&project=proj1#pin=4321" {
		t.Fatalf("join link = %q", invite.JoinURL)
	}
	if got := f.invites.lastRequest.Message; got != `Olga Owner invited you to the DataTug project "My first project"` {
		t.Fatalf("invite text = %q", got)
	}
	project := f.project(cloudSpace, cloudProject)
	pending := project.Invites[invite.InviteID]
	if project.Access != models4datatug.AccessPrivate || pending == nil || pending.Role != "viewer" || pending.ContactID != f.contact(1) {
		t.Fatalf("project after invite: access=%q pending=%+v", project.Access, pending)
	}
	if hasProjectEdge(t, f, f.contact(1), "viewer") || f.quota(cloudOwner) != nil {
		t.Fatal("invite wrote a role edge or quota")
	}
	access := f.access(cloudOwner)
	if access.You != "owner" || len(access.Members) != 1 || access.Members[0].Basis != "owner" || len(access.Pending) != 1 || access.Pending[0].WouldJoin != "needs_pro" || access.Pending[0].Title != "Invited friend" {
		t.Fatalf("project_access = %+v", access)
	}

	// An identical retry returns the stored invite.
	replay, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), CloudProjectInviteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op-1"})
	if err != nil || replay != invite || f.invites.seq != 1 {
		t.Fatalf("replay = %+v, %v (invites created %d)", replay, err, f.invites.seq)
	}
	if _, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), CloudProjectInviteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op-9", Channel: "email", Email: "a@b.c"}); !errors.Is(err, ErrCloudProjectEmailInvitesUnavailable) {
		t.Fatalf("email channel: %v", err)
	}
	if _, err := f.service.CreateCloudProjectInvite(userCtx(cloudFriend), CloudProjectInviteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op-9"}); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("stranger invite: %v", err)
	}
}

// AC: join-pro-joiner
func TestCloudProjectJoinWithJoinerPro(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	if got := f.eligibility(cloudFriend, invite, invite.Pin); !got.Allowed || got.Basis != "joiner_pro" || got.Title != "My first project" {
		t.Fatalf("eligibility = %+v", got)
	}
	if got, err := f.service.CloudProjectJoinEligibility(context.Background(), cloudFriend, CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: "0000"}); !errors.Is(err, ErrCloudProjectInviteInvalid) || got != (CloudProjectJoinEligibility{}) {
		t.Fatalf("an invalid pin disclosed eligibility: %+v, %v", got, err)
	}
	result, err := f.join(cloudFriend, invite)
	if err != nil || result != (CloudProjectJoinResult{SpaceID: cloudSpace, ProjectID: cloudProject, Role: "viewer"}) {
		t.Fatalf("join = %+v, %v", result, err)
	}
	project := f.project(cloudSpace, cloudProject)
	member := project.Members[f.contact(1)]
	if project.Access != models4datatug.AccessProtected || member == nil || member.Basis != "joiner_pro" || len(project.Invites) != 0 || strings.Contains(fmt.Sprint(project.CloudProjectSharing), "acct-") {
		t.Fatalf("project after join: %+v member=%+v", project.Project, member)
	}
	if !hasProjectEdge(t, f, f.contact(1), "viewer") {
		t.Fatal("no viewer role edge")
	}
	if brief := readBrief(t, f, cloudFriend); brief == nil || brief.SpaceID != cloudSpace || brief.ProjectID != cloudProject || brief.Role != "viewer" || brief.Archived {
		t.Fatalf("joiner brief = %+v", brief)
	}
	if f.quota(cloudOwner) != nil {
		t.Fatal("a Pro joiner consumed owner quota")
	}
	if basis, err := f.service.sharing.inventory.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "acct-owner"); err != nil || basis.Allocated != 0 {
		t.Fatalf("a protected cloud project shared only with Pro joiners broke the inventory: %+v, %v", basis, err)
	}
	if access := f.access(cloudOwner); len(access.Members) != 2 || access.Members[0].Basis != "joiner_pro" || access.Members[0].Title != "Friend friend" || access.Members[1].Basis != "owner" {
		t.Fatalf("project_access = %+v", access)
	}
	if access := f.access(cloudFriend); access.You != "viewer" || access.Members != nil || access.Pending != nil {
		t.Fatalf("member project_access = %+v", access)
	}
	if _, err := f.service.ListSharedProjectQueries(context.Background(), cloudFriend, cloudSpace, cloudProject); err != nil {
		t.Fatalf("Pro joiner cannot list queries: %v", err)
	}
	if _, err := f.service.SaveSharedProjectQuery(context.Background(), cloudFriend, cloudSpace, sharedQuerySaveRequest(cloudProject, "save-1")); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("viewer save_query: %v", err)
	}
	if _, err := f.service.ListSharedProjectQueries(context.Background(), cloudFriend2, cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("stranger read: %v", err)
	}
	// A replayed join changes nothing.
	if again, err := f.join(cloudFriend, invite); err != nil || again != result {
		t.Fatalf("replayed join = %+v, %v", again, err)
	}
	if got := f.eligibility(cloudFriend, invite, ""); !got.Allowed || got.Basis != "joiner_pro" {
		t.Fatalf("eligibility after join = %+v", got)
	}
	// A member whose own Pro ended keeps the edge but reads under no plan.
	f.now = f.now.Add(48 * time.Hour)
	if _, err := f.service.ListSharedProjectQueries(context.Background(), cloudFriend, cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("ended Pro joiner read: %v", err)
	}
	if !hasProjectEdge(t, f, f.contact(1), "viewer") {
		t.Fatal("an ended plan removed the member")
	}
}

// AC: join-owner-quota
func TestCloudProjectJoinOnOwnerQuota(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	invite := f.invite(cloudOwner, "contributor")
	if access := f.access(cloudOwner); access.Pending[0].WouldJoin != "allowed" {
		t.Fatalf("wouldJoin = %+v", access.Pending)
	}
	if got := f.eligibility(cloudFriend, invite, invite.Pin); !got.Allowed || got.Basis != "owner_quota" {
		t.Fatalf("eligibility = %+v", got)
	}
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatal(err)
	}
	if q := f.quota(cloudOwner); q.Allocated != 1 {
		t.Fatalf("allocated = %d", q.Allocated)
	}
	admission, err := func() (*models4datatug.ProjectAdmission, error) {
		var out *models4datatug.ProjectAdmission
		err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) (err error) {
			out, err = readCloudOwnerAdmission(ctx, tx, cloudProjectRef(cloudSpace, cloudProject))
			return err
		})
		return out, err
	}()
	if err != nil || admission == nil || admission.PayerID != "acct-owner" || admission.ActorID != cloudOwner || admission.OwnerContact.Role != "owner" {
		t.Fatalf("owner admission = %+v, %v", admission, err)
	}
	project := f.project(cloudSpace, cloudProject)
	if project.Access != models4datatug.AccessProtected || project.Members[f.contact(1)].Basis != "owner_quota" || len(project.QuotaReservations) != 0 {
		t.Fatalf("project after join: %+v", project.CloudProjectSharing)
	}
	// Replaying the join charges nothing more.
	if _, err := f.join(cloudFriend, invite); err != nil || f.quota(cloudOwner).Allocated != 1 {
		t.Fatalf("replay: %v, allocated=%d", err, f.quota(cloudOwner).Allocated)
	}
	// A contributor admitted on the owner's quota saves under the owner's plan.
	if _, err := f.service.SaveSharedProjectQuery(context.Background(), cloudFriend, cloudSpace, sharedQuerySaveRequest(cloudProject, "save-1")); err != nil {
		t.Fatalf("owner-quota contributor save_query: %v", err)
	}
	// A second collaborator on the same project takes no second project slot.
	second := f.invite(cloudOwner, "viewer")
	if _, err := f.join(cloudFriend2, second); err != nil || f.quota(cloudOwner).Allocated != 1 {
		t.Fatalf("second join: %v allocated=%d", err, f.quota(cloudOwner).Allocated)
	}
	if access := f.access(cloudOwner); len(access.Members) != 3 {
		t.Fatalf("members = %+v", access.Members)
	}
	// The owner keeps writing on their own authority.
	ownerSave := sharedQuerySaveRequest(cloudProject, "save-2")
	ownerSave.Query.ID = "invoices"
	if _, err := f.service.SaveSharedProjectQuery(context.Background(), cloudOwner, cloudSpace, ownerSave); err != nil {
		t.Fatalf("owner save_query: %v", err)
	}
	// The protected-project inventory still proves complete.
	basis, err := f.service.sharing.inventory.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "acct-owner")
	if err != nil || basis.Allocated != 1 {
		t.Fatalf("inventory = %+v, %v", basis, err)
	}
}

// AC: join-owner-quota (quota full) and join-refused-no-side-effects
func TestCloudProjectJoinRefusedWritesNothing(t *testing.T) {
	for name, setup := range map[string]func(*cloudFixture){
		"free owner":       func(*cloudFixture) {},
		"owner quota full": func(f *cloudFixture) { f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(5)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCloudFixture(t)
			setup(f)
			invite := f.invite(cloudOwner, "viewer")
			if got := f.eligibility(cloudFriend, invite, invite.Pin); got.Allowed || got.Reason != "plan_required" || got.UpgradeURL != "https://example.com/pro" {
				t.Fatalf("eligibility = %+v", got)
			}
			before := f.snapshot(f.contact(1))
			_, err := f.join(cloudFriend, invite)
			var planRequired *CloudProjectPlanRequiredError
			if !errors.As(err, &planRequired) || planRequired.UpgradeURL != "https://example.com/pro" || !errors.Is(err, ErrCloudProjectPlanRequired) || planRequired.Error() == "" {
				t.Fatalf("join = %v", err)
			}
			if after := f.snapshot(f.contact(1)); after != before {
				t.Fatalf("a refused join wrote:\nbefore %s\nafter  %s", before, after)
			}
			if f.invites.claims != 0 {
				t.Fatal("a refused join claimed the invite")
			}
			// The invite still validates, and after the joiner gets Pro the same call succeeds.
			f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
			if _, err := f.join(cloudFriend, invite); err != nil {
				t.Fatalf("join after upgrade: %v", err)
			}
		})
	}
}

// AC: join-owner-quota (two joiners race for the last slot)
func TestCloudProjectJoinRaceForLastSlot(t *testing.T) {
	f := newCloudFixture(t)
	f.seedProject(cloudSpace, "proj2")
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(4))
	first := f.inviteTo(cloudOwner, cloudSpace, cloudProject, "viewer")
	second := f.inviteTo(cloudOwner, cloudSpace, "proj2", "viewer")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, join := range []func() error{
		func() error { _, err := f.joinTo(cloudFriend, cloudSpace, cloudProject, first); return err },
		func() error { _, err := f.joinTo(cloudFriend2, cloudSpace, "proj2", second); return err },
	} {
		wg.Add(1)
		go func(i int, join func() error) {
			defer wg.Done()
			errs[i] = join()
		}(i, join)
	}
	wg.Wait()
	joined := 0
	for _, err := range errs {
		switch {
		case err == nil:
			joined++
		case !errors.Is(err, ErrCloudProjectPlanRequired):
			t.Fatalf("unexpected join error: %v", err)
		}
	}
	if joined != 1 || f.quota(cloudOwner).Allocated != 5 {
		t.Fatalf("joined=%d allocated=%d errs=%v", joined, f.quota(cloudOwner).Allocated, errs)
	}
}

// AC: join-owner-quota (a failed claim frees the slot; a stale reservation is released)
func TestCloudProjectReservationReleaseAndStaleCleanup(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(4))
	invite := f.invite(cloudOwner, "viewer")
	f.invites.claimErr = errInjected
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, errInjected) {
		t.Fatalf("failed claim: %v", err)
	}
	if q := f.quota(cloudOwner); q.Allocated != 4 || len(f.project(cloudSpace, cloudProject).QuotaReservations) != 0 {
		t.Fatalf("failed claim kept its slot: allocated=%d", q.Allocated)
	}
	f.invites.claimErr = nil
	if _, err := f.join(cloudFriend, invite); err != nil || f.quota(cloudOwner).Allocated != 5 {
		t.Fatalf("join after a failed claim: %v", err)
	}

	// A reservation left behind by a crash is released by the next join.
	g := newCloudFixture(t)
	g.seedPro(cloudOwner, g.now.Add(24*time.Hour), count(4))
	crashed := g.invite(cloudOwner, "viewer")
	if _, _, err := g.service.reserveCloudJoin(context.Background(), cloudFriend, "acct-friend", "acct-owner", CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: crashed.InviteID, Pin: crashed.Pin}, g.now); err != nil {
		t.Fatal(err)
	}
	next := g.invite(cloudOwner, "viewer")
	if got := g.eligibility(cloudFriend2, next, next.Pin); !got.Allowed {
		t.Fatalf("a fresh reservation does not count: %+v", got)
	}
	g.now = g.now.Add(time.Hour)
	if _, err := g.join(cloudFriend2, next); err != nil {
		t.Fatalf("join after a stale reservation: %v", err)
	}
	project := g.project(cloudSpace, cloudProject)
	if _, kept := project.QuotaReservations[crashed.InviteID]; kept || g.quota(cloudOwner).Allocated != 5 {
		t.Fatalf("stale reservation kept: %+v allocated=%d", project.QuotaReservations, g.quota(cloudOwner).Allocated)
	}
}

// A released project slot passes to another live reservation on the project.
func TestCloudProjectReleasePassesProjectSlot(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	first, second := f.invite(cloudOwner, "viewer"), f.invite(cloudOwner, "viewer")
	ctx := context.Background()
	for _, j := range []struct {
		user   string
		invite CloudProjectInviteResult
	}{{cloudFriend, first}, {cloudFriend2, second}} {
		if _, _, err := f.service.reserveCloudJoin(ctx, j.user, "acct-"+j.user, "acct-owner", CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: j.invite.InviteID}, f.now); err != nil {
			t.Fatal(err)
		}
	}
	project := f.project(cloudSpace, cloudProject)
	if slot := project.QuotaSlot; slot == nil || slot.InviteID != first.InviteID || f.quota(cloudOwner).Allocated != 1 {
		t.Fatalf("the first reservation should hold the project slot: %+v", slot)
	}
	if got := project.QuotaReservations[first.InviteID]; got == nil || got.UserID != cloudFriend {
		t.Fatalf("reservation = %+v", got)
	}
	if err := f.service.releaseCloudReservation(ctx, cloudFriend, "acct-owner", CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: first.InviteID}, f.now); err != nil {
		t.Fatal(err)
	}
	if slot := f.project(cloudSpace, cloudProject).QuotaSlot; slot == nil || slot.InviteID != second.InviteID || slot.UserID != cloudFriend2 || f.quota(cloudOwner).Allocated != 1 {
		t.Fatalf("heir slot = %+v allocated=%d", slot, f.quota(cloudOwner).Allocated)
	}
	if _, err := f.join(cloudFriend2, second); err != nil {
		t.Fatal(err)
	}
	if admission := f.ownerAdmission(); admission == nil || admission.CommandID != second.InviteID || f.project(cloudSpace, cloudProject).QuotaSlot != nil || f.quota(cloudOwner).Allocated != 1 {
		t.Fatalf("admission = %+v", admission)
	}
	// Releasing someone else's or a missing reservation changes nothing.
	if err := f.service.releaseCloudReservation(ctx, cloudFriend, "acct-owner", CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: "nope"}, f.now); err != nil {
		t.Fatal(err)
	}
}

// B1: a non-slot owner-quota reservation that finalizes first still writes the
// admission and takes over the slot, so the slot holder's failed claim (or its
// crash and stale cleanup) never decrements the owner's quota.
func TestCloudProjectNonSlotJoinFinalizesFirst(t *testing.T) {
	for _, crash := range []bool{false, true} {
		f := newCloudFixture(t)
		f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
		slotHolder, other := f.invite(cloudOwner, "viewer"), f.invite(cloudOwner, "viewer")
		ctx := context.Background()
		if _, _, err := f.service.reserveCloudJoin(ctx, cloudFriend, "acct-friend", "acct-owner", CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: slotHolder.InviteID}, f.now); err != nil {
			t.Fatal(err)
		}
		if _, err := f.join(cloudFriend2, other); err != nil {
			t.Fatal(err)
		}
		admission := f.ownerAdmission()
		project := f.project(cloudSpace, cloudProject)
		if admission == nil || admission.CommandID != other.InviteID || project.QuotaSlot != nil || f.quota(cloudOwner).Allocated != 1 {
			t.Fatalf("crash=%v: admission=%+v slot=%+v allocated=%d", crash, admission, project.QuotaSlot, f.quota(cloudOwner).Allocated)
		}
		if crash {
			// The slot holder never returns; the next join cleans its reservation up.
			f.now = f.now.Add(time.Hour)
			if _, err := f.join("friend3", f.invite(cloudOwner, "viewer")); err != nil {
				t.Fatal(err)
			}
		} else if err := f.service.releaseCloudReservation(ctx, cloudFriend, "acct-owner", CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: slotHolder.InviteID}, f.now); err != nil {
			t.Fatal(err)
		}
		if q := f.quota(cloudOwner).Allocated; q != 1 {
			t.Fatalf("crash=%v: allocated = %d after the slot holder left", crash, q)
		}
		if _, err := f.service.ListSharedProjectQueries(ctx, cloudFriend2, cloudSpace, cloudProject); err != nil {
			t.Fatalf("crash=%v: owner-quota member locked out: %v", crash, err)
		}
		if basis, err := f.service.sharing.inventory.CompleteProtectedProjectBasis(ctx, "live", "datatug", "acct-owner"); err != nil || basis.Allocated != 1 {
			t.Fatalf("crash=%v: reseed basis = %+v, %v", crash, basis, err)
		}
	}
}

// B2: a Pro user who opens a forwarded link never takes over the Free joiner's
// reservation, so the owner pays nothing for a Pro-only project.
func TestCloudProjectProJoinerNeverTakesOverAReservation(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	f.seedPro(cloudFriend2, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	ctx := context.Background()
	if _, _, err := f.service.reserveCloudJoin(ctx, cloudFriend, "acct-friend", "acct-owner", CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID}, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.join(cloudFriend2, invite); err != nil {
		t.Fatal(err)
	}
	project := f.project(cloudSpace, cloudProject)
	if member := project.Members[f.contact(1)]; member == nil || member.UserID != cloudFriend2 || member.Basis != "joiner_pro" {
		t.Fatalf("member = %+v", member)
	}
	if f.ownerAdmission() != nil {
		t.Fatal("a Pro joiner's finalize wrote the owner's admission")
	}
	if got := project.QuotaReservations[invite.InviteID]; got == nil || got.UserID != cloudFriend {
		t.Fatalf("the Free joiner's reservation was taken over: %+v", got)
	}
	// Its slot returns to the owner once the stale reservation is released.
	f.now = f.now.Add(time.Hour)
	if _, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), CloudProjectInviteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op-next"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.join("friend3", CloudProjectInviteResult{InviteID: "inv2", Pin: "4321"}); err != nil {
		t.Fatal(err)
	}
	if f.quota(cloudOwner).Allocated != 1 || f.ownerAdmission() == nil {
		t.Fatalf("allocated = %d", f.quota(cloudOwner).Allocated)
	}
}

// Finalize re-verifies the owner's Pro, and charges the slot itself when the
// reservation's slot was already released.
func TestCloudProjectFinalizeRechecksOwnerPlanAndQuota(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	invite := f.invite(cloudOwner, "viewer")
	command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: invite.Pin}
	ctx := context.Background()
	if _, _, err := f.service.reserveCloudJoin(ctx, cloudFriend, "acct-friend", "acct-owner", command, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.invites.ClaimInvite(userCtx(cloudFriend), cloudSpace, invite.InviteID, invite.Pin); err != nil {
		t.Fatal(err)
	}
	f.updateProject(update.DeleteByFieldPath("quotaSlot"))
	qr, _ := models4datatug.NewProtectedProjectQuotaRecord("live", "datatug", "acct-owner")
	f.setRecord(qr.Key(), &models4datatug.ProtectedProjectQuota{Version: 1, Mode: "live", Product: "datatug", PayerID: "acct-owner", BasisDigest: "seeded", Allocated: 5, Revision: 3})
	if _, err := f.service.finalizeCloudJoin(ctx, cloudFriend, "acct-owner", models4datatug.CloudJoinBasisOwnerQuota, command, f.now); !errors.Is(err, ErrCloudProjectPlanRequired) {
		t.Fatalf("full quota at finalize: %v", err)
	}
	f.setRecord(qr.Key(), &models4datatug.ProtectedProjectQuota{Version: 1, Mode: "live", Product: "datatug", PayerID: "acct-owner", BasisDigest: "seeded", Allocated: 2, Revision: 3})
	if _, err := f.service.finalizeCloudJoin(ctx, cloudFriend, "acct-owner", models4datatug.CloudJoinBasisOwnerQuota, command, f.now); err != nil {
		t.Fatal(err)
	}
	if q := f.quota(cloudOwner); q.Allocated != 3 || q.Revision != 4 || f.ownerAdmission().QuotaRevision != 4 {
		t.Fatalf("quota = %+v", q)
	}

	// An owner whose Pro ended before finalize gets 402, never a free admission.
	g := newCloudFixture(t)
	g.seedPro(cloudOwner, g.now.Add(time.Minute), count(0))
	second := g.invite(cloudOwner, "viewer")
	gc := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: second.InviteID, Pin: second.Pin}
	if _, _, err := g.service.reserveCloudJoin(ctx, cloudFriend, "acct-friend", "acct-owner", gc, g.now); err != nil {
		t.Fatal(err)
	}
	g.now = g.now.Add(2 * time.Minute) // The reservation is still live; the owner's Pro is not.
	var planRequired *CloudProjectPlanRequiredError
	if _, err := g.join(cloudFriend, second); !errors.As(err, &planRequired) || g.ownerAdmission() != nil {
		t.Fatalf("ended owner plan at finalize: %v", err)
	}
	// The refused finalize gave back the reservation and its slot, and spent the invite.
	if project := g.project(cloudSpace, cloudProject); len(project.QuotaReservations) != 0 || project.QuotaSlot != nil || g.quota(cloudOwner).Allocated != 0 || project.Invites[second.InviteID] != nil {
		t.Fatalf("refused finalize kept quota: %+v allocated=%d", project.CloudProjectSharing, g.quota(cloudOwner).Allocated)
	}
	// A missing quota record at finalize fails closed.
	g.seedPro(cloudOwner, g.now.Add(time.Hour), nil)
	third := g.invite(cloudOwner, "viewer")
	gc = CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: third.InviteID, Pin: third.Pin}
	if _, _, err := g.service.reserveCloudJoin(ctx, cloudFriend, "acct-friend", "acct-owner", gc, g.now); err != nil {
		t.Fatal(err)
	}
	if err := g.invites.ClaimInvite(userCtx(cloudFriend), cloudSpace, third.InviteID, third.Pin); err != nil {
		t.Fatal(err)
	}
	g.deleteRecord(qr.Key())
	if _, err := g.service.finalizeCloudJoin(ctx, cloudFriend, "acct-owner", models4datatug.CloudJoinBasisOwnerQuota, gc, g.now); !errors.Is(err, ErrProtectedProjectQuota) {
		t.Fatalf("missing quota at finalize: %v", err)
	}
}

// A Pro owner without a quota record is seeded from the complete inventory.
func TestCloudProjectJoinSeedsMissingOwnerQuota(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	if access := f.access(cloudOwner); access.Pending[0].WouldJoin != "allowed" {
		t.Fatalf("wouldJoin = %+v", access.Pending)
	}
	if got := f.eligibility(cloudFriend, invite, invite.Pin); !got.Allowed || got.Basis != "owner_quota" {
		t.Fatalf("eligibility = %+v", got)
	}
	if f.quota(cloudOwner) != nil {
		t.Fatal("eligibility wrote a quota record")
	}
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatal(err)
	}
	if q := f.quota(cloudOwner); q == nil || q.Allocated != 1 {
		t.Fatalf("seeded quota = %+v", q)
	}
}

// A stale reservation of the caller's own is decided again from current plans:
// after the owner's Pro lapsed the retry gets 402 and writes nothing; while the
// owner is still Pro it is renewed without a second charge.
func TestCloudProjectStaleOwnReservationIsDecidedAgain(t *testing.T) {
	for _, ownerStillPro := range []bool{false, true} {
		f := newCloudFixture(t)
		paidUntil := f.now.Add(30 * time.Minute)
		if ownerStillPro {
			paidUntil = f.now.Add(48 * time.Hour)
		}
		f.seedPro(cloudOwner, paidUntil, count(0))
		invite := f.invite(cloudOwner, "viewer")
		command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: invite.Pin}
		if _, _, err := f.service.reserveCloudJoin(context.Background(), cloudFriend, "acct-friend", "acct-owner", command, f.now); err != nil {
			t.Fatal(err)
		}
		f.now = f.now.Add(24 * time.Hour)
		before := f.snapshot(f.contact(1))
		_, err := f.join(cloudFriend, invite)
		if !ownerStillPro {
			if !errors.Is(err, ErrCloudProjectPlanRequired) || f.snapshot(f.contact(1)) != before || f.invites.claims != 0 {
				t.Fatalf("stale own reservation under a lapsed owner: %v", err)
			}
			continue
		}
		if err != nil || f.quota(cloudOwner).Allocated != 1 || f.ownerAdmission() == nil {
			t.Fatalf("renewed reservation: %v allocated=%d", err, f.quota(cloudOwner).Allocated)
		}
	}
	// A stale own reservation that is renewed rewrites reservedAt and its slot.
	g := newCloudFixture(t)
	g.seedPro(cloudOwner, g.now.Add(48*time.Hour), count(0))
	invite := g.invite(cloudOwner, "viewer")
	command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID}
	for range 2 {
		if _, _, err := g.service.reserveCloudJoin(context.Background(), cloudFriend, "acct-friend", "acct-owner", command, g.now); err != nil {
			t.Fatal(err)
		}
		g.now = g.now.Add(time.Hour)
	}
	project := g.project(cloudSpace, cloudProject)
	renewed := dal.NormalizeTime(g.now.Add(-time.Hour))
	if r := project.QuotaReservations[invite.InviteID]; r == nil || !r.ReservedAt.Equal(renewed) || project.QuotaSlot == nil || !project.QuotaSlot.ReservedAt.Equal(renewed) || g.quota(cloudOwner).Allocated != 1 {
		t.Fatalf("renewal = %+v slot=%+v allocated=%d", r, project.QuotaSlot, g.quota(cloudOwner).Allocated)
	}
}

// AC: join-refused-for-unavailable-project
func TestCloudProjectJoinRefusedForUnavailableProject(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	paidUpdate(t, f.db, f.projectKeyForTest(), "archived", &models4datatug.Created{At: f.now})
	before := f.snapshot(f.contact(1))
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectUnavailable) {
		t.Fatalf("archived join: %v", err)
	}
	if got := f.eligibility(cloudFriend, invite, invite.Pin); got.Allowed || got.Reason != "project_unavailable" {
		t.Fatalf("archived eligibility = %+v", got)
	}
	if after := f.snapshot(f.contact(1)); after != before || f.invites.claims != 0 {
		t.Fatal("a join of an archived project wrote")
	}
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, f.projectKeyForTest())
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectUnavailable) {
		t.Fatalf("deleted join: %v", err)
	}
	if got := f.eligibility(cloudFriend, invite, invite.Pin); got.Reason != "project_unavailable" {
		t.Fatalf("deleted eligibility = %+v", got)
	}
}

func (f *cloudFixture) projectKeyForTest() *record.Key {
	r, _ := models4datatug.NewSharedLinkedProjectRecord(cloudSpace, cloudProject)
	return r.Key()
}

// AC: ai-eligibility-rules
func TestCloudProjectAIEligibilityRules(t *testing.T) {
	f := newCloudFixture(t)
	ctx := context.Background()
	eligibility := func(user string) (ProjectAIEligibility, error) {
		return f.service.ReadSharedProjectAIEligibility(ctx, user, cloudSpace, cloudProject)
	}
	// Free owner of a private project: their own Free allowance.
	if got, err := eligibility(cloudOwner); err != nil || !got.AIAllowed {
		t.Fatalf("free owner = %+v, %v", got, err)
	}
	// A Pro member is metered on their own plan.
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	if _, err := f.join(cloudFriend, f.invite(cloudOwner, "viewer")); err != nil {
		t.Fatal(err)
	}
	if got, err := eligibility(cloudFriend); err != nil || !got.AIAllowed {
		t.Fatalf("pro member = %+v, %v", got, err)
	}
	// After the member's Pro ends, the Free owner's plan does not cover them.
	f.now = f.now.Add(48 * time.Hour)
	if got, err := eligibility(cloudFriend); err != nil || got.AIAllowed || got.Reason != "plan_required" {
		t.Fatalf("member on a free owner's plan = %+v, %v", got, err)
	}
	// With a Pro owner, that member is sponsored by the owner's plan.
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	if got, err := eligibility(cloudFriend); err != nil || !got.AIAllowed {
		t.Fatalf("member on a pro owner's plan = %+v, %v", got, err)
	}
	// A member admitted under the owner's quota is counted on the owner's plan.
	if _, err := f.join(cloudFriend2, f.invite(cloudOwner, "viewer")); err != nil {
		t.Fatal(err)
	}
	if got, err := eligibility(cloudFriend2); err != nil || !got.AIAllowed {
		t.Fatalf("owner-quota member = %+v, %v", got, err)
	}
	if _, err := eligibility("stranger"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("stranger: %v", err)
	}
}

func TestDecideCloudJoinCountsOnlyOwnerQuotaCollaborators(t *testing.T) {
	at := sharedTestTime
	pro := cloudOwnerQuota{access: &currentPaidProjectAccess{projectLimit: 2, contactLimit: 3}}
	members := map[string]*models4datatug.CloudProjectMember{
		"a":    {UserID: "ua", Basis: models4datatug.CloudJoinBasisOwnerQuota},
		"gone": {UserID: "ug", Basis: models4datatug.CloudJoinBasisOwnerQuota},
		"b":    {UserID: "ub", Basis: models4datatug.CloudJoinBasisJoinerPro},
		"c":    {UserID: "uc", Basis: models4datatug.CloudJoinBasisJoinerPro},
		"nil":  nil,
	}
	sharing := models4datatug.CloudProjectSharing{Members: members}
	// "gone" left the Space; "ua" joined again elsewhere would be another contact.
	parties := map[string]*cloudProjectParty{"ua": {contact: cloudContactRef(cloudSpace, "a")}, "ub": {contact: cloudContactRef(cloudSpace, "b")}}
	current := currentOwnerQuotaMembers(sharing, parties)
	if current != 1 || sharing.OwnerQuotaMembers() != 2 {
		t.Fatalf("current owner-quota members = %d (recorded %d)", current, sharing.OwnerQuotaMembers())
	}
	if moved := currentOwnerQuotaMembers(sharing, map[string]*cloudProjectParty{"ua": {contact: cloudContactRef(cloudSpace, "other")}}); moved != 0 {
		t.Fatalf("a member's record on a contact they no longer hold counted: %d", moved)
	}
	if got := decideCloudJoin(false, pro, 2, current, sharing, true, "x", at, time.Minute); !got.allowed || got.projectSlot {
		t.Fatalf("pro joiners and removed members must not count: %+v", got)
	}
	sharing.QuotaReservations = map[string]*models4datatug.CloudProjectQuotaReservation{"r": {ReservedAt: at}}
	if got := decideCloudJoin(false, pro, 2, current, sharing, true, "x", at, time.Minute); got.allowed || got.reason != "owner_quota_full" {
		t.Fatalf("a fresh reservation must count: %+v", got)
	}
	if got := decideCloudJoin(false, pro, 2, 0, models4datatug.CloudProjectSharing{}, false, "x", at, time.Minute); got.allowed || got.reason != "owner_quota_full" {
		t.Fatalf("project slots full: %+v", got)
	}
	if got := decideCloudJoin(false, cloudOwnerQuota{}, 0, 0, sharing, false, "x", at, time.Minute); got.reason != "needs_pro" {
		t.Fatalf("free owner: %+v", got)
	}
}
