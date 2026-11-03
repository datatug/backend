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
	"github.com/sneat-co/sneat-go-core/facade"
)

func projectionProject(t *testing.T, db dal.DB, ref m.TeamProjectRef) *m.SharedLinkedProject {
	t.Helper()
	r, p := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return p
}

func projectionContainsContact(rows []m.SpaceAccessContact, space, contact string) bool {
	for _, row := range rows {
		if row.ContactRef.SpaceID == space && row.ContactRef.ContactID == contact {
			return true
		}
	}
	return false
}

func TestSpaceAccessGuardCoverageProjectionResiduals(t *testing.T) {
	ctx := context.Background()

	t.Run("direct_graph_error", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		ref := grantProjectRef(fixture)
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) {
			if project.Related["contactus"] == nil {
				project.Related["contactus"] = map[string]map[string]*contract4linkage.RelatedItem{"contacts": {}}
			}
			project.Related["contactus"]["contacts"][testsupport4datatug.OwnerContactID] = &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"not-a-role": {}}}
		})
		_, err := facade4datatug.GuardSpaceAccessContactProjection(ctx, fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, evalGuardProjectEntityRef(ref), projectionProject(t, fixture.DB, ref))
		if err == nil {
			t.Fatal("projection accepted an invalid direct graph")
		}
	})

	t.Run("authority_read_error", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		ref := grantProjectRef(fixture)
		db.readArmed, db.readCollect, db.readID = true, "spaceGrantCommands", "authority"
		_, err := facade4datatug.GuardSpaceAccessContactProjection(ctx, db, fixture.Service, testsupport4datatug.OwnerUID, evalGuardProjectEntityRef(ref), projectionProject(t, fixture.DB, ref))
		if !errors.Is(err, db.fault) {
			t.Fatalf("projection authority error = %T %v, want injected", err, err)
		}
	})

	t.Run("actor_absent_directory_and_cohort_errors", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "projection_directory_grant")
		rows, err := facade4datatug.GuardSpaceAccessContactProjection(ctx, fixture.DB, fixture.Service, testsupport4datatug.TargetUID, evalGuardProjectEntityRef(ref), projectionProject(t, fixture.DB, ref))
		if err != nil {
			t.Fatal(err)
		}
		if projectionContainsContact(rows, team.ID, team.MemberContactID) {
			t.Fatalf("actor absent from the target directory saw its contacts: %+v", rows)
		}

		// Oversized target cohort is skipped, never expanded into rows.
		space := nativeSpace(t, fixture.DB, team.ID)
		space.Data.UserIDs = make([]string, m.SpaceAccessMaxCohort+1)
		for i := range space.Data.UserIDs {
			space.Data.UserIDs[i] = testsupport4datatug.MemberUID
		}
		space.Data.UserIDs[0] = testsupport4datatug.OwnerUID
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, space.Record)
		})
		rows, err = facade4datatug.GuardSpaceAccessContactProjection(ctx, fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, evalGuardProjectEntityRef(ref), projectionProject(t, fixture.DB, ref))
		if err != nil {
			t.Fatal(err)
		}
		if projectionContainsContact(rows, team.ID, team.OwnerContactID) || projectionContainsContact(rows, team.ID, team.MemberContactID) {
			t.Fatalf("oversized cohort leaked contacts: %+v", rows)
		}
	})

	t.Run("root_lifecycle_skip", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "projection_root_grant")
		admitGuardBlankRoot(t, fixture, team.ID)
		rows, err := facade4datatug.GuardSpaceAccessContactProjection(ctx, fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, evalGuardProjectEntityRef(ref), projectionProject(t, fixture.DB, ref))
		if err != nil {
			t.Fatal(err)
		}
		if projectionContainsContact(rows, team.ID, team.MemberContactID) {
			t.Fatalf("blank root still projected target contacts: %+v", rows)
		}
	})

	t.Run("missing_and_corrupt_current_admission_skip", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "projection_admission_grant")
		generation := cmdGuardStateGeneration(t, fixture.DB, ref, team.ID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, generation, team.MemberContactID)
		rows, err := facade4datatug.GuardSpaceAccessContactProjection(ctx, fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, evalGuardProjectEntityRef(ref), projectionProject(t, fixture.DB, ref))
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ContactRef.SpaceID == team.ID && row.ContactRef.ContactID == team.MemberContactID && row.State == "readmission_required" {
				t.Fatalf("missing admission synthesized a refusal row: %+v", row)
			}
		}
		// Restore an admitted row, then corrupt only its stored identity.
		regrant := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "projection_admission_regrant")
		cmdGuardCorruptAdmission(t, fixture.DB, ref, team.ID, regrant.Generation, team.MemberContactID, "identity")
		rows, err = facade4datatug.GuardSpaceAccessContactProjection(ctx, fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, evalGuardProjectEntityRef(ref), projectionProject(t, fixture.DB, ref))
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ContactRef.SpaceID == team.ID && row.ContactRef.ContactID == team.MemberContactID && row.State == "readmission_required" {
				t.Fatalf("corrupt admission synthesized a refusal row: %+v", row)
			}
		}
	})

	t.Run("contact_port_and_roles_errors", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		ref := grantProjectRef(fixture)
		ownerRef := evalGuardContactRef(testsupport4datatug.SpaceID, testsupport4datatug.OwnerContactID)
		sentinel := errors.New("projection contacts sentinel")
		err := facade4datatug.GuardRunWithContactRefFault(t, fixture.Service, ownerRef, 1, sentinel, func() error {
			_, e := facade4datatug.GuardSpaceAccessContactProjection(ctx, fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, evalGuardProjectEntityRef(ref), projectionProject(t, fixture.DB, ref))
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("projection contact port error = %v, want sentinel", err)
		}
		err = facade4datatug.GuardRunWithContactRefFault(t, fixture.Service, ownerRef, 2, sentinel, func() error {
			_, e := facade4datatug.GuardSpaceAccessContactProjection(ctx, fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, evalGuardProjectEntityRef(ref), projectionProject(t, fixture.DB, ref))
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("projection effective roles error = %v, want sentinel", err)
		}
	})
}

