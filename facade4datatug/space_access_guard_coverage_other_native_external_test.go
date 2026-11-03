package facade4datatug_test

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

// TestSpaceAccessGuardCoverageOtherNativeAIAndQueryUse is the bounded EXTERNAL
// native composition followup: it builds the project through
// NewProtectedProjectWithDatabase, composes the real Contactus extension, runs
// CreateNativeBusinessSpaces and activates the grant through the typed
// changeSpaceGrant preview/commit. No project contact edge is created for the
// member, so the only basis is the native Space grant.
func TestSpaceAccessGuardCoverageOtherNativeAIAndQueryUse(t *testing.T) {
	ctx := context.Background()
	testsupport4datatug.EnsureNativeContactusComposition()
	fixture := testsupport4datatug.NewProtectedProject(t)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, fixture.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	team := teams[0]
	ref := grantProjectRef(fixture)
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "native_ai_query_grant")

	reader := facade4datatug.GuardNewQueryUseReader(host4datatug.ProjectContacts(), host4datatug.RootSpaceLifecycle())

	assertNativeReader := func(t *testing.T, actor string, wantAuthorized bool) {
		t.Helper()
		elig, err := fixture.Service.ReadSharedProjectAIEligibility(ctx, actor, ref.SpaceID, ref.ProjectID)
		if wantAuthorized {
			if !errors.Is(err, facade4datatug.ErrProjectAIEligibilityUnavailable) {
				t.Fatalf("native Business AI eligibility error = %v, want ErrProjectAIEligibilityUnavailable", err)
			}
			if elig.AIAllowed {
				t.Fatalf("Business admission granted Pro AI: %+v", elig)
			}
			if errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
				t.Fatal("native Space-only role was not accepted as current membership")
			}
			proof, e := facade4datatug.GuardReadCurrentProjectQueryUse(fixture.DB, reader, ref.SpaceID, ref.ProjectID, actor)
			if e != nil {
				t.Fatalf("native Business query-use proof = %v", e)
			}
			if len(proof) != 64 {
				t.Fatalf("query-use proof length = %d, want 64", len(proof))
			}
			return
		}
		if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("denied AI eligibility error = %v, want ErrSharedProjectUnauthorized", err)
		}
		if elig.AIAllowed {
			t.Fatalf("denied AI eligibility allowed: %+v", elig)
		}
		if _, e := facade4datatug.GuardReadCurrentProjectQueryUse(fixture.DB, reader, ref.SpaceID, ref.ProjectID, actor); !errors.Is(e, facade4datatug.ErrQueryActivityUnauthorized) {
			t.Fatalf("denied query-use error = %v, want ErrQueryActivityUnauthorized", e)
		}
	}

	assertNativeReader(t, testsupport4datatug.MemberUID, true)
	assertNativeReader(t, "stranger", false)

	// Typed clear removes only the derived grant basis.
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, nil, m.SpaceAccessClearRoles, "native_ai_query_clear")
	assertNativeReader(t, testsupport4datatug.MemberUID, false)

	// Re-grant and archive the native member contact; both readers fail closed.
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "native_ai_query_regrant")
	memberContact := nativeContact(t, fixture.DB, team.ID, team.MemberContactID)
	memberContact.Data.Status = dbmodels.StatusArchived
	evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, memberContact.Record)
	})
	assertNativeReader(t, testsupport4datatug.MemberUID, false)
	memberContact.Data.Status = dbmodels.StatusActive
	evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, memberContact.Record)
	})

	// A native root lifecycle change invalidates both readers.
	root := nativeSpace(t, fixture.DB, team.ID)
	root.Data.LifecycleEpoch = ""
	evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, root.Record)
	})
	assertNativeReader(t, testsupport4datatug.MemberUID, false)
}
