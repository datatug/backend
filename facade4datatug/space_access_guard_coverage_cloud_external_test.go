package facade4datatug_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	facade4datatug "github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestSpaceAccessGuardCoverageCloudManagedAccessProjection(t *testing.T) {
	t.Run("missing_admission", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		got, err := f.service.ReadCloudProjectAccess(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject)
		if err != nil {
			t.Fatal(err)
		}
		if got.You != "owner" || len(got.Bases) == 0 || f.admission() != nil {
			t.Fatalf("admission-free projection = %+v (admission=%+v)", got, f.admission())
		}
	})
	for _, tc := range []struct {
		name, role, user, contact, want string
	}{
		// The owner projection (including bases and the admission-free path) is
		// asserted by the missing_admission subtest above; a second owner grant
		// would introduce another funding admission rather than exercise the
		// managed-run projection.
		{name: "contributor", role: "contributor", user: testsupport4datatug.MemberUID, contact: testsupport4datatug.MemberContactID, want: "contributor"},
		{name: "viewer", role: "viewer", user: testsupport4datatug.MemberUID, contact: testsupport4datatug.MemberContactID, want: "viewer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fundGuardNewFixtureWithMemberRole(t, sneatcoretesting.NewMemoryDB(), tc.role)
			f.seedPro(testsupport4datatug.OwnerUID, nil)
			f.grant(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"}, "cloud_projection_"+tc.name)
			got, err := f.service.ReadCloudProjectAccess(context.Background(), tc.user, fundGuardSpace, fundGuardProject)
			if err != nil {
				t.Fatal(err)
			}
			if got.You != tc.want {
				t.Fatalf("projection role = %q, want %q", got.You, tc.want)
			}
			if len(got.Bases) == 0 {
				t.Fatal("projection dropped the authority bases")
			}
			grant, ok := got.Spaces[fundGuardSpace]
			if !ok || grant.State != "active" || len(grant.Roles) == 0 || grant.Revision == 0 || grant.Generation == 0 {
				t.Fatalf("projection Space grant = %+v (present=%v)", grant, ok)
			}
			if _, project := f.project(); project.Access != m.AccessProtected || project.ConnectionCatalog != m.ConnectionCatalogOwn {
				t.Fatal("projection changed the managed project basis")
			}
		})
	}
}

func TestSpaceAccessGuardCoverageCloudManagedAccessSkips(t *testing.T) {
	f := fundGuardNewFixture(t)
	f.seedPro(testsupport4datatug.OwnerUID, nil)
	seedGrantSpace(t, f.base, "support")
	f.grant(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"}, "cloud_skip_sales")
	f.grant(testsupport4datatug.OwnerUID, "support", []string{"viewer"}, "cloud_skip_support")

	fundGuardRemoveUserSpace(t, f, testsupport4datatug.MemberUID, "support")
	memberView, err := f.service.ReadCloudProjectAccess(context.Background(), testsupport4datatug.MemberUID, fundGuardSpace, fundGuardProject)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := memberView.Spaces["support"]; found {
		t.Fatal("non-member received a reciprocal Space grant")
	}
	if _, found := memberView.Spaces[fundGuardSpace]; !found {
		t.Fatal("member lost the Space they still belong to")
	}

	f.deleteSpaceLinkage("support")
	ownerView, err := f.service.ReadCloudProjectAccess(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := ownerView.Spaces["support"]; found {
		t.Fatal("missing reciprocal linkage was projected as an active grant")
	}
	if _, found := ownerView.Spaces[fundGuardSpace]; !found {
		t.Fatal("healthy reciprocal linkage was dropped with the broken one")
	}
}

func TestSpaceAccessGuardCoverageCloudManagedAccessRefusals(t *testing.T) {
	t.Run("missing_project", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		if _, err := f.service.ReadCloudProjectAccess(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, "missing-project"); !errors.Is(err, facade4datatug.ErrCloudProjectUnavailable) {
			t.Fatalf("missing project = %v", err)
		}
	})
	t.Run("archived_project", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.updateProject(func(project *m.SharedLinkedProject) { project.Archived = &m.Created{At: f.now} })
		if _, err := f.service.ReadCloudProjectAccess(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("archived project = %v", err)
		}
	})
	t.Run("deleted_project", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.updateProject(func(project *m.SharedLinkedProject) { project.Status = "deleted" })
		if _, err := f.service.ReadCloudProjectAccess(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("deleted project = %v", err)
		}
	})
	t.Run("nil_service", func(t *testing.T) {
		var service *facade4datatug.SharedProjectService
		if _, err := service.ReadCloudProjectAccess(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject); !errors.Is(err, facade4datatug.ErrCloudProjectSharingUnavailable) {
			t.Fatalf("nil service = %v", err)
		}
	})
}

