// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/adapters/dalgo2memory"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

type cloudEmptyUser struct{}

func (cloudEmptyUser) GetUserID() string { return "" }

func (f *cloudFixture) updateProject(updates ...update.Update) {
	f.t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, f.projectKeyForTest(), updates)
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *cloudFixture) setRecord(key *record.Key, data any) {
	f.t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(key, data))
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *cloudFixture) deleteRecord(key *record.Key) {
	f.t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, key)
	}); err != nil {
		f.t.Fatal(err)
	}
}

// addEdge gives contactID (bound to user) a role edge on the project, outside the join flow.
func (f *cloudFixture) addEdge(contactID, user, role string, reciprocal bool) {
	f.t.Helper()
	project := f.project(cloudSpace, cloudProject)
	graph := cloneProjectLinkage(project.WithRelatedAndIDs)
	_, _ = graph.ApplyDirectedRelationshipAndID(f.now, cloudOwner, coretypes.SpaceID(cloudSpace), contract4linkage.RelationshipItemRolesCommand{ItemRef: cloudContactRef(cloudSpace, contactID).ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{role}}})
	f.updateProject(update.ByFieldPath([]string{"related"}, graph.Related), update.ByFieldPath([]string{"relatedIDs"}, graph.RelatedIDs))
	contactGraph := emptyProjectLinkage()
	if reciprocal {
		_, _ = contactGraph.ApplyDirectedRelationshipAndID(f.now, cloudOwner, coretypes.SpaceID(cloudSpace), contract4linkage.RelationshipItemRolesCommand{ItemRef: cloudProjectRef(cloudSpace, cloudProject).ItemRef, Add: &contract4linkage.RolesCommand{RolesToItem: []string{role}}})
	}
	r, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(cloudSpace, contactID))
	f.setRecord(r.Key(), &cloudTestContact{WithRelatedAndIDs: contactGraph, UserID: user, Active: true, Title: "Edge " + user})
}

func TestCloudProjectSharingRejectsInvalidRequests(t *testing.T) {
	f := newCloudFixture(t)
	owner := userCtx(cloudOwner)
	for _, command := range []CloudProjectInviteCommand{
		{SpaceID: cloudSpace, ProjectID: cloudProject},
		{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op", Role: "owner"},
		{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op", Channel: "sms"},
	} {
		if _, err := f.service.CreateCloudProjectInvite(owner, command); !errors.Is(err, ErrCloudProjectSharingInvalid) {
			t.Fatalf("%+v: %v", command, err)
		}
	}
	if _, err := f.service.CreateCloudProjectInvite(facade.NewContextWithUser(context.Background(), cloudEmptyUser{}), CloudProjectInviteCommand{}); !errors.Is(err, ErrCloudProjectSharingUnavailable) {
		t.Fatalf("anonymous invite: %v", err)
	}
	bad := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: "bad/id", Pin: "1"}
	if _, err := f.service.JoinCloudProject(userCtx(cloudFriend), bad); !errors.Is(err, ErrCloudProjectSharingInvalid) {
		t.Fatalf("invalid join: %v", err)
	}
	if _, err := f.service.JoinCloudProject(userCtx(cloudFriend), CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: "inv1"}); !errors.Is(err, ErrCloudProjectSharingInvalid) {
		t.Fatalf("join without pin: %v", err)
	}
	if _, err := f.service.JoinCloudProject(facade.NewContextWithUser(context.Background(), cloudEmptyUser{}), bad); !errors.Is(err, ErrCloudProjectSharingUnavailable) {
		t.Fatalf("anonymous join: %v", err)
	}
	if _, err := f.service.CloudProjectJoinEligibility(context.Background(), cloudFriend, bad); !errors.Is(err, ErrCloudProjectSharingInvalid) {
		t.Fatalf("invalid eligibility: %v", err)
	}
	if _, err := f.service.CloudProjectJoinEligibility(context.Background(), "", bad); !errors.Is(err, ErrCloudProjectSharingUnavailable) {
		t.Fatalf("anonymous eligibility: %v", err)
	}
	if _, err := f.service.ReadCloudProjectAccess(context.Background(), "", cloudSpace, cloudProject); !errors.Is(err, ErrCloudProjectSharingUnavailable) {
		t.Fatalf("anonymous access: %v", err)
	}
	if _, err := f.service.ReadCloudProjectAccess(context.Background(), cloudFriend, cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("stranger access: %v", err)
	}
	if _, err := f.join(cloudOwner, f.invite(cloudOwner, "viewer")); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("owner joining own project: %v", err)
	}
	if _, err := f.join(cloudFriend, CloudProjectInviteResult{InviteID: "unknown", Pin: "1"}); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("unknown invite: %v", err)
	}
	if _, err := f.join(cloudFriend, CloudProjectInviteResult{InviteID: "inv1", Pin: "0000"}); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("wrong pin: %v", err)
	}
	if got := CloudProjectInviteMessage(" ", "T"); got != `Someone invited you to the DataTug project "T"` {
		t.Fatalf("message = %q", got)
	}
}

