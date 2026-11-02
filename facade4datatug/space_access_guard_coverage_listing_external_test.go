package facade4datatug_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

func listingGuardSpaceLinkageKey(space string) *record.Key {
	return record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", space), "ext", "linkage")
}

func listingGuardMutation(t *testing.T, db dal.DB, space string, mutate func(data map[string]any)) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		data := map[string]any{}
		r := record.NewRecordWithData(listingGuardSpaceLinkageKey(space), &data)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		mutate(data)
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
}

func listingGuardProjects(t *testing.T, data map[string]any) map[string]any {
	t.Helper()
	related, ok := data["related"].(map[string]any)
	if !ok {
		t.Fatalf("space linkage has no related map: %T", data["related"])
	}
	datatug, ok := related["datatug"].(map[string]any)
	if !ok {
		t.Fatalf("space linkage has no datatug module: %T", related["datatug"])
	}
	projects, ok := datatug["projects"].(map[string]any)
	if !ok {
		t.Fatalf("space linkage has no projects map: %T", datatug["projects"])
	}
	return projects
}

func listingGuardSetProject(t *testing.T, db dal.DB, projectID string, mutate func(project *m.SharedLinkedProject)) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, projectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		mutate(p)
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
}

func requireSpaceAccessCode(t *testing.T, err error, code string) {
	t.Helper()
	var access *facade4datatug.SpaceAccessError
	if !errors.As(err, &access) {
		t.Fatalf("expected SpaceAccessError %q, got %T %v", code, err, err)
	}
	if access.Code != code {
		t.Fatalf("expected SpaceAccessError %q, got %q", code, access.Code)
	}
}

func TestNativeSpaceGuardCoverageListingProjects(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	seedGrantSpace(t, fixture, "support")
	ctx := context.Background()
	ref := grantProjectRef(fixture)
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "listing_sales_viewer")
	// A roles[] association supplies no inherited content authority: an explicit
	// admission alone cannot give a member a role when the edge has none.
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "support", nil, m.SpaceAccessLink, "listing_support_link")

	found, err := fixture.Service.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "sales")
	if err != nil || len(found) != 1 {
		t.Fatalf("managed list %+v %v", found, err)
	}
	if found[0].ProjectRef != ref || found[0].Title != "Protected project" || found[0].AccessRequired {
		t.Fatalf("managed list projection %+v", found[0])
	}
	// Listing projects only a minimal identity/title and the admission hint: the
	// typed row has no roster, roles, payer or raw graph to leak.
	if found[0].ProjectRef.StoreID != m.FirestoreStoreID || found[0].ProjectRef.SpaceID != ref.SpaceID || found[0].ProjectRef.ProjectID != ref.ProjectID {
		t.Fatalf("listing reference changed %+v", found[0].ProjectRef)
	}

	roleFree, err := fixture.Service.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "support")
	if err != nil || len(roleFree) != 1 || !roleFree[0].AccessRequired {
		t.Fatalf("role-free association should require access %+v %v", roleFree, err)
	}

	if _, err = fixture.Service.ListSpaceProjects(ctx, "stranger", "sales"); err == nil {
		t.Fatal("unknown nonmember listed the team projects")
	} else {
		requireSpaceAccessCode(t, err, "denied")
	}
	if _, err = fixture.Service.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "unknown_team"); err == nil {
		t.Fatal("listing succeeded for a missing team")
	}
	var nilService *facade4datatug.SharedProjectService
	if _, err = nilService.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "sales"); err == nil {
		t.Fatal("nil service listed projects")
	} else {
		requireSpaceAccessCode(t, err, "unavailable")
	}
}

func TestNativeSpaceGuardCoverageListingSkipsAndCorruption(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	ctx := context.Background()
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "listing_skip_grant")

	t.Run("missing project is skipped", func(t *testing.T) {
		listingGuardMutation(t, fixture.DB, "sales", func(data map[string]any) {
			projects := listingGuardProjects(t, data)
			projects["missing_project@sales"] = projects[fixture.ProjectID+"@"+testsupport4datatug.SpaceID]
		})
		defer listingGuardMutation(t, fixture.DB, "sales", func(data map[string]any) {
			delete(listingGuardProjects(t, data), "missing_project@sales")
		})
		list, err := fixture.Service.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "sales")
		if err != nil || len(list) != 1 || list[0].ProjectRef.ProjectID != fixture.ProjectID {
			t.Fatalf("missing project not skipped %+v %v", list, err)
		}
	})

	t.Run("non associated edge is skipped", func(t *testing.T) {
		listingGuardMutation(t, fixture.DB, "sales", func(data map[string]any) {
			listingGuardProjects(t, data)["unassociated@sales"] = map[string]any{}
		})
		defer listingGuardMutation(t, fixture.DB, "sales", func(data map[string]any) {
			delete(listingGuardProjects(t, data), "unassociated@sales")
		})
		list, err := fixture.Service.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "sales")
		if err != nil || len(list) != 1 {
			t.Fatalf("non-associated edge not skipped %+v %v", list, err)
		}
	})

	t.Run("malformed identity is a conflict", func(t *testing.T) {
		listingGuardMutation(t, fixture.DB, "sales", func(data map[string]any) {
			projects := listingGuardProjects(t, data)
			projects["../escape@sales"] = projects[fixture.ProjectID+"@"+testsupport4datatug.SpaceID]
		})
		defer listingGuardMutation(t, fixture.DB, "sales", func(data map[string]any) {
			delete(listingGuardProjects(t, data), "../escape@sales")
		})
		if _, err := fixture.Service.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "sales"); err == nil {
			t.Fatal("malformed project identity listed")
		} else {
			requireSpaceAccessCode(t, err, "conflict")
		}
	})

	t.Run("grant map limit", func(t *testing.T) {
		listingGuardMutation(t, fixture.DB, "sales", func(data map[string]any) {
			projects := listingGuardProjects(t, data)
			template := projects[fixture.ProjectID+"@"+testsupport4datatug.SpaceID]
			for i := 0; i <= facade4datatug.MaxTeamProjects; i++ {
				projects[fmt.Sprintf("overflow%03d@sales", i)] = template
			}
		})
		if _, err := fixture.Service.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "sales"); err == nil {
			t.Fatal("oversized relation map listed")
		} else {
			requireSpaceAccessCode(t, err, "grant_map_limit")
		}
	})

	t.Run("missing linkage is an empty list", func(t *testing.T) {
		if err := fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, listingGuardSpaceLinkageKey("sales"))
		}); err != nil {
			t.Fatal(err)
		}
		list, err := fixture.Service.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "sales")
		if err != nil || len(list) != 0 {
			t.Fatalf("missing linkage %+v %v", list, err)
		}
	})
}

