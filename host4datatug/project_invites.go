// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/contactus/backend/facade4contactus"
	"github.com/sneat-co/sneat-core-modules/invitus/dbo4invitus"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/briefs4contactus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/strongo/strongoapp/with"
)

// InvitedFriendTitle names the Space contact create_invite writes before the
// friend joins; the claim fills in the friend's own name.
const InvitedFriendTitle = "Invited friend"

// ProjectJoinInviteGate gates every invite into a dedicated project Space:
// create_cloud_project stamps it on the Space (SpaceDbo.InviteGate), and
// create_invite stamps a Space older than that (gateProjectSpace). invitus
// stamps it on every invite minted there by any route, and Sneat's generic
// accept_personal_invite refuses those with 403 invite_gated. A friend joins
// only through join_project, which checks their plan first and claims with
// AllowGate (founder 2026-10-29: "Gate the invites").
const ProjectJoinInviteGate = "datatug.project_join"

// The Sneat facades, as seams for tests.
var (
	getInviteContact      = dal4contactus.GetContactByID
	createInviteContact   = facade4contactus.CreateContact
	createInviteToContact = facade4invitus.CreateOrReuseInviteToContact
	getPersonalInvite     = facade4invitus.GetPersonalInviteByID
	claimPersonalInvite   = facade4invitus.ClaimPersonalInviteWithOptions
	leaveInviteSpace      = facade4contactus.RemoveSpaceMember
	ensureProjectGate     = gateProjectSpace
)

// remoteClientForInvites is the request client WithRemoteClient put on the
// context. invitus stamps it on the invite (created.client) and on a
// first-time joiner's user record, and refuses a record without it, so an
// empty value made every real create_invite fail validation.
func remoteClientForInvites(ctx context.Context) dbmodels.RemoteClientInfo {
	client, _ := ctx.Value(remoteClientKey{}).(dbmodels.RemoteClientInfo)
	return client
}

// ProjectInvites binds DataTug's cloud-project invite port to the contactus
// create_member and remove_space_member and the invitus personal-invite
// facades, called in-process.
func ProjectInvites(db dal.DB) facade4datatug.CloudProjectInvitePort { return projectInvites{db: db} }

type projectInvites struct{ db dal.DB }

func (p projectInvites) CreateMemberInvite(ctx facade.ContextWithUser, request facade4datatug.CloudProjectInviteRequest) (facade4datatug.CloudProjectInviteTicket, error) {
	var ticket facade4datatug.CloudProjectInviteTicket
	// Before anything is minted, so the invite below carries the gate and a long PIN.
	if err := ensureProjectGate(ctx, p.db, request.SpaceID, request.ProjectID); err != nil {
		return ticket, err
	}
	spaceRequest := dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(request.SpaceID)}
	if existing, err := getInviteContact(ctx, p.db, spaceRequest.SpaceID, request.ContactID); err == nil {
		// Adopt only the contact an earlier attempt wrote: a Space member with no
		// user yet, as create_member leaves it.
		if existing.Data == nil || existing.Data.UserID != "" || !slices.Contains(existing.Data.Roles, const4contactus.SpaceMemberRoleMember) {
			return ticket, facade4datatug.ErrSharedProjectConflict
		}
	} else {
		if !record.IsNotFound(err) {
			return ticket, err
		}
		// create_member's contact, written under the operation's contact ID so a
		// retry adopts it: a person with the Space member role and no user.
		person := dto4contactus.CreatePersonRequest{ContactBase: briefs4contactus.ContactBase{
			ContactBrief: briefs4contactus.ContactBrief{Type: briefs4contactus.ContactTypePerson, Title: InvitedFriendTitle, Gender: dbmodels.GenderUnknown, AgeGroup: dbmodels.AgeGroupUnknown},
			Status:       briefs4contactus.ContactStatusActive,
		}}
		if _, err := createInviteContact(ctx, false, dto4contactus.CreateContactRequest{
			SpaceRequest: spaceRequest, Type: briefs4contactus.ContactTypePerson, Status: briefs4contactus.ContactStatusActive,
			RolesField: with.RolesField{Roles: []string{const4contactus.SpaceMemberRoleMember}},
			Person:     &person, ContactID: request.ContactID,
		}); err != nil {
			return ticket, err
		}
	}
	// invitus reuses the contact's pending link invite from this inviter, so a
	// retry gets the same invite and pin, unless that invite's PIN is too short
	// for the Space's gate: invitus then revokes it and mints a new one. It stamps
	// the Space's gate on the invite.
	created, err := createInviteToContact(ctx, facade4invitus.InviteContactRequest{
		ContactRequest: facade4invitus.ContactRequest{SpaceRequest: spaceRequest, ContactID: request.ContactID},
		To:             dbo4invitus.InviteTo{InviteContact: dbo4invitus.InviteContact{Channel: "link", ContactID: request.ContactID, Title: InvitedFriendTitle}},
		Message:        request.Message,
	}, func() dbmodels.RemoteClientInfo { return remoteClientForInvites(ctx) })
	if err != nil {
		return ticket, err
	}
	if created.Invite.Data == nil {
		return ticket, facade4datatug.ErrCloudProjectSharingUnavailable
	}
	return facade4datatug.CloudProjectInviteTicket{InviteID: created.Invite.ID, Pin: created.Invite.Data.Pin, ContactID: request.ContactID}, nil
}

