package testsupport4datatug

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/contactus/backend/facade4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/facade"
)

type NativeBusinessSpace struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	OwnerContactID  string `json:"ownerContactID"`
	MemberContactID string `json:"memberContactID"`
}

// CreateNativeBusinessSpaces is test-only composition for existing native Sneat
// users (hosts authenticate/create those users separately). Creation, contact
// binding and membership epochs all use the real Core/Contactus writers; this
// helper never fabricates generation tokens, grant roles or financial policy.
func CreateNativeBusinessSpaces(t testing.TB, db dal.DB, ownerUID, memberUID string) []NativeBusinessSpace {
	t.Helper()
	ctx := facade.NewContextWithUserID(facade.WithSneatDB(context.Background(), db), ownerUID)
	member := dbo4userus.NewUserEntry(memberUID)
	must(t, db.Get(ctx, member.Record))
	result := make([]NativeBusinessSpace, 0, 2)
	for _, name := range []string{"Sales", "Support"} {
		created, err := facade4spaceus.CreateSpace(ctx, dto4spaceus.CreateSpaceRequest{Type: "company", Title: "DataTug " + name, RequestID: "datatug-access-" + name})
		must(t, err)
		owner := dbo4userus.NewUserEntry(ownerUID)
		must(t, db.Get(ctx, owner.Record))
		brief := owner.Data.Spaces[string(created.Space.ID)]
		if brief == nil {
			t.Fatal("native Space creator membership missing")
		}
		person := member.Data.ContactBase
		person.UserID = ""
		person.Roles = nil
		person.MembershipGeneration = ""
		person.BindingGeneration = ""
		contact, err := facade4contactus.CreateContact(ctx, false, dto4contactus.CreateContactRequest{SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: created.Space.ID}, Type: "person", Status: "active", Person: &dto4contactus.CreatePersonRequest{ContactBase: person}})
		must(t, err)
		must(t, facade4contactus.EnsureSpaceMember(ctx, dto4contactus.EnsureSpaceMemberRequest{ContactRequest: dto4contactus.ContactRequest{SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: created.Space.ID}, ContactID: contact.ID}, RequestID: "datatug-access-member-" + name, UserID: memberUID, Authorisation: dto4contactus.SpaceMembershipByManager}))
		for _, id := range []string{brief.UserContactID, contact.ID} {
			native := dal4contactus.NewContactEntry(created.Space.ID, id)
			must(t, db.Get(ctx, native.Record))
			if native.Data.MembershipGeneration == "" || native.Data.BindingGeneration == "" {
				t.Fatal("native membership writer did not establish authority epochs")
			}
		}
		result = append(result, NativeBusinessSpace{ID: string(created.Space.ID), Title: created.Space.Data.Title, OwnerContactID: brief.UserContactID, MemberContactID: contact.ID})
	}
	return result
}