func TestEnableCloudProjectSharingRequiresHostComposition(t *testing.T) {
	f := newCloudFixture(t)
	invites := &fakeCloudInvites{}
	for _, options := range []CloudProjectSharingOptions{
		{AppOrigin: "https://datatug.app", InventoryQuery: f.db},
		{Invites: invites, AppOrigin: "ftp://datatug.app", InventoryQuery: f.db},
		{Invites: invites, AppOrigin: "https://datatug.app"},
	} {
		if err := f.service.EnableCloudProjectSharing(options); !errors.Is(err, ErrCloudProjectSharingUnavailable) {
			t.Fatalf("%+v: %v", options, err)
		}
	}
	if err := f.service.EnableCloudProjectSharing(CloudProjectSharingOptions{Invites: invites, AppOrigin: "http://localhost:4200", InventoryQuery: f.db, ReservationTTL: time.Second}); err != nil || f.service.sharing.ttl != time.Second {
		t.Fatalf("localhost origin: %v", err)
	}
	var nilService *SharedProjectService
	if err := nilService.EnableCloudProjectSharing(CloudProjectSharingOptions{}); !errors.Is(err, ErrCloudProjectSharingUnavailable) {
		t.Fatal(err)
	}
}

func TestCloudProjectInvitePortFailures(t *testing.T) {
	f := newCloudFixture(t)
	invite := f.invite(cloudOwner, "viewer")
	f.invites.readErr = errInjected
	if _, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), CloudProjectInviteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op-1"}); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("replay with unreadable invite: %v", err)
	}
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("join with unreadable invite: %v", err)
	}
	f.invites.readErr = nil
	f.invites.createErr = errInjected
	if _, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), CloudProjectInviteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op-2"}); !errors.Is(err, errInjected) {
		t.Fatalf("create failure: %v", err)
	}
	f.invites.createErr, f.invites.badTicket = nil, true
	if _, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), CloudProjectInviteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op-3"}); !errors.Is(err, ErrCloudProjectSharingUnavailable) {
		t.Fatalf("bad ticket: %v", err)
	}
	// An expired, declined or foreign-contact invite does not validate.
	f.invites.badTicket = false
	state := f.invites.invites[invite.InviteID]
	state.Expires = f.now
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("expired: %v", err)
	}
	state.Expires, state.Status = time.Time{}, "declined"
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("declined: %v", err)
	}
}

// A claim that succeeded before a crash is resumed: the accepted invite still
// validates for the same user, and finalizing completes the join.
func TestCloudProjectJoinResumesAfterClaim(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	f.invites.acceptThenFail = true
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, errInjected) {
		t.Fatalf("crashed claim: %v", err)
	}
	f.invites.acceptThenFail = false
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatalf("resumed join: %v", err)
	}
	if _, _, err := f.service.reserveCloudJoin(context.Background(), cloudFriend, "acct-friend", "acct-owner", CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID}, f.now); err != nil {
		t.Fatalf("reserve after join: %v", err)
	}
}

