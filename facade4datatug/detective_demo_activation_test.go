// Copyright 2026 DataTug
package facade4datatug

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type demoPersonalOwner struct{ deny bool }

type failingDemoPersonalActivator struct{ err error }

func (a failingDemoPersonalActivator) PlanPersonalCapabilityActivationInTransaction(_ facade.ContextWithUser, _ dal.ReadwriteTransaction, _ contract4spaceus.ReserveCapabilityRequest, _ time.Time) (contract4spaceus.PreparedRoleCapabilityActivation, error) {
	return nil, a.err
}

func (o demoPersonalOwner) VerifyPersonalOwner(_ context.Context, _ dal.ReadTransaction, actor, space string) error {
	if o.deny || actor != "actor" || space != "space" {
		return ErrSharedProjectUnauthorized
	}
	return nil
}

func demoActivationFixture(t *testing.T, owner demoPersonalOwner, activeContact bool) (dal.DB, *DetectiveService) {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	seedProjectContact(t, db, contactFixtureRef("space", "owner-contact"), "actor", activeContact)
	seedCoreSpaceWithRole(t, db, "space", "actor", const4contactus.SpaceMemberRoleOwner)
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID("space"))
		user := dbo4userus.NewUserEntry("actor")
		if err := tx.Get(ctx, space.Record); err != nil {
			return err
		}
		if err := tx.Get(ctx, user.Record); err != nil {
			return err
		}
		if err := tx.Update(ctx, space.Key, []update.Update{update.ByFieldName("type", coretypes.SpaceTypePersonal)}); err != nil {
			return err
		}
		return tx.Update(ctx, user.Key, []update.Update{update.ByFieldPath([]string{"spaces", "space", "type"}, coretypes.SpaceTypePersonal)})
	}); err != nil {
		t.Fatal(err)
	}
	catalog := models4datatug.ProjectRoleCatalog()
	roles := make([]string, len(catalog.Roles))
	for i, role := range catalog.Roles {
		roles[i] = string(role.ID)
	}
	links := &PaidProjectOwnerLinksOptions{Roles: ProjectRoleCatalog{Version: strconv.FormatUint(uint64(catalog.Version), 10), Roles: roles, OwnerRole: string(models4datatug.ProjectRoleOwner)}, Owner: projectContactFixturePort{}, Contacts: projectContactFixturePort{}}
	project, err := NewDetectiveSharedProjectService(db, &sharedCounterIDs{}, func() time.Time { return sharedTestTime }, links)
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemoWithActivation(detectiveDemoSpace{id: "space"}, owner, DetectivePersonalActivationOptions{Activator: facade4spaceus.NewCapabilityAuthority()}); err != nil {
		t.Fatal(err)
	}
	return db, service
}