func TestSpaceAccessGuardCoverageCloudManagedAccessStateAndGraphErrors(t *testing.T) {
	t.Run("state_read_error", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		f.grant(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"}, "cloud_state_error")
		f.writeAuthority("not-the-current-policy", 1)
		_, err := f.service.ReadCloudProjectAccess(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject)
		if code := fundGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("state read refusal code = %q", code)
		}
	})
	t.Run("project_space_ids_error", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		f.grant(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"}, "cloud_graph_error")
		f.addMalformedSpaceAssociation()
		_, err := f.service.ReadCloudProjectAccess(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject)
		if code := fundGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("project Space ids refusal code = %q", code)
		}
	})
}

func TestSpaceAccessGuardCoverageCloudManagedAIAdmissionBranches(t *testing.T) {
	t.Run("admission_not_found", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		if _, err := f.service.ReadSharedProjectAIEligibility(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject); !errors.Is(err, facade4datatug.ErrProjectAIEligibilityUnavailable) {
			t.Fatalf("missing admission = %v", err)
		}
	})
	t.Run("owner_and_sponsored_non_owner", func(t *testing.T) {
		f := fundGuardNewFixtureWithMemberRole(t, sneatcoretesting.NewMemoryDB(), "contributor")
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		f.grant(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"}, "cloud_ai_admission")
		admissionBefore := f.admission()
		if admissionBefore == nil {
			t.Fatal("grant wrote no owner admission")
		}
		planBefore, appBefore := f.planAndApp()
		quotaBefore := f.quota()
		owner, err := f.service.ReadSharedProjectAIEligibility(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject)
		if err != nil || !owner.AIAllowed {
			t.Fatalf("owner AI eligibility = %+v, %v", owner, err)
		}
		nonOwner, err := f.service.ReadSharedProjectAIEligibility(context.Background(), testsupport4datatug.MemberUID, fundGuardSpace, fundGuardProject)
		if err != nil || !nonOwner.AIAllowed {
			t.Fatalf("sponsored non-owner AI eligibility = %+v, %v", nonOwner, err)
		}
		planAfter, appAfter := f.planAndApp()
		if !reflect.DeepEqual(planBefore, planAfter) || !reflect.DeepEqual(appBefore, appAfter) {
			t.Fatal("AI eligibility changed the current plan or payment provenance")
		}
		quotaAfter := f.quota()
		if !reflect.DeepEqual(quotaBefore, quotaAfter) {
			t.Fatalf("AI eligibility changed the quota: before=%+v after=%+v", quotaBefore, quotaAfter)
		}
		if admissionAfter := f.admission(); admissionAfter == nil || !reflect.DeepEqual(*admissionBefore, *admissionAfter) {
			t.Fatalf("AI eligibility rewrote the immutable admission: before=%+v after=%+v", admissionBefore, admissionAfter)
		}
	})
	t.Run("sponsor_projection_error", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		f.grant(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"}, "cloud_ai_invalid_sponsor")
		fundGuardRewriteAdmissionProduct(t, f, "datatugx")
		if _, err := f.service.ReadSharedProjectAIEligibility(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject); !errors.Is(err, facade4datatug.ErrProjectAIEligibilityUnavailable) {
			t.Fatalf("invalid sponsor admission = %v", err)
		}
	})
	t.Run("stranger_unauthorized", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		f.grant(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"}, "cloud_ai_stranger")
		if _, err := f.service.ReadSharedProjectAIEligibility(context.Background(), "guard_stranger", fundGuardSpace, fundGuardProject); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("stranger = %v", err)
		}
	})
	t.Run("nil_paid_service", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		legacy, err := facade4datatug.NewSharedProjectService(f.db, fundGuardIDs{}, fundGuardAuthority{}, func() time.Time { return f.now })
		if err != nil {
			t.Fatal(err)
		}
		if _, err = legacy.ReadSharedProjectAIEligibility(context.Background(), testsupport4datatug.OwnerUID, fundGuardSpace, fundGuardProject); !errors.Is(err, facade4datatug.ErrProjectAIEligibilityUnavailable) {
			t.Fatalf("nil paid service = %v", err)
		}
	})
}

func fundGuardRemoveUserSpace(t *testing.T, f *fundGuardFixture, user, space string) {
	t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		entry := dbo4userus.NewUserEntry(user)
		if err := tx.Get(ctx, entry.Record); err != nil {
			return err
		}
		delete(entry.Data.Spaces, space)
		entry.Data.SpaceIDs = slices.DeleteFunc(entry.Data.SpaceIDs, func(id string) bool { return id == space })
		return tx.Set(ctx, entry.Record)
	}); err != nil {
		t.Fatal(err)
	}
}

func fundGuardRewriteAdmissionProduct(t *testing.T, f *fundGuardFixture, product string) {
	t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, admission := m.NewProjectAdmissionRecord(fundGuardSpace, fundGuardProject)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		admission.Product = product
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
}