func TestCloudProjectFinalizeRefusesInconsistentState(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	invite := f.invite(cloudOwner, "viewer")
	command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID}
	ctx := context.Background()
	if _, err := f.service.finalizeCloudJoin(ctx, cloudFriend, "acct-owner", models4datatug.CloudJoinBasisJoinerPro, CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: "gone"}, f.now); !errors.Is(err, ErrCloudProjectInviteInvalid) {
		t.Fatalf("missing invite: %v", err)
	}
	if _, err := f.service.finalizeCloudJoin(ctx, cloudFriend, "acct-owner", models4datatug.CloudJoinBasisJoinerPro, command, f.now); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("unclaimed contact: %v", err)
	}
	if err := f.invites.ClaimInvite(userCtx(cloudFriend), cloudSpace, invite.InviteID, invite.Pin); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.finalizeCloudJoin(ctx, cloudFriend, "acct-owner", models4datatug.CloudJoinBasisOwnerQuota, command, f.now); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("released reservation: %v", err)
	}
	f.updateProject(update.ByFieldPath([]string{"invites", invite.InviteID, "role"}, "admin"))
	if _, err := f.service.finalizeCloudJoin(ctx, cloudFriend, "acct-owner", models4datatug.CloudJoinBasisJoinerPro, command, f.now); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("unknown role: %v", err)
	}
}

func TestCloudProjectPartiesFailClosed(t *testing.T) {
	cases := map[string]struct {
		mutate func(*cloudFixture)
		want   error
	}{
		"non-reciprocal edge":    {func(f *cloudFixture) { f.addEdge("c2", "edge-user", "viewer", false) }, ErrSharedProjectConflict},
		"one user, two contacts": {func(f *cloudFixture) { f.addEdge("c2", cloudOwner, "viewer", true) }, ErrSharedProjectUnauthorized},
		"two owners":             {func(f *cloudFixture) { f.addEdge("c2", "other-owner", "owner", true) }, ErrSharedProjectConflict},
		"no owner": {func(f *cloudFixture) {
			r, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(cloudSpace, "owner-contact"))
			f.deleteRecord(r.Key())
		}, ErrSharedProjectUnauthorized},
		"malformed graph": {func(f *cloudFixture) {
			f.updateProject(update.ByFieldPath([]string{"related", "contactus", "contacts", "owner-contact", "rolesToItem"}, map[string]any{"owner": map[string]any{"created": map[string]any{"at": "2026-10-06T13:00:00Z", "by": "x"}}}))
		}, ErrSharedProjectConflict},
		"not a cloud project": {func(f *cloudFixture) { f.updateProject(update.ByFieldPath([]string{"connectionCatalog"}, "")) }, ErrSharedProjectUnauthorized},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newCloudFixture(t)
			c.mutate(f)
			if _, err := f.service.ReadCloudProjectAccess(context.Background(), cloudOwner, cloudSpace, cloudProject); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
	// An unclaimed contact with an edge, and a contact edge outside the join
	// flow, are not members: edge-user is a user of the Space with a current,
	// reciprocal edge, but has no members record, so project_access skips them.
	f := newCloudFixture(t)
	f.addEdge("c2", "", "viewer", true)
	f.addEdge("c3", "edge-user", "viewer", true)
	if err := setCloudTestSpaceUser(context.Background(), f.db, cloudSpace, "edge-user", true); err != nil {
		t.Fatal(err)
	}
	f.invite(cloudOwner, "viewer")
	f.invite(cloudOwner, "viewer")
	f.updateProject(update.ByFieldPath([]string{"invites", "nil-invite"}, nil))
	f.updateProject(update.ByFieldPath([]string{"related", "contactus", "contacts", "no-roles"}, map[string]any{}))
	access := f.access(cloudOwner)
	if len(access.Members) != 1 || len(access.Pending) != 2 || access.Pending[0].InviteID != "inv1" {
		t.Fatalf("access = %+v", access)
	}
	if _, err := f.service.ListSharedProjectQueries(context.Background(), "edge-user", cloudSpace, cloudProject); err == nil {
		// Private projects never admit a non-owner.
		t.Fatal("edge-only contact read a private project")
	}
}

