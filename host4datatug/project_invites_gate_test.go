// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/briefs4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/strongo/strongoapp/person"
	"github.com/strongo/strongoapp/with"
)

// TestProjectInvitesAreGatedToJoinProject runs the real contactus and invitus
// facades on a real cloud-project Space: an invite from create_invite is
// refused by Sneat's generic accept (what POST
// /v0/invites/accept_personal_invite calls) and accepted by join_project's
// claim (founder 2026-10-29: "Gate the invites").
func TestProjectInvitesAreGatedToJoinProject(t *testing.T) {
	db, ownerCtx := projectContactFixture(t)
	client := dbmodels.RemoteClientInfo{HostOrApp: "datatug.app", RemoteAddr: "127.0.0.1"}
	// What WithRemoteClient puts on every DataTug request.
	ctx := facade.NewContextWithUserID(context.WithValue(ownerCtx, remoteClientKey{}, client), projectActorTestID)
	ref, err := cloudProjectService(t, db).CreateCloudProject(ctx, facade4datatug.CloudProjectCreateCommand{
		ActorID: projectActorTestID, CommandID: "gated-project", Title: "Gated project",
	})
	if err != nil {
		t.Fatalf("create cloud project: %v", err)
	}
	spaceID := coretypes.SpaceID(ref.SpaceID)
	ports := ProjectInvites(db)

	ticket, err := ports.CreateMemberInvite(ctx, facade4datatug.CloudProjectInviteRequest{
		SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, ContactID: "dtinvgate1", Message: "Join my project",
	})
	if err != nil {
		t.Fatalf("create_invite: %v", err)
	}
	stored, err := facade4invitus.GetPersonalInviteByID(ctx, db, ticket.InviteID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Data.Created.Client != client {
		t.Fatalf("invite created.client = %+v, want the request client", stored.Data.Created.Client)
	}
	if stored.Data.Gate != ProjectJoinInviteGate {
		t.Fatalf("invite gate = %q, want %q", stored.Data.Gate, ProjectJoinInviteGate)
	}

	// The friend is already signed in to DataTug, so their user record exists.
	const friendID = "gated_friend"
	friend := dbo4userus.NewUserEntry(friendID)
	friend.Data.Type = briefs4contactus.ContactTypePerson
	friend.Data.Status = dbmodels.StatusActive
	friend.Data.Names = &person.NameFields{FirstName: "Gated", LastName: "Friend"}
	friend.Data.Gender, friend.Data.AgeGroup, friend.Data.CountryID = "unknown", "unknown", with.UnknownCountryID
	friend.Data.CreatedBy, friend.Data.CreatedAt = friendID, time.Now().UTC()
	friend.Data.Created = dbmodels.CreatedInfo{Client: client}
	if err := db.RunReadwriteTransaction(context.Background(), func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, friend.Record)
	}); err != nil {
		t.Fatal(err)
	}
	friendCtx := facade.NewContextWithUserID(
		context.WithValue(facade.WithSneatDB(context.Background(), db), remoteClientKey{}, client), friendID)
	spaceHasFriend := func() bool {
		t.Helper()
		space := dbo4spaceus.NewSpaceEntry(spaceID)
		if err := db.Get(context.Background(), space.Record); err != nil {
			t.Fatal(err)
		}
		return space.Data.HasUserID(friendID)
	}

	_, err = facade4invitus.ClaimPersonalInvite(friendCtx, facade4invitus.ClaimPersonalInviteRequest{
		SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: spaceID},
		ClaimInviteRequest: facade4invitus.ClaimInviteRequest{
			InviteRequest: facade4invitus.InviteRequest{InviteID: ticket.InviteID, Pin: ticket.Pin},
			Operation:     facade4invitus.InviteClaimOperationAccept,
		},
	})
	if !errors.Is(err, facade4invitus.ErrInviteGated) || !errors.Is(err, facade.ErrForbidden) {
		t.Fatalf("generic accept of a DataTug invite: err = %v, want ErrInviteGated (403)", err)
	}
	if spaceHasFriend() {
		t.Fatal("the refused generic accept made the friend a Space member")
	}

	if err := ports.ClaimInvite(friendCtx, ref.SpaceID, ticket.InviteID, ticket.Pin); err != nil {
		t.Fatalf("join_project claim: %v", err)
	}
	if !spaceHasFriend() {
		t.Fatal("join_project's claim did not make the friend a Space member")
	}
}