func (p projectInvites) ReadInvite(ctx context.Context, spaceID, inviteID string) (facade4datatug.CloudProjectInviteState, error) {
	var state facade4datatug.CloudProjectInviteState
	invite, err := getPersonalInvite(ctx, p.db, inviteID)
	if err != nil {
		if record.IsNotFound(err) {
			return state, facade4datatug.ErrCloudProjectInviteInvalid
		}
		return state, err
	}
	if invite.Data == nil || invite.Data.To == nil || string(invite.Data.SpaceID) != spaceID {
		return state, facade4datatug.ErrCloudProjectInviteInvalid
	}
	toUserID := invite.Data.To.UserID
	if toUserID == "" {
		toUserID = invite.Data.ToUserID
	}
	return facade4datatug.CloudProjectInviteState{
		ContactID: invite.Data.To.ContactID, Pin: invite.Data.Pin, Status: string(invite.Data.Status),
		FromUserID: invite.Data.FromUserID, ToUserID: toUserID, Expires: invite.Data.Expires,
	}, nil
}

func (p projectInvites) ClaimInvite(ctx facade.ContextWithUser, spaceID, inviteID, pin string) error {
	_, err := claimPersonalInvite(ctx, facade4invitus.ClaimPersonalInviteRequest{
		SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(spaceID)},
		ClaimInviteRequest: facade4invitus.ClaimInviteRequest{
			InviteRequest: facade4invitus.InviteRequest{InviteID: inviteID, Pin: pin},
			Operation:     facade4invitus.InviteClaimOperationAccept,
			RemoteClient:  remoteClientForInvites(ctx),
		},
	}, facade4invitus.AllowGate(ProjectJoinInviteGate))
	return err
}

// LeaveSpace ends the caller's Space membership through the contact they
// claimed, with contactus' remove_space_member: removing one's own contact is
// its "leave the space" action. It removes the contact's member role, so a
// contact no longer bound to the caller as a member means the caller already
// left, and the call writes nothing.
func (p projectInvites) LeaveSpace(ctx facade.ContextWithUser, spaceID, contactID string) error {
	contact, err := getInviteContact(ctx, p.db, coretypes.SpaceID(spaceID), contactID)
	if err != nil {
		if record.IsNotFound(err) {
			return nil
		}
		return err
	}
	if contact.Data == nil || contact.Data.UserID != ctx.User().GetUserID() || !slices.Contains(contact.Data.Roles, const4contactus.SpaceMemberRoleMember) {
		return nil
	}
	return leaveInviteSpace(ctx, dto4contactus.ContactRequest{SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(spaceID)}, ContactID: contactID})
}