func TestCloudProjectQueryAccessRefusesBrokenMemberBasis(t *testing.T) {
	setup := func(t *testing.T) *cloudFixture {
		f := newCloudFixture(t)
		f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
		if _, err := f.join(cloudFriend, f.invite(cloudOwner, "viewer")); err != nil {
			t.Fatal(err)
		}
		return f
	}
	for name, mutate := range map[string]func(*cloudFixture){
		"member user mismatch": func(f *cloudFixture) {
			f.updateProject(update.ByFieldPath([]string{"members", f.contact(1), "userID"}, "someone-else"))
		},
		"unknown basis": func(f *cloudFixture) {
			f.updateProject(update.ByFieldPath([]string{"members", f.contact(1), "basis"}, "gift"))
		},
		"owner admission missing": func(f *cloudFixture) {
			r, _ := models4datatug.NewProjectAdmissionRecord(cloudSpace, cloudProject)
			f.deleteRecord(r.Key())
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			mutate(f)
			if _, err := f.service.ListSharedProjectQueries(context.Background(), cloudFriend, cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
				t.Fatalf("read: %v", err)
			}
		})
	}
	f := setup(t)
	r, admission := models4datatug.NewProjectAdmissionRecord(cloudSpace, cloudProject)
	if err := f.db.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	admission.RequestDigest = "forged"
	f.setRecord(r.Key(), admission)
	if _, err := f.service.ListSharedProjectQueries(context.Background(), cloudFriend, cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("forged admission: %v", err)
	}
	// A Pro joiner's write check follows that joiner's current plan.
	access := sharedProjectQueryAccess{cloud: &cloudWriteBasis{basis: models4datatug.CloudJoinBasisJoinerPro, userID: cloudFriend2}}
	if err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		return f.service.verifyCloudProjectWrite(ctx, tx, access, f.now)
	}); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("ended joiner write: %v", err)
	}
}

func TestCloudProjectQuotaAndPlanEvidenceFailClosed(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	invite := f.invite(cloudOwner, "viewer")
	qr, _ := models4datatug.NewProtectedProjectQuotaRecord("live", "datatug", "acct-owner")
	f.setRecord(qr.Key(), &models4datatug.ProtectedProjectQuota{Version: 1, Mode: "live", Product: "datatug", PayerID: "acct-other", BasisDigest: "x", Revision: 1})
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrProtectedProjectQuota) {
		t.Fatalf("foreign quota: %v", err)
	}
	// Malformed owner plan evidence is an error, never a Free plan.
	g := newCloudFixture(t)
	g.setRecord(cloudTestOwnerKey("acct-owner"), &cloudTestOwnerRecord{Fence: PlanOwnerFence{Mode: "live", Family: "datatug", AccountID: "acct-owner", OwnerSubscriptionID: "sub"}})
	if _, err := g.join(cloudFriend, g.invite(cloudOwner, "viewer")); !errors.Is(err, ErrPlanEffectUnproved) {
		t.Fatalf("malformed owner plan: %v", err)
	}
	// A joiner without a personal account holds no plan.
	h := newCloudFixture(t)
	h.seedPro(cloudOwner, h.now.Add(24*time.Hour), count(0))
	hInvite := h.invite(cloudOwner, "viewer")
	if got := h.eligibility("no-account", hInvite, hInvite.Pin); !got.Allowed || got.Basis != "owner_quota" {
		t.Fatalf("no-account eligibility = %+v", got)
	}
	// An owner admission whose sponsor plan is malformed fails the member's AI read.
	k := newCloudFixture(t)
	k.seedPro(cloudFriend, k.now.Add(24*time.Hour), nil)
	if _, err := k.join(cloudFriend, k.invite(cloudOwner, "viewer")); err != nil {
		t.Fatal(err)
	}
	k.now = k.now.Add(48 * time.Hour)
	k.setRecord(cloudTestOwnerKey("acct-owner"), &cloudTestOwnerRecord{Fence: PlanOwnerFence{Mode: "live", Family: "datatug", AccountID: "acct-owner", OwnerSubscriptionID: "sub"}})
	if _, err := k.service.ReadSharedProjectAIEligibility(context.Background(), cloudFriend, cloudSpace, cloudProject); !errors.Is(err, ErrPlanEffectUnproved) {
		t.Fatalf("member AI with malformed owner plan: %v", err)
	}
}

