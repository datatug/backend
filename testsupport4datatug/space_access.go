package testsupport4datatug

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/sneat-co/contactus/backend/contactusext"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/contactus/backend/facade4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/facade"
)

// nativeContactusCompositionOnce keeps backend-test composition of the real
// Contactus extension idempotent for the whole test binary.
var nativeContactusCompositionOnce sync.Once

// These package variables are test-only seams over reads this helper makes
// directly. Their defaults are the real reads (Core's stored brief lookup, a
// plain DAL read, and the canonical Contactus authority reader), so composing
// the fixture in production-of-the-test helpers is unchanged. Backend tests
// replace them with t.Cleanup restoration only to exercise defensive failure
// branches a healthy native writer/reader cannot produce.
var (
	ownerSpaceBrief = func(user *dbo4userus.UserDbo, spaceID string) *dbo4userus.UserSpaceBrief {
		return user.Spaces[spaceID]
	}
	getNativeContact = func(ctx context.Context, db dal.DB, entry dal4contactus.ContactEntry) error {
		return db.Get(ctx, entry.Record)
	}
	readCurrentMemberAuthority = dal4contactus.ReadCurrentMemberAuthority
)

// EnsureNativeContactusComposition explicitly composes the real Contactus
// extension for backend tests that exercise native Space creation. It is
// backend-test-only setup, not production composition, and is safe to call
// repeatedly: the package-level sync.Once prevents duplicate Core contributor
// registration in the test binary. Hosts and fixtures that compose other
// extensions must still register those separately.
func EnsureNativeContactusComposition() {
	nativeContactusCompositionOnce.Do(func() { _ = contactusext.Extension() })
}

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
//
// The Contactus extension must already be composed before this helper runs: a
// real host composes it as part of its own startup, while backend tests that
// create Spaces directly call EnsureNativeContactusComposition explicitly. This
// helper only consumes that existing composition and never registers extensions
// itself, so external host fixtures keep their own composition lifecycle and do
// not double-register the Core Space contributor.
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
		brief := ownerSpaceBrief(owner.Data, string(created.Space.ID))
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
			must(t, getNativeContact(ctx, db, native))
			if native.Data.MembershipGeneration == "" || native.Data.BindingGeneration == "" {
				t.Fatal("native membership writer did not establish authority epochs")
			}
		}
		// Epoch presence alone is not membership. Exercise the canonical reader
		// for BOTH identities so a producer that omits the creator's module UID
		// index fails visibly instead of passing on nonempty tokens.
		for _, identity := range []struct{ userID, contactID string }{
			{ownerUID, brief.UserContactID},
			{memberUID, contact.ID},
		} {
			if err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				authority, e := readCurrentMemberAuthority(ctx, tx, created.Space.ID, identity.contactID, identity.userID)
				if e != nil {
					return e
				}
				if authority.NeedsEnrollment {
					return fmt.Errorf("canonical authority still needs enrollment")
				}
				if authority.SpaceID != string(created.Space.ID) || authority.ContactID != identity.contactID || authority.UserID != identity.userID {
					return fmt.Errorf("canonical authority identity mismatch")
				}
				return nil
			}); err != nil {
				t.Fatalf("native canonical membership for user %s in Space %s is unavailable (pending Contactus creator module-index bootstrap): %v", identity.userID, created.Space.ID, err)
			}
		}
		result = append(result, NativeBusinessSpace{ID: string(created.Space.ID), Title: created.Space.Data.Title, OwnerContactID: brief.UserContactID, MemberContactID: contact.ID})
	}
	return result
}