func TestDetectiveDemoActivationNeedsNoPaidSettingsAndPreservesReplay(t *testing.T) {
	db, service := demoActivationFixture(t, demoPersonalOwner{}, true)
	ctx := facade.NewContextWithUserID(context.Background(), "actor")
	request := DetectiveDemoProjectRequest{OperationID: "new-personal-demo"}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", request)
	if err != nil {
		t.Fatal(err)
	}
	if ref.SpaceID != "space" || ref.ProjectID == "" {
		t.Fatalf("unexpected demo ref %+v", ref)
	}
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID("space"))
	if err := db.Get(ctx, space.Record); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, module := range space.Data.Modules {
		found = found || module == "datatug"
	}
	if !found {
		t.Fatal("new Space did not activate DataTug")
	}
	if state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, ""); err != nil {
		t.Fatalf("new demo state: %+v %v", state, err)
	}
	if err := db.Get(ctx, record.NewRecordWithData(models4datatug.NewCurrentPlanKey("space"), &models4datatug.PlanRecord{})); !record.IsNotFound(err) {
		// The demo must not have manufactured a paid plan.
		t.Fatalf("demo created a paid plan: %v", err)
	}
	if replay, err := service.CreateOrResumeDemo(ctx, "actor", request); err != nil || replay != ref {
		t.Fatalf("demo replay: %+v %v", replay, err)
	}
	if _, err := service.CreateOrResumeDemo(facade.NewContextWithUserID(context.Background(), "other"), "actor", DetectiveDemoProjectRequest{OperationID: "other"}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("cross actor admission: %v", err)
	}

	// Test new operation ID when project exists (line 100)
	otherOpReq := DetectiveDemoProjectRequest{OperationID: "second-op"}
	resumed, err := service.CreateOrResumeDemo(ctx, "actor", otherOpReq)
	if err != nil || resumed != ref {
		t.Fatalf("resumed demo: %+v %v", resumed, err)
	}

	// Deactivate contact to trigger readDemoProjectAccess failure on replay (line 94)
	err = db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef("space", "owner-contact"))
		var val projectContactFixture
		rec := record.NewRecordWithData(r.Key(), &val)
		if err := tx.Get(ctx, rec); err != nil {
			return err
		}
		val.Active = false
		return tx.Set(ctx, rec)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateOrResumeDemo(ctx, "actor", request); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized on replay with inactive contact, got %v", err)
	}

	// Deactivate contact to trigger readDemoProjectAccess failure on projectRecord.Exists() with new operation ID (line 105)
	thirdOpReq := DetectiveDemoProjectRequest{OperationID: "third-op"}
	if _, err := service.CreateOrResumeDemo(ctx, "actor", thirdOpReq); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized on project exists with inactive contact, got %v", err)
	}
}

func TestDetectiveDemoDeniedActivationRollsBackProjectAndCapability(t *testing.T) {
	db, service := demoActivationFixture(t, demoPersonalOwner{deny: true}, true)
	ctx := facade.NewContextWithUserID(context.Background(), "actor")
	if _, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "denied-demo"}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("denied owner: %v", err)
	}
	assertDataTugNotActivated(t, db)
}

func TestDetectiveDemoContactAndActivationDenialsRollback(t *testing.T) {
	for _, test := range []struct {
		name    string
		contact bool
		fail    bool
	}{
		{"inactive contact", false, false},
		{"core activation failure", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, service := demoActivationFixture(t, demoPersonalOwner{}, test.contact)
			if test.fail {
				probe := failingDemoPersonalActivator{err: errors.New("activation unavailable")}
				if err := service.ConfigureDemoWithActivation(detectiveDemoSpace{id: "space"}, demoPersonalOwner{}, DetectivePersonalActivationOptions{Activator: probe}); err != nil {
					t.Fatal(err)
				}
			}
			ctx := facade.NewContextWithUserID(context.Background(), "actor")
			if _, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "denied-demo"}); err == nil {
				t.Fatal("denied demo created")
			}
			assertDataTugNotActivated(t, db)
		})
	}
}

type failingApplyPreparedActivation struct{}

func (failingApplyPreparedActivation) Apply(_ context.Context, _ dal.ReadwriteTransaction) error {
	return errors.New("apply fail")
}

type failingApplyActivator struct{}

func (failingApplyActivator) PlanPersonalCapabilityActivationInTransaction(_ facade.ContextWithUser, _ dal.ReadwriteTransaction, _ contract4spaceus.ReserveCapabilityRequest, _ time.Time) (contract4spaceus.PreparedRoleCapabilityActivation, error) {
	return failingApplyPreparedActivation{}, nil
}

func TestDetectiveDemoActivationApplyError(t *testing.T) {
	_, service := demoActivationFixture(t, demoPersonalOwner{}, true)
	if err := service.ConfigureDemoWithActivation(detectiveDemoSpace{id: "space"}, demoPersonalOwner{}, DetectivePersonalActivationOptions{Activator: failingApplyActivator{}}); err != nil {
		t.Fatal(err)
	}
	ctx := facade.NewContextWithUserID(context.Background(), "actor")
	if _, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "apply-err-demo"}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized on Apply error, got %v", err)
	}
}