func TestCloudProjectSeedingFailsWithIncompleteInventory(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	// A protected legacy project without an admission makes the inventory unprovable.
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, value := models4datatug.NewSharedProjectRecord(cloudSpace, "legacy")
		value.Title, value.Access = "Legacy", models4datatug.AccessProtected
		return tx.Insert(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.join(cloudFriend, invite); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("join: %v", err)
	}
	if _, err := f.service.CloudProjectJoinEligibility(context.Background(), cloudFriend, CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: invite.Pin}); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("eligibility: %v", err)
	}
	if _, err := f.service.ReadCloudProjectAccess(context.Background(), cloudOwner, cloudSpace, cloudProject); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("access: %v", err)
	}
	authority := cloudOwnerBasisAuthority{service: f.service, ownerID: cloudOwner, payerID: "acct-owner", at: f.now}
	if err := authority.VerifyInitialProtectedProjectBasisInTransaction(context.Background(), nil, "x", "live", "datatug", "acct-owner", InitialProtectedProjectBasis{Digest: "d"}); !errors.Is(err, ErrProtectedProjectQuota) {
		t.Fatalf("authority binding: %v", err)
	}
}

func TestCloudProjectAIEligibilityFallsBackForOtherProjects(t *testing.T) {
	f := newCloudFixture(t)
	ctx := context.Background()
	if _, err := f.service.ReadSharedProjectAIEligibility(ctx, cloudOwner, cloudSpace, "missing"); err == nil {
		t.Fatal("missing project")
	}
	f.updateProject(update.ByFieldPath([]string{"connectionCatalog"}, ""))
	if _, err := f.service.ReadSharedProjectAIEligibility(ctx, cloudOwner, cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("legacy private project keeps the existing refusal: %v", err)
	}
	f.updateProject(update.ByFieldPath([]string{"connectionCatalog"}, models4datatug.ConnectionCatalogOwn), update.ByFieldPath([]string{"userIDs"}, []string{"x"}))
	if _, err := f.service.ReadSharedProjectAIEligibility(ctx, cloudOwner, cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("malformed cloud project: %v", err)
	}
}

func TestReleaseCloudReservationPropagatesFaults(t *testing.T) {
	for _, kind := range []string{"Get", "Update"} {
		for skip := 0; ; skip++ {
			f := newCloudFixture(t)
			f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
			invite := f.invite(cloudOwner, "viewer")
			command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID}
			if _, _, err := f.service.reserveCloudJoin(context.Background(), cloudFriend, "acct-friend", "acct-owner", command, f.now); err != nil {
				t.Fatal(err)
			}
			seen, triggered := 0, false
			f.service.db = shareFaultDB{DB: f.db, kind: kind, skip: skip, seen: &seen, triggered: &triggered}
			err := f.service.releaseCloudReservation(context.Background(), cloudFriend, "acct-owner", command, f.now)
			if !triggered {
				break
			}
			if err == nil {
				t.Fatalf("%s fault #%d swallowed", kind, skip+1)
			}
		}
	}
	// A slot already returned leaves the counter at zero.
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	invite := f.invite(cloudOwner, "viewer")
	command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID}
	if _, _, err := f.service.reserveCloudJoin(context.Background(), cloudFriend, "acct-friend", "acct-owner", command, f.now); err != nil {
		t.Fatal(err)
	}
	qr, _ := models4datatug.NewProtectedProjectQuotaRecord("live", "datatug", "acct-owner")
	f.setRecord(qr.Key(), &models4datatug.ProtectedProjectQuota{Version: 1, Mode: "live", Product: "datatug", PayerID: "acct-owner", BasisDigest: "x", Revision: 2})
	if err := f.service.releaseCloudReservation(context.Background(), cloudFriend, "acct-owner", command, f.now); err != nil || f.quota(cloudOwner).Allocated != 0 {
		t.Fatalf("release: %v", err)
	}
}

