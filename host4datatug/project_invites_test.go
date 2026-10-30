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
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/sneat-core-modules/invitus/dbo4invitus"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

func swapInviteFacades(t *testing.T) {
	t.Helper()
	get, create, invite, read, claim, leave, gate := getInviteContact, createInviteContact, createInviteToContact, getPersonalInvite, claimPersonalInvite, leaveInviteSpace, ensureProjectGate
	t.Cleanup(func() {
		getInviteContact, createInviteContact, createInviteToContact, getPersonalInvite, claimPersonalInvite, leaveInviteSpace, ensureProjectGate = get, create, invite, read, claim, leave, gate
	})
	ensureProjectGate = func(context.Context, dal.DB, string, string) error { return nil }
}

func TestProjectInvitesCreateMemberThenLinkInvite(t *testing.T) {
	swapInviteFacades(t)
	ctx := facade.NewContextWithUserID(context.Background(), "owner")
	var contactRequest dto4contactus.CreateContactRequest
	var inviteRequest facade4invitus.InviteContactRequest
	created := 0
	contactErr := error(record.ErrRecordNotFound)
	adopted := &dbo4contactus.ContactDbo{}
	adopted.Roles = []string{"member"}
	getInviteContact = func(_ context.Context, _ dal.ReadSession, space coretypes.SpaceID, id string) (dal4contactus.ContactEntry, error) {
		return dal4contactus.NewContactEntryWithData(space, id, adopted), contactErr
	}
	createInviteContact = func(_ facade.ContextWithUser, _ bool, r dto4contactus.CreateContactRequest) (dal4contactus.ContactEntry, error) {
		contactRequest = r
		created++
		return dal4contactus.NewContactEntryWithData(r.SpaceID, r.ContactID, new(dbo4contactus.ContactDbo)), nil
	}
	createInviteToContact = func(_ facade.ContextWithUser, r facade4invitus.InviteContactRequest, remote func() dbmodels.RemoteClientInfo) (facade4invitus.CreateInviteResponse, error) {
		inviteRequest = r
		_ = remote()
		return facade4invitus.CreateInviteResponse{Invite: facade4invitus.NewInviteEntryWithDbo("inv1", &dbo4invitus.InviteDbo{Pin: "4321"})}, nil
	}
	request := facade4datatug.CloudProjectInviteRequest{SpaceID: "s1", ProjectID: "p1", ContactID: "dtinv1", Message: "Olga invited you"}
	ticket, err := ProjectInvites(nil).CreateMemberInvite(ctx, request)
	if err != nil || ticket != (facade4datatug.CloudProjectInviteTicket{InviteID: "inv1", Pin: "4321", ContactID: "dtinv1"}) || created != 1 {
		t.Fatalf("ticket = %+v, %v", ticket, err)
	}
	if contactRequest.SpaceID != "s1" || contactRequest.ContactID != "dtinv1" || contactRequest.Status != "active" || contactRequest.Person.Title != InvitedFriendTitle || contactRequest.Person.UserID != "" || len(contactRequest.Roles) != 1 || contactRequest.Roles[0] != "member" {
		t.Fatalf("contact request = %+v", contactRequest)
	}
	if inviteRequest.ContactID != "dtinv1" || inviteRequest.To.Channel != "link" || inviteRequest.To.ContactID != "dtinv1" || inviteRequest.Message != "Olga invited you" || inviteRequest.Send {
		t.Fatalf("invite request = %+v", inviteRequest)
	}
	// The real facades validate exactly these requests first.
	if err := contactRequest.Validate(); err != nil {
		t.Fatalf("contactus would refuse: %v", err)
	}
	if err := inviteRequest.Validate(); err != nil {
		t.Fatalf("invitus would refuse: %v", err)
	}

	// A retry adopts the operation's existing contact and writes no second one.
	contactErr = nil
	if again, err := ProjectInvites(nil).CreateMemberInvite(ctx, request); err != nil || again != ticket || created != 1 {
		t.Fatalf("retry = %+v, %v (contacts created %d)", again, err, created)
	}
	// A contact that is not create_member's unclaimed member is never adopted.
	adopted.UserID = "someone"
	if _, err := ProjectInvites(nil).CreateMemberInvite(ctx, request); !errors.Is(err, facade4datatug.ErrSharedProjectConflict) {
		t.Fatalf("claimed contact adopted: %v", err)
	}
	adopted.UserID, adopted.Roles = "", nil
	if _, err := ProjectInvites(nil).CreateMemberInvite(ctx, request); !errors.Is(err, facade4datatug.ErrSharedProjectConflict) {
		t.Fatalf("non-member contact adopted: %v", err)
	}
	adopted.Roles = []string{"member"}
	boom := errors.New("boom")
	contactErr = boom
	if _, err := ProjectInvites(nil).CreateMemberInvite(ctx, request); !errors.Is(err, boom) {
		t.Fatalf("contact read failure: %v", err)
	}
	contactErr = nil
	createInviteToContact = func(facade.ContextWithUser, facade4invitus.InviteContactRequest, func() dbmodels.RemoteClientInfo) (facade4invitus.CreateInviteResponse, error) {
		return facade4invitus.CreateInviteResponse{}, nil
	}
	if _, err := ProjectInvites(nil).CreateMemberInvite(ctx, request); !errors.Is(err, facade4datatug.ErrCloudProjectSharingUnavailable) {
		t.Fatalf("empty invite: %v", err)
	}
	createInviteToContact = func(facade.ContextWithUser, facade4invitus.InviteContactRequest, func() dbmodels.RemoteClientInfo) (facade4invitus.CreateInviteResponse, error) {
		return facade4invitus.CreateInviteResponse{}, boom
	}
	if _, err := ProjectInvites(nil).CreateMemberInvite(ctx, request); !errors.Is(err, boom) {
		t.Fatalf("invite failure: %v", err)
	}
	contactErr = record.ErrRecordNotFound
	createInviteContact = func(facade.ContextWithUser, bool, dto4contactus.CreateContactRequest) (dal4contactus.ContactEntry, error) {
		return dal4contactus.ContactEntry{}, boom
	}
	if _, err := ProjectInvites(nil).CreateMemberInvite(ctx, request); !errors.Is(err, boom) {
		t.Fatalf("contact failure: %v", err)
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
	var gotOptions int
	claimPersonalInvite = func(_ facade.ContextWithUser, r facade4invitus.ClaimPersonalInviteRequest, opts ...facade4invitus.ClaimOption) (facade4invitus.ClaimPersonalInviteResponse, error) {
		got, gotOptions = r, len(opts)
		return facade4invitus.ClaimPersonalInviteResponse{}, nil
	}
	if err := ProjectInvites(nil).ClaimInvite(facade.NewContextWithUserID(context.Background(), "friend"), "s1", "inv1", "4321"); err != nil {
		t.Fatal(err)
	}
	if got.SpaceID != "s1" || got.InviteID != "inv1" || got.Pin != "4321" || got.Operation != facade4invitus.InviteClaimOperationAccept {
		t.Fatalf("claim request = %+v", got)
	}
	if gotOptions != 1 { // AllowGate(ProjectJoinInviteGate); its effect is pinned by TestProjectInvitesAreGatedToJoinProject
		t.Fatalf("claim options = %d, want the one AllowGate", gotOptions)
	}
}

// LeaveSpace removes the caller's own member contact through contactus, and
// writes nothing once the caller is no longer a member through it.
func TestProjectInvitesLeaveSpaceRemovesOnlyTheCallersMembership(t *testing.T) {
	swapInviteFacades(t)
	ctx := facade.NewContextWithUserID(context.Background(), "friend")
	var contact *dbo4contactus.ContactDbo
	var contactErr error
	getInviteContact = func(_ context.Context, _ dal.ReadSession, space coretypes.SpaceID, id string) (dal4contactus.ContactEntry, error) {
		return dal4contactus.NewContactEntryWithData(space, id, contact), contactErr
	}
	var removed []dto4contactus.ContactRequest
	leaveErr := errors.New("remove failed")
	var removeErr error
	leaveInviteSpace = func(_ facade.ContextWithUser, r dto4contactus.ContactRequest) error {
		removed = append(removed, r)
		return removeErr
	}
	member := func(user string, roles ...string) *dbo4contactus.ContactDbo {
		c := &dbo4contactus.ContactDbo{}
		c.UserID, c.Roles = user, roles
		return c
	}
	port := ProjectInvites(nil)

	contact = member("friend", "member")
	if err := port.LeaveSpace(ctx, "s1", "dtinv1"); err != nil || len(removed) != 1 || removed[0].SpaceID != "s1" || removed[0].ContactID != "dtinv1" {
		t.Fatalf("leave = %v, removed %+v", err, removed)
	}
	removeErr = leaveErr
	if err := port.LeaveSpace(ctx, "s1", "dtinv1"); !errors.Is(err, leaveErr) {
		t.Fatalf("remove failure: %v", err)
	}
	removed = nil
	for name, state := range map[string]*dbo4contactus.ContactDbo{
		"already left":    member("friend"),
		"another's":       member("someone", "member"),
		"no user":         member("", "member"),
		"no contact data": nil,
	} {
		contact = state
		if err := port.LeaveSpace(ctx, "s1", "dtinv1"); err != nil || len(removed) != 0 {
			t.Fatalf("%s: %v, removed %+v", name, err, removed)
		}
	}
	contactErr = record.ErrRecordNotFound
	if err := port.LeaveSpace(ctx, "s1", "dtinv1"); err != nil || len(removed) != 0 {
		t.Fatalf("missing contact: %v", err)
	}
	contactErr = leaveErr
	if err := port.LeaveSpace(ctx, "s1", "dtinv1"); !errors.Is(err, leaveErr) || len(removed) != 0 {
		t.Fatalf("read failure: %v", err)
	}
}