func TestNativeSpaceGuardCoverageListingArchivedTitle(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	ctx := context.Background()
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "listing_archive_grant")
	listingGuardSetProject(t, fixture.DB, fixture.ProjectID, func(project *m.SharedLinkedProject) {
		project.Title = ""
	})
	list, err := fixture.Service.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "sales")
	if err != nil || len(list) != 0 {
		t.Fatalf("invalid title project listed %+v %v", list, err)
	}
	listingGuardSetProject(t, fixture.DB, fixture.ProjectID, func(project *m.SharedLinkedProject) {
		project.Title = "Protected project"
		project.Archived = &m.Created{}
	})
	list, err = fixture.Service.ListSpaceProjects(ctx, testsupport4datatug.OwnerUID, "sales")
	if err != nil || len(list) != 0 {
		t.Fatalf("archived project listed %+v %v", list, err)
	}
}

func TestNativeSpaceGuardCoverageLegacyAssociationBoundary(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	ctx := context.Background()
	ref := grantProjectRef(fixture)

	// No managed association yet: the legacy write path is allowed.
	if err := fixture.Service.GuardLegacySpaceAssociation(ctx, testsupport4datatug.OwnerUID, "sales", ref); err != nil {
		t.Fatalf("legacy write refused before any native association: %v", err)
	}
	// Another store or an empty Space is not a managed native reference.
	if err := fixture.Service.GuardLegacySpaceAssociation(ctx, testsupport4datatug.OwnerUID, "sales", m.TeamProjectRef{StoreID: m.GithubStoreID, SpaceID: ref.SpaceID, ProjectID: ref.ProjectID}); err != nil {
		t.Fatalf("non-Firestore legacy reference refused: %v", err)
	}
	if err := fixture.Service.GuardLegacySpaceAssociation(ctx, testsupport4datatug.OwnerUID, "sales", m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: ref.ProjectID}); err != nil {
		t.Fatalf("empty-Space legacy reference refused: %v", err)
	}
	// A missing project row is not managed evidence.
	if err := fixture.Service.GuardLegacySpaceAssociation(ctx, testsupport4datatug.OwnerUID, "sales", m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: ref.SpaceID, ProjectID: "absent"}); err != nil {
		t.Fatalf("missing project legacy write refused: %v", err)
	}
	// A nonmember cannot pass the team gate.
	if err := fixture.Service.GuardLegacySpaceAssociation(ctx, "stranger", "sales", ref); err == nil {
		t.Fatal("nonmember legacy write allowed")
	}

	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "legacy_guard_grant")
	// The managed native association must refuse a legacy write bypass even for
	// an otherwise authorized team member.
	if err := fixture.Service.GuardLegacySpaceAssociation(ctx, testsupport4datatug.OwnerUID, "sales", ref); err == nil {
		t.Fatal("managed native association allowed a legacy write bypass")
	} else {
		requireSpaceAccessCode(t, err, "typed_assignment_required")
	}
	// The same rule is owner-actor independent: a member with the grant may not
	// bypass the typed assignment either.
	if err := fixture.Service.GuardLegacySpaceAssociation(ctx, testsupport4datatug.MemberUID, "sales", ref); err == nil {
		t.Fatal("managed member allowed a legacy write bypass")
	}
	// An unassociated project (managed elsewhere) keeps the legacy path.
	seedGrantSpace(t, fixture, "support")
	if err := fixture.Service.GuardLegacySpaceAssociation(ctx, testsupport4datatug.OwnerUID, "support", ref); err != nil {
		t.Fatalf("unassociated other Space refused a legitimate legacy write: %v", err)
	}

	// Corrupt reciprocal evidence fails the guard closed instead of allowing a
	// bypass.
	if err := fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, project := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		project.Related["spaceus"]["spaces"]["sales@sales"] = &contract4linkage.RelatedItem{
			Associated:  true,
			RolesToItem: contract4linkage.RelationshipRoles{"unexpected": {}},
		}
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.Service.GuardLegacySpaceAssociation(ctx, testsupport4datatug.OwnerUID, "sales", ref); err == nil {
		t.Fatal("corrupt reciprocal graph allowed a legacy write bypass")
	} else {
		requireSpaceAccessCode(t, err, "conflict")
	}
}