// run_query and the other unchanged gates stay refused on a protected cloud
// project, for its owner and its members alike.
func TestProtectedCloudProjectRefusesServerExecution(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	if _, err := f.join(cloudFriend, f.invite(cloudOwner, "contributor")); err != nil {
		t.Fatal(err)
	}
	if f.project(cloudSpace, cloudProject).Access != models4datatug.AccessProtected {
		t.Fatal("project should be protected")
	}
	if err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		for _, user := range []string{cloudOwner, cloudFriend} {
			if err := refusePrivateProjectExecution(ctx, tx, user, cloudSpace, cloudProject); !errors.Is(err, ErrDetectiveUnauthorized) {
				t.Fatalf("run_query for %s: %v", user, err)
			}
			if _, err := f.service.readSharedProjectQueryAccess(ctx, tx, user, cloudSpace, cloudProject, false); !errors.Is(err, ErrSharedProjectUnauthorized) {
				t.Fatalf("unchanged gate for %s: %v", user, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A member who widens their own edge, or adds owner to it, is admitted by no gate.
func TestProtectedCloudGateIgnoresSelfWidenedEdges(t *testing.T) {
	for role, want := range map[string]error{"contributor": ErrSharedProjectUnauthorized, "owner": ErrSharedProjectConflict} {
		t.Run(role, func(t *testing.T) {
			f := newCloudFixture(t)
			f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
			if _, err := f.join(cloudFriend, f.invite(cloudOwner, "viewer")); err != nil {
				t.Fatal(err)
			}
			contact := cloudContactRef(cloudSpace, f.contact(1))
			project := f.project(cloudSpace, cloudProject)
			graph := cloneProjectLinkage(project.WithRelatedAndIDs)
			_, _ = graph.ApplyDirectedRelationshipAndID(f.now, cloudFriend, coretypes.SpaceID(cloudSpace), contract4linkage.RelationshipItemRolesCommand{ItemRef: contact.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{role}}})
			f.updateProject(update.ByFieldPath([]string{"related"}, graph.Related), update.ByFieldPath([]string{"relatedIDs"}, graph.RelatedIDs))
			r, _ := models4datatug.NewProjectContactLinkageRecord(contact)
			stored := new(cloudTestContact)
			if err := f.db.Get(context.Background(), record.NewRecordWithData(r.Key(), stored)); err != nil {
				t.Fatal(err)
			}
			_, _ = stored.ApplyDirectedRelationshipAndID(f.now, cloudFriend, coretypes.SpaceID(cloudSpace), contract4linkage.RelationshipItemRolesCommand{ItemRef: cloudProjectRef(cloudSpace, cloudProject).ItemRef, Add: &contract4linkage.RolesCommand{RolesToItem: []string{role}}})
			f.setRecord(r.Key(), stored)
			if _, err := f.service.SaveSharedProjectQuery(context.Background(), cloudFriend, cloudSpace, sharedQuerySaveRequest(cloudProject, "save-1")); !errors.Is(err, want) {
				t.Fatalf("save after self-added %s: %v", role, err)
			}
		})
	}
}

func TestCloudGateRefusesCloudProjectsNeitherPrivateNorProtected(t *testing.T) {
	f := newCloudFixture(t)
	f.updateProject(update.ByFieldPath([]string{"access"}, "public"))
	if _, err := f.service.ListSharedProjectQueries(context.Background(), cloudOwner, cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("public cloud project: %v", err)
	}
}

func TestCloudProjectInviteIdempotentAcrossBothTransactions(t *testing.T) {
	f := newCloudFixture(t)
	command := CloudProjectInviteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op-retry"}
	raw := f.service.db
	seen, triggered := 0, false
	f.service.db = shareFaultDB{DB: raw, kind: "Update", seen: &seen, triggered: &triggered}
	if _, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), command); !errors.Is(err, errInjected) || !triggered {
		t.Fatalf("failed second transaction: %v", err)
	}
	f.service.db = raw
	first, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), command)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), command)
	if err != nil || again != first || f.invites.seq != 1 || len(f.invites.contacts) != 1 {
		t.Fatalf("retry wrote a second contact or invite: %+v %+v seq=%d", first, again, f.invites.seq)
	}
	if f.contact(1) != models4datatug.CloudInviteContactID(cloudProject, "op-retry") {
		t.Fatalf("contact %q is not derived from the operation", f.contact(1))
	}
	// Once that invite is accepted, the operation cannot mint another.
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	if _, err := f.join(cloudFriend, first); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), command); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("reused operation after acceptance: %v", err)
	}
	// An archived project takes no invites.
	f.updateProject(update.ByFieldPath([]string{"archived"}, &models4datatug.Created{At: f.now}))
	if _, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), CloudProjectInviteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op-archived"}); !errors.Is(err, ErrCloudProjectUnavailable) {
		t.Fatalf("archived invite: %v", err)
	}
}

