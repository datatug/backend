package facade4datatug_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/strongo/strongoapp/person"
)

// addNativeSpaceMembers appends n SYNTHETIC canonical STORED-STATE cohort/
// capacity unit-fixture members to an existing seeded Space. The helper clones
// the seeded Contactus record, derives deterministic fixtureEpoch generations
// and writes the cohort with a manual SetMulti, so the cohort reader sees a
// coherent stored membership shape. It is NOT a native producer, enrollment or
// grant qualification.
func addNativeSpaceMembers(t *testing.T, db dal.DB, space string, n int) {
	t.Helper()
	now := time.Now().UTC()
	source := dal4contactus.NewContactEntry(coretypes.SpaceID(space), testsupport4datatug.MemberContactID)
	if err := db.Get(context.Background(), source.Record); err != nil {
		t.Fatal(err)
	}
	spaceEntry := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(space))
	if err := db.Get(context.Background(), spaceEntry.Record); err != nil {
		t.Fatal(err)
	}
	module := dal4contactus.NewContactusSpaceEntry(coretypes.SpaceID(space))
	if err := db.Get(context.Background(), module.Record); err != nil {
		t.Fatal(err)
	}
	records := make([]record.Record, 0, 4*n)
	for i := 0; i < n; i++ {
		userID := fmt.Sprintf("extra_user_%s_%d", space, i)
		contactID := fmt.Sprintf("extra_contact_%s_%d", space, i)
		user := dbo4userus.NewUserEntry(userID)
		user.Data.UserID = userID
		user.Data.Type = "person"
		user.Data.Status = dbmodels.StatusActive
		user.Data.Names = &person.NameFields{FirstName: "Extra", LastName: "Member"}
		user.Data.Gender, user.Data.AgeGroup = "unknown", "unknown"
		user.Data.CountryID = "IE"
		user.Data.CreatedAt, user.Data.CreatedBy = now, testsupport4datatug.OwnerUID
		user.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "test", RemoteAddr: "127.0.0.1"}}
		user.Data.SetSpaceBrief(coretypes.SpaceID(space), &dbo4userus.UserSpaceBrief{SpaceBrief: spaceEntry.Data.SpaceBrief, UserContactID: contactID, Roles: []string{"member"}})
		contact := dal4contactus.NewContactEntry(coretypes.SpaceID(space), contactID)
		*contact.Data = *source.Data
		contact.Data.UserID = userID
		contact.Data.Roles = []string{"member"}
		contact.Data.MembershipGeneration = fixtureEpoch(space, contactID, "membership")
		contact.Data.BindingGeneration = fixtureEpoch(space, contactID, "binding")
		contact.Data.Related = nil
		contact.Data.RelatedIDs = []string{"-"}
		spaceEntry.Data.UserIDs = append(spaceEntry.Data.UserIDs, userID)
		module.Data.UserIDs = append(module.Data.UserIDs, userID)
		module.Data.AddContact(contactID, &contact.Data.ContactBrief)
		records = append(records, user.Record, contact.Record)
	}
	records = append(records, spaceEntry.Record, module.Record)
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, records)
	}); err != nil {
		t.Fatal(err)
	}
}
