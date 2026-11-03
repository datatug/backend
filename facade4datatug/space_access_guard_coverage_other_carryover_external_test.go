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
	"github.com/sneat-co/sneat-go-core/coretypes"
)

func TestSpaceAccessGuardCoverageOtherTeamProjectRecordFaults(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	integGuardAsBusinessTeam(t, p.DB)
	team := testsupport4datatug.SpaceID
	ref := integGuardTeamRef("p1")
	reader := integGuardTeamReader{titles: map[string]string{"p1": "Project one"}}
	service := facade4datatug.TeamProjectsService{DB: p.DB, ReadProject: reader.read}
	sentinel := errors.New("team record constructor sentinel")

	err := facade4datatug.GuardRunWithTeamProjectRecordFault(t, sentinel, func() error {
		_, e := service.ProjectTeams(context.Background(), testsupport4datatug.OwnerUID, ref)
		return e
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("ProjectTeams constructor fault = %T %v, want sentinel", err, err)
	}
	// The read-only listing still works after the fault is restored.
	if _, err = service.ProjectTeams(context.Background(), testsupport4datatug.OwnerUID, ref); err != nil {
		t.Fatalf("ProjectTeams after restore: %v", err)
	}

	err = facade4datatug.GuardRunWithTeamProjectRecordFault(t, sentinel, func() error {
		return service.SetProjectTeam(context.Background(), testsupport4datatug.OwnerUID, team, ref, true)
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("SetProjectTeam constructor fault = %T %v, want sentinel", err, err)
	}
	if integGuardTeamProjectExists(t, p.DB, team, ref) {
		t.Fatal("failed constructor fault wrote the team association")
	}
	if err = service.SetProjectTeam(context.Background(), testsupport4datatug.OwnerUID, team, ref, true); err != nil {
		t.Fatalf("SetProjectTeam retry after fault: %v", err)
	}
	if !integGuardTeamProjectExists(t, p.DB, team, ref) {
		t.Fatal("retry did not write the team association")
	}
}

func TestSpaceAccessGuardCoverageOtherLifecycleRemovalFaults(t *testing.T) {
	sentinel := errors.New("lifecycle directed removal sentinel")
	matchProjectRemoval := func(_ coretypes.SpaceID, c contract4linkage.RelationshipItemRolesCommand) bool {
		return c.Remove != nil && c.ItemRef.Collection == "projects"
	}

	t.Run("contact_edge_removal", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		integGuardPromoteToCloud(t, fixture)
		err := facade4datatug.GuardRunWithApplyDirectedFault(t, matchProjectRemoval, sentinel, func() error {
			_, e := integGuardDelete(fixture, testsupport4datatug.OwnerUID, integGuardReadProject(t, fixture).Title)
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("contact edge removal fault = %T %v, want sentinel", err, err)
		}
		if !integGuardProjectExists(t, fixture) {
			t.Fatal("failed contact edge removal deleted the project")
		}
		if _, err = integGuardDelete(fixture, testsupport4datatug.OwnerUID, integGuardReadProject(t, fixture).Title); err != nil {
			t.Fatalf("delete retry after contact edge fault: %v", err)
		}
		if integGuardProjectExists(t, fixture) {
			t.Fatal("retry did not delete the project")
		}
	})

	t.Run("space_edge_removal", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		ref := grantProjectRef(fixture)
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) {
			if project.Related["spaceus"] == nil {
				project.Related["spaceus"] = map[string]map[string]*contract4linkage.RelatedItem{"spaces": {}}
			}
			project.Related["spaceus"]["spaces"]["sales@sales"] = &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}}
			project.LinkageRevision++
		})
		projectKey := ref.ProjectID + "@" + ref.SpaceID
		linkage := map[string]any{
			"related": map[string]any{"datatug": map[string]any{"projects": map[string]any{
				projectKey: map[string]any{"associated": true, "rolesOfItem": map[string]any{"viewer": map[string]any{}}},
			}}},
			"relatedIDs":          []string{"-"},
			"projectSpaceVersion": int64(1),
		}
		linkageKey := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "sales"), "ext", "linkage")
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, record.NewRecordWithData(linkageKey, &linkage))
		})
		integGuardPromoteToCloud(t, fixture)
		matchSales := func(spaceID coretypes.SpaceID, c contract4linkage.RelationshipItemRolesCommand) bool {
			return spaceID == coretypes.SpaceID("sales") && c.Remove != nil && c.ItemRef.Collection == "projects"
		}
		err := facade4datatug.GuardRunWithApplyDirectedFault(t, matchSales, sentinel, func() error {
			_, e := integGuardDelete(fixture, testsupport4datatug.OwnerUID, integGuardReadProject(t, fixture).Title)
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("space edge removal fault = %T %v, want sentinel", err, err)
		}
		if !integGuardProjectExists(t, fixture) {
			t.Fatal("failed space edge removal deleted the project")
		}
	})
}

func TestSpaceAccessGuardCoverageOtherAIEligibilityAdmissionReadFault(t *testing.T) {
	fixture, db := evalGuardFaultFixture(t)
	ref := grantProjectRef(fixture)
	admissionRecord, _ := m.NewProjectAdmissionRecord(ref.SpaceID, ref.ProjectID)
	db.readArmed, db.readCollect, db.readID = true, admissionRecord.Key().Collection(), fmt.Sprint(admissionRecord.Key().ID)
	_, err := fixture.Service.ReadSharedProjectAIEligibility(context.Background(), testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID)
	if !errors.Is(err, facade4datatug.ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("AI admission read fault classification = %T %v, want ErrProjectAIEligibilityUnavailable", err, err)
	}
}