func TestCloudProjectSlotEdgeCases(t *testing.T) {
	ctx := context.Background()
	// The owner's view counts an expired slot as free.
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(5))
	f.updateProject(update.ByFieldPath([]string{"quotaSlot"}, &models4datatug.CloudProjectQuotaSlot{InviteID: "gone", UserID: "x", ReservedAt: f.now.Add(-time.Hour)}))
	f.invite(cloudOwner, "viewer")
	if access := f.access(cloudOwner); access.Pending[0].WouldJoin != "allowed" {
		t.Fatalf("an expired slot still counted: %+v", access.Pending)
	}

	// An expired slot on a project that already has an admission is cleared without a refund.
	g := newCloudFixture(t)
	g.seedPro(cloudOwner, g.now.Add(24*time.Hour), count(0))
	if _, err := g.join(cloudFriend, g.invite(cloudOwner, "viewer")); err != nil {
		t.Fatal(err)
	}
	g.updateProject(update.ByFieldPath([]string{"quotaSlot"}, &models4datatug.CloudProjectQuotaSlot{InviteID: "gone", UserID: "x", ReservedAt: g.now.Add(-time.Hour)}))
	if _, err := g.join(cloudFriend2, g.invite(cloudOwner, "viewer")); err != nil {
		t.Fatal(err)
	}
	if g.project(cloudSpace, cloudProject).QuotaSlot != nil || g.quota(cloudOwner).Allocated != 1 {
		t.Fatalf("slot=%+v allocated=%d", g.project(cloudSpace, cloudProject).QuotaSlot, g.quota(cloudOwner).Allocated)
	}

	// A failed quota charge at finalize fails the finalize.
	for skip := 0; ; skip++ {
		h := newCloudFixture(t)
		h.seedPro(cloudOwner, h.now.Add(24*time.Hour), count(0))
		invite := h.invite(cloudOwner, "viewer")
		command := CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: invite.Pin}
		if _, _, err := h.service.reserveCloudJoin(ctx, cloudFriend, "acct-friend", "acct-owner", command, h.now); err != nil {
			t.Fatal(err)
		}
		if err := h.invites.ClaimInvite(userCtx(cloudFriend), cloudSpace, invite.InviteID, invite.Pin); err != nil {
			t.Fatal(err)
		}
		h.updateProject(update.DeleteByFieldPath("quotaSlot"))
		seen, triggered := 0, false
		h.service.db = shareFaultDB{DB: h.db, kind: "Update", skip: skip, seen: &seen, triggered: &triggered}
		_, err := h.service.finalizeCloudJoin(ctx, cloudFriend, "acct-owner", models4datatug.CloudJoinBasisOwnerQuota, command, h.now)
		if !triggered {
			break
		}
		if err == nil {
			t.Fatalf("finalize update fault #%d swallowed", skip+1)
		}
	}
}

// A party read that fails answers ErrSharedProjectQueryUnavailable with the
// sentinel's own message, yet keeps a contention abort recognisable, so the
// transaction runner retries it instead of failing the call.
func TestSharedProjectQueryUnavailableKeepsTheCause(t *testing.T) {
	err := sharedProjectQueryUnavailable(dalgo2memory.ErrTransactionConflict)
	if !errors.Is(err, ErrSharedProjectQueryUnavailable) || !dalgo2memory.IsTransactionConflict(err) || err.Error() != ErrSharedProjectQueryUnavailable.Error() {
		t.Fatalf("wrapped read error = %v", err)
	}
}

// A party whose contact linkage graph is invalid fails closed.
func TestCloudProjectPartiesRejectInvalidContactGraph(t *testing.T) {
	f := newCloudFixture(t)
	f.addEdge("c-bad", cloudFriend, "viewer", true)
	r, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(cloudSpace, "c-bad"))
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, r.Key(), []update.Update{update.ByFieldPath([]string{"relatedIDs"}, []string{"bogus"})})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ReadCloudProjectAccess(context.Background(), cloudOwner, cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("invalid contact graph: %v", err)
	}
}
