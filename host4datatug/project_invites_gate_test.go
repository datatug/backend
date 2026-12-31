// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/contactus/backend/facade4contactus"
	"github.com/sneat-co/sneat-core-modules/invitus/api4invitus"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/briefs4contactus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatauth"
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
	seedSignedInUser(t, db, friendID, client)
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

	// A join refused after its claim takes the friend back out of the Space
	// through contactus' remove_space_member; leaving again writes nothing.
	for range 2 {
		if err := ports.LeaveSpace(friendCtx, ref.SpaceID, "dtinvgate1"); err != nil {
			t.Fatalf("leave: %v", err)
		}
		if spaceHasFriend() {
			t.Fatal("LeaveSpace left the friend a Space member")
		}
	}
}

// seedSignedInUser writes the user record a signed-in DataTug user has.
func seedSignedInUser(t *testing.T, db dal.DB, uid string, client dbmodels.RemoteClientInfo) {
	t.Helper()
	user := dbo4userus.NewUserEntry(uid)
	user.Data.Type = briefs4contactus.ContactTypePerson
	user.Data.Status = dbmodels.StatusActive
	user.Data.Names = &person.NameFields{FirstName: "Gated", LastName: "Friend"}
	user.Data.Gender, user.Data.AgeGroup, user.Data.CountryID = "unknown", "unknown", with.UnknownCountryID
	user.Data.CreatedBy, user.Data.CreatedAt = uid, time.Now().UTC()
	user.Data.Created = dbmodels.CreatedInfo{Client: client}
	if err := db.RunReadwriteTransaction(context.Background(), func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, user.Record)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestPublicInviteLinkIntoProjectSpaceIsGated is review B1 on
// sneat-core-modules#342, through Sneat's real public HTTP routes: any member
// of a DataTug project Space can mint a link invite with
// GET /v0/invites/invite_link_for_member, and that invite is gated by the
// Space, so a Free friend's POST /v0/invites/accept_personal_invite is
// refused. Minting one for a contact DataTug already invited is gated too and
// leaves DataTug's invite pending.
func TestPublicInviteLinkIntoProjectSpaceIsGated(t *testing.T) {
	db, ownerCtx := projectContactFixture(t)
	client := dbmodels.RemoteClientInfo{HostOrApp: "datatug.app", RemoteAddr: "127.0.0.1"}
	ctx := facade.NewContextWithUserID(context.WithValue(ownerCtx, remoteClientKey{}, client), projectActorTestID)
	ref, err := cloudProjectService(t, db).CreateCloudProject(ctx, facade4datatug.CloudProjectCreateCommand{
		ActorID: projectActorTestID, CommandID: "public-link-project", Title: "Public link project",
	})
	if err != nil {
		t.Fatalf("create cloud project: %v", err)
	}
	spaceID := coretypes.SpaceID(ref.SpaceID)

	// A contact made the generic way, as contactus create_member does.
	const plainContactID = "plaincontact1"
	if _, err := facade4contactus.CreateContact(ctx, false, dto4contactus.CreateContactRequest{
		SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: spaceID}, ContactID: plainContactID,
		Type: briefs4contactus.ContactTypePerson, Status: briefs4contactus.ContactStatusActive,
		RolesField: with.RolesField{Roles: []string{const4contactus.SpaceMemberRoleMember}},
		Person: &dto4contactus.CreatePersonRequest{ContactBase: briefs4contactus.ContactBase{
			ContactBrief: briefs4contactus.ContactBrief{Type: briefs4contactus.ContactTypePerson, Title: "Plain friend", Gender: dbmodels.GenderUnknown, AgeGroup: dbmodels.AgeGroupUnknown},
			Status:       briefs4contactus.ContactStatusActive,
		}},
	}); err != nil {
		t.Fatalf("create contact: %v", err)
	}
	// And one DataTug's create_invite already invited.
	ticket, err := ProjectInvites(db).CreateMemberInvite(ctx, facade4datatug.CloudProjectInviteRequest{
		SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, ContactID: "dtinvpublic1",
	})
	if err != nil {
		t.Fatalf("create_invite: %v", err)
	}

	const friendID = "public_link_friend"
	seedSignedInUser(t, db, friendID, client)

	routes := map[string]http.HandlerFunc{}
	api4invitus.RegisterHttpRoutes(func(method, path string, handler http.HandlerFunc) { routes[method+" "+path] = handler })
	prevAuth := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = prevAuth })
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, _ bool) (*sneatauth.Token, error) {
		return &sneatauth.Token{UID: r.Header.Get("X-Test-UID")}, nil
	}
	serve := func(uid, method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r = r.WithContext(facade.WithSneatDB(context.Background(), db))
		r.Header.Set("X-Test-UID", uid)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		path, _, _ := strings.Cut(target, "?")
		routes[method+" "+path](w, r)
		return w
	}
	mintLink := func(contactID string) (id, pin string) {
		t.Helper()
		w := serve(projectActorTestID, http.MethodGet, "/v0/invites/invite_link_for_member?space="+ref.SpaceID+"&contact="+contactID, "")
		if w.Code != http.StatusOK {
			t.Fatalf("invite_link_for_member(%s) = %d: %s", contactID, w.Code, w.Body.String())
		}
		var resp struct {
			Invite struct {
				ID  string `json:"id"`
				Pin string `json:"pin"`
			} `json:"invite"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Invite.ID, resp.Invite.Pin
	}

	publicID, publicPin := mintLink(plainContactID)
	stored, err := facade4invitus.GetPersonalInviteByID(ctx, db, publicID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Data.Gate != ProjectJoinInviteGate {
		t.Fatalf("public link invite gate = %q, want the Space's %q", stored.Data.Gate, ProjectJoinInviteGate)
	}

	w := serve(friendID, http.MethodPost, "/v0/invites/accept_personal_invite",
		`{"spaceID":"`+ref.SpaceID+`","inviteID":"`+publicID+`","pin":"`+publicPin+`","operation":"accept"}`)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"message":"forbidden: invite_gated:`) {
		t.Fatalf("accept_personal_invite of a public link into a project Space = %d: %s, want 403 invite_gated", w.Code, w.Body.String())
	}
	space := dbo4spaceus.NewSpaceEntry(spaceID)
	if err := db.Get(context.Background(), space.Record); err != nil {
		t.Fatal(err)
	}
	if space.Data.HasUserID(friendID) {
		t.Fatal("the refused accept made the friend a Space member")
	}

	// Whatever the public route hands back for DataTug's contact is gated, and
	// DataTug's own invite stays pending, so invites[<id>] stays claimable.
	sameContactID, _ := mintLink(ticket.ContactID)
	sameContact, err := facade4invitus.GetPersonalInviteByID(ctx, db, sameContactID)
	if err != nil {
		t.Fatal(err)
	}
	if sameContact.Data.Gate != ProjectJoinInviteGate {
		t.Fatalf("public link for DataTug's contact gate = %q, want %q", sameContact.Data.Gate, ProjectJoinInviteGate)
	}
	dtInvite, err := facade4invitus.GetPersonalInviteByID(ctx, db, ticket.InviteID)
	if err != nil {
		t.Fatal(err)
	}
	if dtInvite.Data.Status != "pending" {
		t.Fatalf("DataTug's invite status = %q, want it still pending", dtInvite.Data.Status)
	}
}
