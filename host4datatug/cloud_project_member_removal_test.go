// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/contactus/backend/facade4contactus"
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
