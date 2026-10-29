// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dbo4contactus"
	"github.com/sneat-co/sneat-core-modules/invitus/dbo4invitus"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

func swapInviteFacades(t *testing.T) {
	t.Helper()
	member, invite, get, claim := createInviteMember, createInviteToContact, getPersonalInvite, claimPersonalInvite
	t.Cleanup(func() {
		createInviteMember, createInviteToContact, getPersonalInvite, claimPersonalInvite = member, invite, get, claim
	})
}

func TestProjectInvitesCreateMemberThenLinkInvite(t *testing.T) {
	swapInviteFacades(t)
	ctx := facade.NewContextWithUserID(context.Background(), "owner")
	var memberRequest dal4contactus.CreateMemberRequest
	var inviteRequest facade4invitus.InviteContactRequest
	createInviteMember = func(_ facade.ContextWithUser, r dal4contactus.CreateMemberRequest) (dal4contactus.ContactEntry, error) {
		memberRequest = r
		return dal4contactus.NewContactEntryWithData("s1", "c1", new(dbo4contactus.ContactDbo)), nil
	}
	createInviteToContact = func(_ facade.ContextWithUser, r facade4invitus.InviteContactRequest, remote func() dbmodels.RemoteClientInfo) (facade4invitus.CreateInviteResponse, error) {
		inviteRequest = r
		_ = remote()
		return facade4invitus.CreateInviteResponse{Invite: facade4invitus.NewInviteEntryWithDbo("inv1", &dbo4invitus.InviteDbo{Pin: "4321"})}, nil
	}
	ticket, err := ProjectInvites(nil).CreateMemberInvite(ctx, facade4datatug.CloudProjectInviteRequest{SpaceID: "s1", ProjectID: "p1", Message: "Olga invited you"})
	if err != nil || ticket != (facade4datatug.CloudProjectInviteTicket{InviteID: "inv1", Pin: "4321", ContactID: "c1"}) {
		t.Fatalf("ticket = %+v, %v", ticket, err)
	}
	if memberRequest.SpaceID != "s1" || memberRequest.UserID != "" || memberRequest.Status != "active" || memberRequest.Title != InvitedFriendTitle {
		t.Fatalf("member request = %+v", memberRequest)
	}
	if inviteRequest.ContactID != "c1" || inviteRequest.To.Channel != "link" || inviteRequest.To.ContactID != "c1" || inviteRequest.Message != "Olga invited you" || inviteRequest.Send {
		t.Fatalf("invite request = %+v", inviteRequest)
	}
	// The real facades validate exactly these requests first.
	if err := memberRequest.Validate(); err != nil {
		t.Fatalf("create_member would refuse: %v", err)
	}
	if err := inviteRequest.Validate(); err != nil {
		t.Fatalf("invitus would refuse: %v", err)
	}

	createInviteToContact = func(facade.ContextWithUser, facade4invitus.InviteContactRequest, func() dbmodels.RemoteClientInfo) (facade4invitus.CreateInviteResponse, error) {
		return facade4invitus.CreateInviteResponse{}, nil
	}
	if _, err := ProjectInvites(nil).CreateMemberInvite(ctx, facade4datatug.CloudProjectInviteRequest{SpaceID: "s1"}); !errors.Is(err, facade4datatug.ErrCloudProjectSharingUnavailable) {
		t.Fatalf("empty invite: %v", err)
	}
	boom := errors.New("boom")
	createInviteToContact = func(facade.ContextWithUser, facade4invitus.InviteContactRequest, func() dbmodels.RemoteClientInfo) (facade4invitus.CreateInviteResponse, error) {
		return facade4invitus.CreateInviteResponse{}, boom
	}
	if _, err := ProjectInvites(nil).CreateMemberInvite(ctx, facade4datatug.CloudProjectInviteRequest{SpaceID: "s1"}); !errors.Is(err, boom) {
		t.Fatalf("invite failure: %v", err)
	}
	createInviteMember = func(facade.ContextWithUser, dal4contactus.CreateMemberRequest) (dal4contactus.ContactEntry, error) {
		return dal4contactus.ContactEntry{}, boom
	}
	if _, err := ProjectInvites(nil).CreateMemberInvite(ctx, facade4datatug.CloudProjectInviteRequest{SpaceID: "s1"}); !errors.Is(err, boom) {
		t.Fatalf("member failure: %v", err)
	}
}

func TestProjectInvitesReadInvite(t *testing.T) {
	swapInviteFacades(t)
	expires := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	var invite *dbo4invitus.InviteDbo
	var readErr error
	getPersonalInvite = func(_ context.Context, _ dal.ReadSession, id string) (facade4invitus.InviteEntry, error) {
		return facade4invitus.NewInviteEntryWithDbo(id, invite), readErr
	}
	port := ProjectInvites(nil)
	invite = &dbo4invitus.InviteDbo{SpaceID: "s1", Pin: "4321", Status: dbo4invitus.InviteStatusAccepted, FromUserID: "owner", ToUserID: "friend", Expires: expires, InviteBase: dbo4invitus.InviteBase{To: &dbo4invitus.InviteTo{InviteContact: dbo4invitus.InviteContact{ContactID: "c1"}}}}
	state, err := port.ReadInvite(context.Background(), "s1", "inv1")
	if err != nil || state != (facade4datatug.CloudProjectInviteState{ContactID: "c1", Pin: "4321", Status: "accepted", FromUserID: "owner", ToUserID: "friend", Expires: expires}) {
		t.Fatalf("state = %+v, %v", state, err)
	}
	invite.To.UserID = "friend-on-to"
	if state, _ := port.ReadInvite(context.Background(), "s1", "inv1"); state.ToUserID != "friend-on-to" {
		t.Fatalf("to user = %q", state.ToUserID)
	}
	if _, err := port.ReadInvite(context.Background(), "other", "inv1"); !errors.Is(err, facade4datatug.ErrCloudProjectInviteInvalid) {
		t.Fatalf("foreign space: %v", err)
	}
	readErr = record.ErrRecordNotFound
	if _, err := port.ReadInvite(context.Background(), "s1", "inv1"); !errors.Is(err, facade4datatug.ErrCloudProjectInviteInvalid) {
		t.Fatalf("missing invite: %v", err)
	}
	readErr = errors.New("boom")
	if _, err := port.ReadInvite(context.Background(), "s1", "inv1"); !errors.Is(err, readErr) {
		t.Fatalf("read failure: %v", err)
	}
}

func TestProjectInvitesClaimAcceptsWithPin(t *testing.T) {
	swapInviteFacades(t)
	var got facade4invitus.ClaimPersonalInviteRequest
	claimPersonalInvite = func(_ facade.ContextWithUser, r facade4invitus.ClaimPersonalInviteRequest) (facade4invitus.ClaimPersonalInviteResponse, error) {
		got = r
		return facade4invitus.ClaimPersonalInviteResponse{}, nil
	}
	if err := ProjectInvites(nil).ClaimInvite(facade.NewContextWithUserID(context.Background(), "friend"), "s1", "inv1", "4321"); err != nil {
		t.Fatal(err)
	}
	if got.SpaceID != "s1" || got.InviteID != "inv1" || got.Pin != "4321" || got.Operation != facade4invitus.InviteClaimOperationAccept {
		t.Fatalf("claim request = %+v", got)
	}
}
