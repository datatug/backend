// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/contactus/backend/facade4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

// joinedCloudFriend creates a cloud project and admits friendID on the
// owner's quota through the real contactus and invitus facades. It returns
// the project, the friend's Space contact and the friend's context.
func joinedCloudFriend(t *testing.T, friendID string) (*facade4datatug.SharedProjectService, facade4datatug.CloudProjectRef, string, facade.ContextWithUser, facade.ContextWithUser) {
	t.Helper()
	db, _ := projectContactFixture(t)
	client := dbmodels.RemoteClientInfo{HostOrApp: "datatug.app", RemoteAddr: "127.0.0.1"}
	userContext := func(user string) facade.ContextWithUser {
		return facade.NewContextWithUserID(context.WithValue(facade.WithSneatDB(context.Background(), db), remoteClientKey{}, client), user)
	}
	ownerCtx, friendCtx := userContext(projectActorTestID), userContext(friendID)
	ref, err := cloudProjectService(t, db).CreateCloudProject(ownerCtx, facade4datatug.CloudProjectCreateCommand{ActorID: projectActorTestID, CommandID: "removal", Title: "Removal"})
	if err != nil {
		t.Fatal(err)
	}
	sharing := rootsSharingService(t, db, db, time.Now().UTC())
	invite, err := sharing.CreateCloudProjectInvite(ownerCtx, facade4datatug.CloudProjectInviteCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, OperationID: "removal-invite", Role: "contributor"})
	if err != nil {
		t.Fatal(err)
	}
	seedSignedInUser(t, db, friendID, client)
	if _, err := sharing.JoinCloudProject(friendCtx, facade4datatug.CloudProjectJoinCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, InviteID: invite.InviteID, Pin: invite.Pin}); err != nil {
		t.Fatalf("join_project: %v", err)
	}
	access, err := sharing.ReadCloudProjectAccess(ownerCtx, projectActorTestID, ref.SpaceID, ref.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(access.Members, func(m facade4datatug.CloudProjectAccessMember) bool {
		return m.Basis == models4datatug.CloudJoinBasisOwnerQuota
	})
	if i < 0 {
		t.Fatalf("no owner-quota member: %+v", access.Members)
	}
	return sharing, ref, access.Members[i].ContactID, ownerCtx, friendCtx
}

// cloudGatesAdmitting returns the DataTug gates that admit user.
func cloudGatesAdmitting(ctx context.Context, s *facade4datatug.SharedProjectService, user string, ref facade4datatug.CloudProjectRef) []string {
	var admitted []string
	if _, err := s.ReadSharedProjectSummary(ctx, user, ref.SpaceID, ref.ProjectID); err == nil {
		admitted = append(admitted, "summary")
	}
	if _, err := s.ListSharedProjectQueries(ctx, user, ref.SpaceID, ref.ProjectID); err == nil {
		admitted = append(admitted, "all_queries")
	}
	if _, err := s.ReadProjectConnectionCatalog(ctx, user, ref.SpaceID, ref.ProjectID); err == nil {
		admitted = append(admitted, "connection_catalog")
	}
	if access, err := s.ReadCloudProjectAccess(ctx, user, ref.SpaceID, ref.ProjectID); err == nil && access.You != "" {
		admitted = append(admitted, "project_access")
	}
	if ai, err := s.ReadSharedProjectAIEligibility(ctx, user, ref.SpaceID, ref.ProjectID); err == nil && ai.AIAllowed {
		admitted = append(admitted, "ai_eligibility")
	}
	return admitted
}

