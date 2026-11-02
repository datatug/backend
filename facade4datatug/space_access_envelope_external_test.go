package facade4datatug_test

import (
	"context"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"testing"
)

func nativeSpaceAdmissionEnvelopeJourney(t *testing.T, db dal.DB) {
	t.Helper()
	f := testsupport4datatug.NewProtectedProjectWithDatabase(t, db)
	seedGrantSpace(t, f, "sales")
	seedGrantSpace(t, f, "support")
	ref := grantProjectRef(f)
	initial := changeSpaceGrant(t, f, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "envelope_initial")
	ctx := context.Background()
	// Inactive reservations remain legitimate current slots until explicit
	// reduction. They have no current identity binding and grant no content.
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < 398; i++ {
			a := &m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: "sales", GrantGeneration: initial.Generation, MembershipGeneration: "inactive_epoch", BindingGeneration: "inactive_binding", ContactSpaceID: "sales", ContactID: fmt.Sprintf("inactive_%d", i), State: "admitted"}
			if err := tx.Set(ctx, m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", a.Key(), a)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	changeSpaceGrant(t, f, testsupport4datatug.OwnerUID, "sales", []string{"contributor"}, m.SpaceAccessSetRoles, "envelope_exact400")
	owner := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
	_, err := f.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "support", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
	if err == nil {
		t.Fatal("prospective active envelope beyond400 was accepted")
	}
	// Even malformed/oversized provider state must never block revocation.
	extra := &m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: "sales", GrantGeneration: initial.Generation, MembershipGeneration: "extra", BindingGeneration: "extra", ContactSpaceID: "sales", ContactID: "extra_provider_row", State: "admitted"}
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", extra.Key(), extra))
	}); err != nil {
		t.Fatal(err)
	}
	changeSpaceGrant(t, f, testsupport4datatug.OwnerUID, "sales", nil, m.SpaceAccessClearRoles, "envelope_clear401")
	changeSpaceGrant(t, f, testsupport4datatug.OwnerUID, "support", []string{"viewer"}, m.SpaceAccessSetRoles, "envelope_after_release")
}
func TestNativeSpaceActive400EnvelopeAndOversizedRevocation(t *testing.T) {
	nativeSpaceAdmissionEnvelopeJourney(t, sneatcoretesting.NewMemoryDB())
}