func TestSpaceAccessGuardCoverageCommandsResidualProjectionAndParserFaults(t *testing.T) {
	ctx := context.Background()

	t.Run("snapshot_second_parser_fault", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "cmd_parser_seed")
		ref := grantProjectRef(fixture)
		sentinel := errors.New("snapshot contact parser sentinel")
		req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}
		err := facade4datatug.GuardRunWithSnapshotContactRolesFault(t, sentinel, func() error {
			_, e := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, req)
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("snapshot parser fault = %v, want sentinel", err)
		}
	})

	t.Run("read_projection_state_fault", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		ref := grantProjectRef(fixture)
		db.readArmed, db.readCollect, db.readID, db.readAfter = true, "spaceGrantCommands", "authority", 2
		_, err := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.OwnerUID, ref)
		if !errors.Is(err, db.fault) {
			t.Fatalf("read projection fault = %T %v, want injected", err, err)
		}
	})
}

func TestSpaceAccessGuardCoverageAdmitCapacityBlockedResidual(t *testing.T) {
	ctx := context.Background()
	fixture, team := cmdGuardNativeTeam(t)
	ref := grantProjectRef(fixture)
	grant := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_capacity_blocked_seed")
	cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, grant.Generation, team.MemberContactID)
	// Bound the active index at the technical maximum with distinct valid rows.
	records := make([]record.Record, 0, maxAdmitActiveRows)
	for i := 0; i < maxAdmitActiveRows; i++ {
		a := m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: team.ID, GrantGeneration: grant.Generation, RootLifecycleEpoch: rootEpoch(t, fixture, team.ID), ProjectLifecycleEpoch: projectLifecycleEpoch(t, fixture), MembershipGeneration: fixtureEpoch("admit", "capacity", fmt.Sprint(i)), BindingGeneration: fixtureEpoch("admit", "binding", fmt.Sprint(i)), ContactSpaceID: team.ID, ContactID: fmt.Sprintf("capacity_contact_%03d", i), State: "admitted"}
		a.Seal()
		records = append(records, m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", a.Key(), &a))
	}
	evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, records)
	})
	memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
	state, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID)
	if err != nil || state != "blocked" {
		t.Fatalf("capacity admission = %q %v, want blocked", state, err)
	}
	probe := eventGuardAdmissionRef(ref, team.ID, team.MemberContactID, grant.Generation)
	stored, err := eventGuardReadAdmission(fixture.DB, ref, probe)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != "blocked" || !stored.RefusalAnchorReliable {
		t.Fatalf("capacity blocked row = %+v, want reliable blocked anchor", stored)
	}
	if _, err = fixture.Service.ReadSharedProjectSummary(ctx, testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err == nil {
		t.Fatal("blocked admission authorized content")
	}
}

const maxAdmitActiveRows = 399