// An owner who removes a joined member through Sneat's own remove_space_member
// revokes their DataTug access, although the member's contact keeps its
// status, user link and role edge.
func TestCloudProjectMemberRemovedThroughSneatLosesDataTugAccess(t *testing.T) {
	const friendID = "removed_friend"
	sharing, ref, contactID, ownerCtx, friendCtx := joinedCloudFriend(t, friendID)
	if got := cloudGatesAdmitting(friendCtx, sharing, friendID, ref); len(got) != 5 {
		t.Fatalf("a joined member was admitted only by %v", got)
	}
	if err := facade4contactus.RemoveSpaceMember(ownerCtx, dto4contactus.ContactRequest{SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(ref.SpaceID)}, ContactID: contactID}); err != nil {
		t.Fatalf("remove_space_member: %v", err)
	}
	contact, err := dal4contactus.GetContactByID(ownerCtx, mustSneatDB(t, ownerCtx), coretypes.SpaceID(ref.SpaceID), contactID)
	if err != nil || contact.Data.UserID != friendID || contact.Data.Status != dbmodels.StatusActive {
		t.Fatalf("remove_space_member is expected to keep the contact's user and status: %+v, %v", contact.Data, err)
	}
	if got := cloudGatesAdmitting(friendCtx, sharing, friendID, ref); len(got) != 0 {
		t.Fatalf("a member removed through Sneat was still admitted by %v", got)
	}
	access, err := sharing.ReadCloudProjectAccess(ownerCtx, projectActorTestID, ref.SpaceID, ref.ProjectID)
	if err != nil || len(access.Members) != 1 || access.Members[0].Basis != models4datatug.CloudJoinBasisOwner {
		t.Fatalf("owner's project_access after the removal = %+v, %v", access, err)
	}
}

// LeaveSpace runs contactus' real remove_space_member as the member removing
// their own contact: the member leaves the Space and the contact loses its
// member role; a second call writes nothing.
func TestProjectInvitesLeaveSpaceIsRealSelfRemoval(t *testing.T) {
	const friendID = "leaving_friend"
	_, ref, contactID, ownerCtx, friendCtx := joinedCloudFriend(t, friendID)
	db := mustSneatDB(t, ownerCtx)
	for range 2 {
		if err := ProjectInvites(db).LeaveSpace(friendCtx, ref.SpaceID, contactID); err != nil {
			t.Fatalf("leave: %v", err)
		}
		space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(ref.SpaceID))
		if err := db.Get(context.Background(), space.Record); err != nil || space.Data.HasUserID(friendID) || !space.Data.HasUserID(projectActorTestID) {
			t.Fatalf("Space users after leave = %v, %v", space.Data.UserIDs, err)
		}
		contact, err := dal4contactus.GetContactByID(ownerCtx, db, coretypes.SpaceID(ref.SpaceID), contactID)
		if err != nil || slices.Contains(contact.Data.Roles, const4contactus.SpaceMemberRoleMember) || contact.Data.UserID != friendID {
			t.Fatalf("contact after leave = %+v, %v", contact.Data, err)
		}
		user := dbo4userus.NewUserEntry(friendID)
		if err := db.Get(context.Background(), user.Record); err != nil || user.Data.GetUserSpaceInfoByID(coretypes.SpaceID(ref.SpaceID)) != nil {
			t.Fatalf("the leaving user's record still lists the Space: %v", err)
		}
	}
}

func mustSneatDB(t *testing.T, ctx context.Context) dal.DB {
	t.Helper()
	db, err := facade.GetSneatDB(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// Any Space member may add the member role to any contact through contactus
// update_contact. That restores a removed member's contact role, but not their
// place in the Space's userIDs, which is what every DataTug gate requires.
func TestCloudProjectMemberRoleRestoredByAnotherMemberGrantsNothing(t *testing.T) {
	const friendID, otherID = "removed_friend", "other_friend"
	sharing, ref, contactID, ownerCtx, friendCtx := joinedCloudFriend(t, friendID)
	db := mustSneatDB(t, ownerCtx)
	client := dbmodels.RemoteClientInfo{HostOrApp: "datatug.app", RemoteAddr: "127.0.0.1"}
	otherCtx := facade.NewContextWithUserID(context.WithValue(facade.WithSneatDB(context.Background(), db), remoteClientKey{}, client), otherID)
	invite, err := sharing.CreateCloudProjectInvite(ownerCtx, facade4datatug.CloudProjectInviteCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, OperationID: "other-invite", Role: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	seedSignedInUser(t, db, otherID, client)
	if _, err := sharing.JoinCloudProject(otherCtx, facade4datatug.CloudProjectJoinCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, InviteID: invite.InviteID, Pin: invite.Pin}); err != nil {
		t.Fatalf("second join: %v", err)
	}
	space := dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(ref.SpaceID)}
	if err := facade4contactus.RemoveSpaceMember(ownerCtx, dto4contactus.ContactRequest{SpaceRequest: space, ContactID: contactID}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := facade4contactus.UpdateContact(otherCtx, dto4contactus.UpdateContactRequest{
		ContactRequest: dto4contactus.ContactRequest{SpaceRequest: space, ContactID: contactID},
		Roles:          &dto4contactus.SetRolesRequest{Add: []string{const4contactus.SpaceMemberRoleMember}},
	}); err != nil {
		t.Fatalf("update_contact by another member: %v", err)
	}
	contact, err := dal4contactus.GetContactByID(ownerCtx, db, coretypes.SpaceID(ref.SpaceID), contactID)
	if err != nil || !slices.Contains(contact.Data.Roles, const4contactus.SpaceMemberRoleMember) || contact.Data.UserID != friendID {
		t.Fatalf("the member role was not restored, so this test proves nothing: %+v, %v", contact.Data, err)
	}
	if got := cloudGatesAdmitting(friendCtx, sharing, friendID, ref); len(got) != 0 {
		t.Fatalf("a removed member whose role another member restored was admitted by %v", got)
	}
	if got := cloudGatesAdmitting(otherCtx, sharing, otherID, ref); len(got) != 5 {
		t.Fatalf("the remaining member was admitted only by %v", got)
	}
}

// hookedInvites is the real invitus and contactus port with a step run after
// the claim and a LeaveSpace that can be made to fail.
type hookedInvites struct {
	facade4datatug.CloudProjectInvitePort
	afterClaim func()
	leaveErr   error
}

func (h *hookedInvites) ClaimInvite(ctx facade.ContextWithUser, spaceID, inviteID, pin string) error {
	if err := h.CloudProjectInvitePort.ClaimInvite(ctx, spaceID, inviteID, pin); err != nil {
		return err
	}
	if h.afterClaim != nil {
		h.afterClaim()
	}
	return nil
}

func (h *hookedInvites) LeaveSpace(ctx facade.ContextWithUser, spaceID, contactID string) error {
	if h.leaveErr != nil {
		return h.leaveErr
	}
	return h.CloudProjectInvitePort.LeaveSpace(ctx, spaceID, contactID)
}

// A member removed through Sneat comes back through a new invite, with the real
// contactus and invitus. From the claim on, when they are back in the Space's
// userIDs, nothing of the old role remains: not when the finalize is refused
// and the undo's LeaveSpace fails, and not after a join that completes.
func TestCloudProjectRejoinThroughSneatHoldsNoOldAccess(t *testing.T) {
	const friendID = "returning_friend"
	sharing, ref, oldContact, ownerCtx, friendCtx := joinedCloudFriend(t, friendID)
	db := mustSneatDB(t, ownerCtx)
	space := dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(ref.SpaceID)}
	if err := facade4contactus.RemoveSpaceMember(ownerCtx, dto4contactus.ContactRequest{SpaceRequest: space, ContactID: oldContact}); err != nil {
		t.Fatal(err)
	}
	inSpace := func() bool {
		t.Helper()
		entry := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(ref.SpaceID))
		if err := db.Get(context.Background(), entry.Record); err != nil {
			t.Fatal(err)
		}
		return entry.Data.HasUserID(friendID)
	}
	oldAccessGone := func(when string) {
		t.Helper()
		if got := cloudGatesAdmitting(friendCtx, sharing, friendID, ref); len(got) != 0 {
			t.Fatalf("%s: admitted by %v", when, got)
		}
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := db.Get(context.Background(), projectRecord); err != nil {
			t.Fatal(err)
		}
		contactRecord, graph := models4datatug.NewProjectContactLinkageRecord(contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(ref.SpaceID), ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: oldContact}})
		if err := db.Get(context.Background(), contactRecord); err != nil {
			t.Fatal(err)
		}
		if project.Members[oldContact] != nil || len(graph.Related) != 0 {
			t.Fatalf("%s: old member %+v, contact graph %+v", when, project.Members[oldContact], graph)
		}
	}
	invites := &hookedInvites{CloudProjectInvitePort: ProjectInvites(db)}
	if err := sharing.EnableCloudProjectSharing(facade4datatug.CloudProjectSharingOptions{Invites: invites, AppOrigin: "https://datatug.app", InventoryQuery: db}); err != nil {
		t.Fatal(err)
	}
	if err := sharing.ConfigureCloudProjectLifecycle(CloudProjectLifecycle()); err != nil {
		t.Fatal(err)
	}
	refused, err := sharing.CreateCloudProjectInvite(ownerCtx, facade4datatug.CloudProjectInviteCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, OperationID: "rejoin-refused", Role: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	archive := func(archived bool) {
		t.Helper()
		if err := sharing.SetCloudProjectArchived(ownerCtx, projectActorTestID, facade4datatug.CloudProjectArchiveCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Archived: archived}); err != nil {
			t.Fatal(err)
		}
	}
	leaveFailed := errors.New("leave failed")
	claimed := false
	invites.leaveErr = leaveFailed
	invites.afterClaim = func() {
		claimed = true
		if !inSpace() {
			t.Fatal("the claim did not put the member back in the Space's userIDs")
		}
		oldAccessGone("after the claim")
		archive(true)
	}
	command := facade4datatug.CloudProjectJoinCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, InviteID: refused.InviteID, Pin: refused.Pin}
	if _, err := sharing.JoinCloudProject(friendCtx, command); !errors.Is(err, leaveFailed) || !claimed {
		t.Fatalf("refused finalize, failed undo: %v, claimed=%v", err, claimed)
	}
	if !inSpace() {
		t.Fatal("a failed undo should leave the member in the Space")
	}
	oldAccessGone("after the failed undo")
	// The retry repeats the undo, this time for real.
	invites.leaveErr, invites.afterClaim = nil, nil
	if _, err := sharing.JoinCloudProject(friendCtx, command); !errors.Is(err, facade4datatug.ErrCloudProjectUnavailable) {
		t.Fatalf("retried refusal: %v", err)
	}
	if inSpace() {
		t.Fatal("the retried undo left the member in the Space")
	}
	archive(false)

	// A join that completes holds the new role only, on the new contact.
	again, err := sharing.CreateCloudProjectInvite(ownerCtx, facade4datatug.CloudProjectInviteCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, OperationID: "rejoin", Role: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := sharing.JoinCloudProject(friendCtx, facade4datatug.CloudProjectJoinCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, InviteID: again.InviteID, Pin: again.Pin})
	if err != nil || result.Role != "viewer" {
		t.Fatalf("re-join: %+v, %v", result, err)
	}
	newMemberOnly := func() {
		t.Helper()
		access, err := sharing.ReadCloudProjectAccess(ownerCtx, projectActorTestID, ref.SpaceID, ref.ProjectID)
		if err != nil || len(access.Members) != 2 {
			t.Fatalf("members after the re-join = %+v, %v", access.Members, err)
		}
		for _, member := range access.Members {
			if member.ContactID == oldContact {
				t.Fatalf("the old contact is still a member: %+v", member)
			}
			if member.Basis != models4datatug.CloudJoinBasisOwner && (member.Role != "viewer" || member.Basis != models4datatug.CloudJoinBasisOwnerQuota) {
				t.Fatalf("the re-joined member = %+v", member)
			}
		}
	}
	newMemberOnly()
	if access, err := sharing.ReadCloudProjectAccess(friendCtx, friendID, ref.SpaceID, ref.ProjectID); err != nil || access.You != "viewer" {
		t.Fatalf("the re-joined member's access = %+v, %v", access, err)
	}
}
