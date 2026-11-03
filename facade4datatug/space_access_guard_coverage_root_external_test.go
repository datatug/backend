package facade4datatug_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contract4contactus"
	eventdal "github.com/sneat-co/sneat-ext-contracts/contactus/dal4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// eventGuardIDs is a deterministic ID generator for a locally composed service.
type eventGuardIDs struct{}

func (eventGuardIDs) NewID(context.Context) (string, error) { return "event_guard_project", nil }

// eventGuardRootAuthority is a test-only native Core contract wrapper. Faults
// are only injected where a healthy native reader/writer cannot be produced.
type eventGuardRootAuthority struct {
	delegate contract4spaceus.RootSpaceLifecycleAuthority
	read     func(ctx context.Context, tx dal.ReadSession, spaceID coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error)
	prepare  func(ctx context.Context, tx dal.ReadwriteTransaction, request contract4spaceus.RootSpaceLegacyLifecycleEnrollmentRequest) (contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment, error)
	reads    int
}

func (a *eventGuardRootAuthority) ReadRootSpaceLifecycleInSession(ctx context.Context, tx dal.ReadSession, spaceID coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
	a.reads++
	if a.read != nil {
		return a.read(ctx, tx, spaceID)
	}
	return a.delegate.ReadRootSpaceLifecycleInSession(ctx, tx, spaceID)
}

func (a *eventGuardRootAuthority) TransitionRootSpaceStatus(ctx facade.ContextWithUser, request contract4spaceus.RootSpaceStatusTransitionRequest) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
	return a.delegate.TransitionRootSpaceStatus(ctx, request)
}

func (a *eventGuardRootAuthority) PrepareRootSpaceLegacyLifecycleEnrollmentInTransaction(ctx context.Context, tx dal.ReadwriteTransaction, request contract4spaceus.RootSpaceLegacyLifecycleEnrollmentRequest) (contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment, error) {
	if a.prepare != nil {
		return a.prepare(ctx, tx, request)
	}
	return a.delegate.PrepareRootSpaceLegacyLifecycleEnrollmentInTransaction(ctx, tx, request)
}

// eventGuardRootPlan is a test-only prepared native root enrollment plan.
type eventGuardRootPlan struct {
	snapshot contract4spaceus.RootSpaceLifecycleSnapshot
	apply    func(ctx context.Context, tx dal.ReadwriteTransaction) error
}

func (p *eventGuardRootPlan) Snapshot() contract4spaceus.RootSpaceLifecycleSnapshot {
	return p.snapshot
}

func (p *eventGuardRootPlan) Apply(ctx context.Context, tx dal.ReadwriteTransaction) error {
	if p.apply == nil {
		return nil
	}
	return p.apply(ctx, tx)
}

func eventGuardHostRootAuthority() contract4spaceus.RootSpaceLifecycleAuthority {
	return host4datatug.RootSpaceLifecycle()
}

func eventGuardRootUnavailable() error {
	return contract4spaceus.ErrRootSpaceLifecycleUnavailable
}

func eventGuardTransitionRequest(spaceID, status string) contract4spaceus.RootSpaceStatusTransitionRequest {
	return contract4spaceus.RootSpaceStatusTransitionRequest{SpaceID: coretypes.SpaceID(spaceID), TargetStatus: dbmodels.Status(status)}
}

func eventGuardRootSnapshot(spaceID, epoch string) contract4spaceus.RootSpaceLifecycleSnapshot {
	return contract4spaceus.RootSpaceLifecycleSnapshot{SpaceID: coretypes.SpaceID(spaceID), SpaceType: coretypes.SpaceType("company"), Status: dbmodels.StatusActive, LifecycleEpoch: epoch, Version: 1}
}

// eventGuardNewBusinessService composes a service on the fixture database with
// a caller-supplied native root lifecycle authority (nil is a valid input).
func eventGuardNewBusinessService(t *testing.T, fixture *testsupport4datatug.ProtectedProject, authority contract4spaceus.RootSpaceLifecycleAuthority) *facade4datatug.SharedProjectService {
	t.Helper()
	options := fixture.Business
	options.RootLifecycle = authority
	service, err := facade4datatug.NewActivatingBusinessSharedProjectService(fixture.DB, eventGuardIDs{}, time.Now, options, facade4datatug.SharedProjectActivationOptions{
		Activator:      facade4spaceus.NewCapabilityAuthority(),
		RequiredRoles:  []string{"owner"},
		InventoryQuery: fixture.DB,
	})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func eventGuardPreviewRoles(fixture *testsupport4datatug.ProtectedProject, service *facade4datatug.SharedProjectService, actor, space string, roles []string) (m.SpaceAccessPreview, error) {
	ctx := facade.NewContextWithUserID(context.Background(), actor)
	return service.PreviewSpaceAccess(ctx, actor, m.SpaceAccessRequest{ProjectRef: grantProjectRef(fixture), GranteeSpaceID: space, Intent: m.SpaceAccessSetRoles, Roles: roles})
}

func eventGuardPreviewContact(fixture *testsupport4datatug.ProtectedProject, service *facade4datatug.SharedProjectService, actor, space, contact string, intent m.SpaceAccessIntent) (m.SpaceAccessPreview, error) {
	ctx := facade.NewContextWithUserID(context.Background(), actor)
	return service.PreviewSpaceAccess(ctx, actor, m.SpaceAccessRequest{ProjectRef: grantProjectRef(fixture), Intent: intent, ContactRef: &m.SpaceAccessContactRef{SpaceID: space, ContactID: contact}})
}

func eventGuardPreviewAndCommit(fixture *testsupport4datatug.ProtectedProject, service *facade4datatug.SharedProjectService, actor, space string, roles []string, operation string) (m.SpaceAccessCommit, error) {
	ctx := facade.NewContextWithUserID(context.Background(), actor)
	ref := grantProjectRef(fixture)
	preview, err := service.PreviewSpaceAccess(ctx, actor, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: space, Intent: m.SpaceAccessSetRoles, Roles: roles})
	if err != nil {
		return m.SpaceAccessCommit{}, err
	}
	return service.CommitSpaceAccess(ctx, actor, ref, preview.PreviewID, operation)
}

func eventGuardLinkageRevision(t *testing.T, fixture *testsupport4datatug.ProtectedProject) int64 {
	t.Helper()
	record, project := m.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, fixture.ProjectID)
	if err := fixture.DB.Get(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	return project.LinkageRevision
}

func eventGuardContactRig(t *testing.T, db dal.DB) (*testsupport4datatug.ProtectedProject, testsupport4datatug.NativeBusinessSpace, m.TeamProjectRef) {
	t.Helper()
	testsupport4datatug.EnsureNativeContactusComposition()
	fixture := testsupport4datatug.NewProtectedProjectWithDatabase(t, db)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, fixture.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	team := teams[0]
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_contact_grant")
	return fixture, team, grantProjectRef(fixture)
}

func TestNativeSpaceGuardCoverageRootProofReads(t *testing.T) {
	t.Run("legacy blank root epoch is an original proof state", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_proof_grant")
		// Simulate loss of the legacy root lifecycle metadata only; the complete
		// reciprocal membership graph stays intact.
		root := nativeSpace(t, fixture.DB, "sales")
		root.Data.LifecycleEpoch = ""
		if err := fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, root.Record)
		}); err != nil {
			t.Fatal(err)
		}
		authority := &eventGuardRootAuthority{delegate: eventGuardHostRootAuthority()}
		authority.read = func(context.Context, dal.ReadSession, coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
			return contract4spaceus.RootSpaceLifecycleSnapshot{}, eventGuardRootUnavailable()
		}
		service := eventGuardNewBusinessService(t, fixture, authority)
		if _, err := eventGuardPreviewRoles(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}); err != nil {
			t.Fatalf("legacy blank root epoch blocked preview: %v", err)
		}
		if got := nativeSpace(t, fixture.DB, "sales").Data.LifecycleEpoch; got != "" {
			t.Fatalf("preview minted root metadata: %q", got)
		}
	})

	t.Run("corrupt root epoch fails closed", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_proof_corrupt")
		root := nativeSpace(t, fixture.DB, "sales")
		if err := fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			data := map[string]any{}
			r := record.NewRecordWithData(root.Record.Key(), &data)
			if err := tx.Get(ctx, r); err != nil {
				return err
			}
			data["LifecycleEpoch"] = "not-a-canonical-epoch"
			return tx.Set(ctx, r)
		}); err != nil {
			t.Fatal(err)
		}
		authority := &eventGuardRootAuthority{delegate: eventGuardHostRootAuthority()}
		authority.read = func(context.Context, dal.ReadSession, coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
			return contract4spaceus.RootSpaceLifecycleSnapshot{}, eventGuardRootUnavailable()
		}
		if err := fixture.Service.ConfigureRootSpaceLifecycle(authority); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fixture.Service.ConfigureRootSpaceLifecycle(eventGuardHostRootAuthority()) })
		_, err := eventGuardPreviewRoles(fixture, fixture.Service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"})
		if !errors.Is(err, contract4spaceus.ErrRootSpaceLifecycleUnavailable) {
			t.Fatalf("corrupt epoch preview error = %v, want ErrRootSpaceLifecycleUnavailable", err)
		}
		raw := map[string]any{}
		if err := fixture.DB.Get(context.Background(), record.NewRecordWithData(root.Record.Key(), &raw)); err != nil {
			t.Fatal(err)
		}
		if got := raw["LifecycleEpoch"]; got != "not-a-canonical-epoch" {
			t.Fatalf("corrupt epoch was repaired: %q", got)
		}
	})

	t.Run("invalid native snapshot is a conflict", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_proof_snapshot")
		authority := &eventGuardRootAuthority{
			delegate: eventGuardHostRootAuthority(),
			read: func(_ context.Context, _ dal.ReadSession, spaceID coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
				// A snapshot without a canonical epoch is not lifecycle evidence.
				return eventGuardRootSnapshot(string(spaceID), ""), nil
			},
		}
		service := eventGuardNewBusinessService(t, fixture, authority)
		_, err := eventGuardPreviewRoles(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"})
		if code := eventGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("invalid snapshot code = %q (%v), want conflict", code, err)
		}
	})

	t.Run("snapshot for another Space is a conflict", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_proof_mismatch")
		authority := &eventGuardRootAuthority{
			delegate: eventGuardHostRootAuthority(),
			read: func(context.Context, dal.ReadSession, coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
				return eventGuardRootSnapshot("support", fixtureEpoch("support", "root")), nil
			},
		}
		service := eventGuardNewBusinessService(t, fixture, authority)
		_, err := eventGuardPreviewRoles(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"})
		if code := eventGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("mismatched snapshot code = %q (%v), want conflict", code, err)
		}
	})

	t.Run("native authority error propagates", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_proof_error")
		fault := errors.New("native root lifecycle read fault")
		authority := &eventGuardRootAuthority{
			delegate: eventGuardHostRootAuthority(),
			read: func(context.Context, dal.ReadSession, coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
				return contract4spaceus.RootSpaceLifecycleSnapshot{}, fault
			},
		}
		service := eventGuardNewBusinessService(t, fixture, authority)
		_, err := eventGuardPreviewRoles(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"})
		if !errors.Is(err, fault) {
			t.Fatalf("authority error = %v, want %v", err, fault)
		}
	})

	t.Run("absent native authority is unavailable", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_proof_absent")
		service := eventGuardNewBusinessService(t, fixture, nil)
		_, err := eventGuardPreviewRoles(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"})
		if code := eventGuardErrorCode(t, err); code != "unavailable" {
			t.Fatalf("absent authority code = %q (%v), want unavailable", code, err)
		}
	})

	t.Run("delegating native authority reads current root proof", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_proof_delegate")
		authority := &eventGuardRootAuthority{delegate: eventGuardHostRootAuthority()}
		service := eventGuardNewBusinessService(t, fixture, authority)
		if _, err := eventGuardPreviewRoles(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}); err != nil {
			t.Fatal(err)
		}
		if authority.reads < 1 {
			t.Fatal("native root lifecycle authority was never consulted")
		}
	})
}

func TestNativeSpaceGuardCoverageRootContactReads(t *testing.T) {
	t.Run("invalid contact identifier is unauthorized", func(t *testing.T) {
		fixture, team, _ := eventGuardContactRig(t, sneatcoretesting.NewMemoryDB())
		_, err := eventGuardPreviewContact(fixture, fixture.Service, testsupport4datatug.OwnerUID, team.ID, team.MemberContactID+"-unsafe", m.SpaceAccessUnlinkContact)
		if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("invalid contact preview error = %v, want ErrSharedProjectUnauthorized", err)
		}
	})

	t.Run("provider read failure propagates without writes", func(t *testing.T) {
		db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		fixture, team, ref := eventGuardContactRig(t, db)
		before, beforeExists := grantAuthorityRevision(t, fixture.DB, ref)
		linkage := eventGuardLinkageRevision(t, fixture)
		fault := errors.New("project contact read fault")
		contactKey := dal4contactus.NewContactEntry(coretypes.SpaceID(team.ID), team.MemberContactID).Record.Key()
		db.failGetKeys = eventGuardArmKey(nil, contactKey, fault)
		_, err := eventGuardPreviewContact(fixture, fixture.Service, testsupport4datatug.OwnerUID, team.ID, team.MemberContactID, m.SpaceAccessUnlinkContact)
		if !errors.Is(err, fault) {
			t.Fatalf("contact read fault = %v, want %v", err, fault)
		}
		if revision, exists := grantAuthorityRevision(t, fixture.DB, ref); revision != before || exists != beforeExists {
			t.Fatalf("failed contact read wrote grant state: %d/%v", revision, exists)
		}
		if got := eventGuardLinkageRevision(t, fixture); got != linkage {
			t.Fatalf("failed contact read wrote project linkage revision %d", got)
		}
	})

	t.Run("contact user mismatch is denied", func(t *testing.T) {
		fixture, team, ref := eventGuardContactRig(t, sneatcoretesting.NewMemoryDB())
		contact := nativeContact(t, fixture.DB, team.ID, team.MemberContactID)
		contact.Data.UserID = testsupport4datatug.OwnerUID
		if err := fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, contact.Record)
		}); err != nil {
			t.Fatal(err)
		}
		before, beforeExists := grantAuthorityRevision(t, fixture.DB, ref)
		_, err := eventGuardPreviewContact(fixture, fixture.Service, testsupport4datatug.OwnerUID, team.ID, team.MemberContactID, m.SpaceAccessReadmitContact)
		if code := eventGuardErrorCode(t, err); code != "denied" {
			t.Fatalf("contact user mismatch code = %q (%v), want denied", code, err)
		}
		if revision, exists := grantAuthorityRevision(t, fixture.DB, ref); revision != before || exists != beforeExists {
			t.Fatalf("denied readmit wrote grant state: %d/%v", revision, exists)
		}
		if got := nativeContact(t, fixture.DB, team.ID, team.MemberContactID).Data.UserID; got != testsupport4datatug.OwnerUID {
			t.Fatalf("denied readmit rewrote the contact user: %q", got)
		}
	})
}

func TestNativeSpaceGuardCoverageRootEnrollment(t *testing.T) {
	t.Run("legacy enrollment writes root, contact and project epochs", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedLegacyBlankEpochGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		if got := nativeSpace(t, fixture.DB, "sales").Data.LifecycleEpoch; got != "" {
			t.Fatalf("legacy root already enrolled: %q", got)
		}
		result, err := eventGuardPreviewAndCommit(fixture, fixture.Service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, "event_guard_legacy_enroll")
		if err != nil {
			t.Fatal(err)
		}
		root := nativeSpace(t, fixture.DB, "sales")
		if !validFixtureEpoch(root.Data.LifecycleEpoch) {
			t.Fatalf("confirmed enrollment did not mint a root lifecycle epoch: %q", root.Data.LifecycleEpoch)
		}
		if epoch := projectLifecycleEpoch(t, fixture); !validFixtureEpoch(epoch) {
			t.Fatalf("confirmed enrollment did not mint a project lifecycle epoch: %q", epoch)
		}
		for _, identity := range []struct{ contactID, userID string }{{testsupport4datatug.OwnerContactID, testsupport4datatug.OwnerUID}, {testsupport4datatug.MemberContactID, testsupport4datatug.MemberUID}} {
			contactID := identity.contactID
			contact := nativeContact(t, fixture.DB, "sales", contactID)
			if !validFixtureEpoch(contact.Data.MembershipGeneration) || !validFixtureEpoch(contact.Data.BindingGeneration) {
				t.Fatalf("confirmed enrollment did not enroll contact %s: %+v", contactID, contact.Data)
			}
			expected := eventGuardExpectedAdmission(t, fixture, ref, "sales", contactID, result.Generation)
			stored, e := eventGuardReadAdmission(fixture.DB, ref, expected)
			if e != nil || stored != expected {
				t.Fatalf("enrolled admission %s = %+v, want %+v (%v)", contactID, stored, expected, e)
			}
			event := eventGuardContactEvent("sales", contactID, identity.userID, contact.Data.MembershipGeneration, contact.Data.BindingGeneration)
			if err := eventGuardEventExists(fixture.DB, event); err != nil {
				t.Fatalf("confirmed enrollment minted no native event for %s: %v", contactID, err)
			}
		}
		// The pure project-incarnation write is a separate update of the same row.
		if result.Generation < 1 || result.Revision < 1 {
			t.Fatalf("enrollment commit %+v", result)
		}
	})

	t.Run("planner without a prepared plan fails closed", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		rootBefore := rootEpoch(t, fixture, "sales")
		linkage := eventGuardLinkageRevision(t, fixture)
		authority := &eventGuardRootAuthority{
			delegate: eventGuardHostRootAuthority(),
			prepare: func(context.Context, dal.ReadwriteTransaction, contract4spaceus.RootSpaceLegacyLifecycleEnrollmentRequest) (contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment, error) {
				return nil, nil
			},
		}
		service := eventGuardNewBusinessService(t, fixture, authority)
		_, err := eventGuardPreviewAndCommit(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, "event_guard_missing_plan")
		if code := eventGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("missing plan code = %q (%v), want conflict", code, err)
		}
		eventGuardAssertNoGrantState(t, fixture, ref, rootBefore, linkage)
	})

	t.Run("planner snapshot for another Space fails closed", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		rootBefore := rootEpoch(t, fixture, "sales")
		linkage := eventGuardLinkageRevision(t, fixture)
		authority := &eventGuardRootAuthority{
			delegate: eventGuardHostRootAuthority(),
			prepare: func(_ context.Context, _ dal.ReadwriteTransaction, request contract4spaceus.RootSpaceLegacyLifecycleEnrollmentRequest) (contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment, error) {
				return &eventGuardRootPlan{snapshot: eventGuardRootSnapshot(string(request.SpaceID)+"_other", fixtureEpoch("other", "root"))}, nil
			},
		}
		service := eventGuardNewBusinessService(t, fixture, authority)
		_, err := eventGuardPreviewAndCommit(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, "event_guard_snapshot_mismatch")
		if code := eventGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("mismatched plan snapshot code = %q (%v), want conflict", code, err)
		}
		eventGuardAssertNoGrantState(t, fixture, ref, rootBefore, linkage)
	})

	t.Run("planner prepare error propagates", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		rootBefore := rootEpoch(t, fixture, "sales")
		linkage := eventGuardLinkageRevision(t, fixture)
		fault := errors.New("root enrollment prepare fault")
		authority := &eventGuardRootAuthority{
			delegate: eventGuardHostRootAuthority(),
			prepare: func(context.Context, dal.ReadwriteTransaction, contract4spaceus.RootSpaceLegacyLifecycleEnrollmentRequest) (contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment, error) {
				return nil, fault
			},
		}
		service := eventGuardNewBusinessService(t, fixture, authority)
		_, err := eventGuardPreviewAndCommit(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, "event_guard_prepare_error")
		if !errors.Is(err, fault) {
			t.Fatalf("prepare fault = %v, want %v", err, fault)
		}
		eventGuardAssertNoGrantState(t, fixture, ref, rootBefore, linkage)
	})

	t.Run("root enrollment write refusal rolls the whole grant back", func(t *testing.T) {
		db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		fixture := testsupport4datatug.NewProtectedProjectWithDatabase(t, db)
		seedLegacyBlankEpochGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		linkage := eventGuardLinkageRevision(t, fixture)
		fault := errors.New("root enrollment write fault")
		rootKey := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID("sales")).Record.Key()
		db.failUpdateKeys = eventGuardArmKey(db.failUpdateKeys, rootKey, fault)
		db.failSetKeys = eventGuardArmKey(db.failSetKeys, rootKey, fault)
		db.failInsertKeys = eventGuardArmKey(db.failInsertKeys, rootKey, fault)
		_, err := eventGuardPreviewAndCommit(fixture, fixture.Service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, "event_guard_root_fault")
		if err == nil {
			t.Fatal("root enrollment write fault was ignored")
		}
		if got := nativeSpace(t, fixture.DB, "sales").Data.LifecycleEpoch; got != "" {
			t.Fatalf("failed grant persisted a root lifecycle epoch: %q", got)
		}
		for _, contactID := range []string{testsupport4datatug.OwnerContactID, testsupport4datatug.MemberContactID} {
			if got := nativeContact(t, fixture.DB, "sales", contactID).Data.MembershipGeneration; got != "" {
				t.Fatalf("failed grant persisted contact %s membership epoch: %q", contactID, got)
			}
		}
		eventGuardAssertNoGrantState(t, fixture, ref, "", linkage)
	})

	t.Run("project epoch write refusal rolls back enrollment", func(t *testing.T) {
		db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		fixture := testsupport4datatug.NewProtectedProjectWithDatabase(t, db)
		seedGrantSpace(t, fixture, "sales")
		setProjectLifecycleEpoch(t, fixture, "")
		ref := grantProjectRef(fixture)
		rootBefore := rootEpoch(t, fixture, "sales")
		ownerContactBefore := nativeContact(t, fixture.DB, "sales", testsupport4datatug.OwnerContactID).Data.MembershipGeneration
		linkage := eventGuardLinkageRevision(t, fixture)
		fault := errors.New("project lifecycle epoch write fault")
		db.failUpdateFields = map[string]error{"projectLifecycleEpoch": fault}
		_, err := eventGuardPreviewAndCommit(fixture, fixture.Service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, "event_guard_project_fault")
		if !errors.Is(err, fault) {
			t.Fatalf("project epoch fault = %v, want %v", err, fault)
		}
		if got := projectLifecycleEpoch(t, fixture); got != "" {
			t.Fatalf("failed grant persisted a project lifecycle epoch: %q", got)
		}
		if got := nativeSpace(t, fixture.DB, "sales").Data.LifecycleEpoch; got != rootBefore {
			t.Fatalf("failed grant rotated the root epoch: %q", got)
		}
		if got := nativeContact(t, fixture.DB, "sales", testsupport4datatug.OwnerContactID).Data.MembershipGeneration; got != ownerContactBefore {
			t.Fatalf("failed grant rewrote contact membership epoch: %q", got)
		}
		eventGuardAssertNoGrantState(t, fixture, ref, rootBefore, linkage)
	})

	t.Run("project epoch write initializes a legacy project incarnation", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		// Warm the legacy root enrollment first so this case isolates project
		// incarnation initialization with a valid root epoch.
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_warm_root")
		setProjectLifecycleEpoch(t, fixture, "")
		ref := grantProjectRef(fixture)
		rootBefore := rootEpoch(t, fixture, "sales")
		ownerContactBefore := nativeContact(t, fixture.DB, "sales", testsupport4datatug.OwnerContactID).Data.MembershipGeneration
		result, err := eventGuardPreviewAndCommit(fixture, fixture.Service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, "event_guard_project_epoch")
		if err != nil {
			t.Fatal(err)
		}
		epoch := projectLifecycleEpoch(t, fixture)
		if !validFixtureEpoch(epoch) {
			t.Fatalf("project lifecycle epoch = %q", epoch)
		}
		if got := nativeSpace(t, fixture.DB, "sales").Data.LifecycleEpoch; got != rootBefore {
			t.Fatalf("valid root epoch was rotated: %q", got)
		}
		if got := nativeContact(t, fixture.DB, "sales", testsupport4datatug.OwnerContactID).Data.MembershipGeneration; got != ownerContactBefore {
			t.Fatalf("valid contact epoch was rotated: %q", got)
		}
		expected := eventGuardExpectedAdmission(t, fixture, ref, "sales", testsupport4datatug.OwnerContactID, result.Generation)
		if stored, e := eventGuardReadAdmission(fixture.DB, ref, expected); e != nil || stored != expected {
			t.Fatalf("admission bound to the new project epoch = %+v, want %+v (%v)", stored, expected, e)
		}
	})
}

func eventGuardContactEvent(space, contact, userID, membershipGeneration, bindingGeneration string) contract4contactus.ContactAuthorityEvent {
	return contract4contactus.ContactAuthorityEvent{V: 1, SpaceID: space, ContactID: contact, UserID: userID, MembershipGeneration: membershipGeneration, BindingGeneration: bindingGeneration, Status: "active", Member: true, ObservedAt: time.Now().UTC()}
}

func eventGuardEventExists(db dal.DB, event contract4contactus.ContactAuthorityEvent) error {
	r, err := eventdal.NewAuthorityEventRecord(event)
	if err != nil {
		return err
	}
	return db.Get(context.Background(), r)
}

// eventGuardAssertNoGrantState proves a rejected command wrote no grant state.
func eventGuardAssertNoGrantState(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef, rootEpochBefore string, linkageBefore int64) {
	t.Helper()
	if revision, exists := grantAuthorityRevision(t, fixture.DB, ref); exists {
		t.Fatalf("rejected command persisted grant authority revision %d", revision)
	}
	if got := eventGuardLinkageRevision(t, fixture); got != linkageBefore {
		t.Fatalf("rejected command changed project linkage revision: %d", got)
	}
	if rootEpochBefore != "" {
		if got := rootEpoch(t, fixture, "sales"); got != rootEpochBefore {
			t.Fatalf("rejected command rotated the root epoch: %q", got)
		}
	}
}

func TestNativeSpaceGuardCoverageRootConfigure(t *testing.T) {
	t.Run("nil service cannot be configured", func(t *testing.T) {
		var absent *facade4datatug.SharedProjectService
		if err := absent.ConfigureRootSpaceLifecycle(eventGuardHostRootAuthority()); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("nil service configure error = %v", err)
		}
	})

	t.Run("nil and typed-nil authority are absent", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		if err := fixture.Service.ConfigureRootSpaceLifecycle(nil); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("nil authority configure error = %v", err)
		}
		var typedNil *eventGuardRootAuthority
		if err := fixture.Service.ConfigureRootSpaceLifecycle(typedNil); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("typed-nil authority configure error = %v", err)
		}
		if err := fixture.Service.ConfigureRootSpaceLifecycle(eventGuardHostRootAuthority()); err != nil {
			t.Fatalf("real native authority was refused: %v", err)
		}
	})

	t.Run("configured authority becomes the lifecycle reader", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_configure_grant")
		service := eventGuardNewBusinessService(t, fixture, nil)
		if _, err := eventGuardPreviewRoles(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}); eventGuardErrorCode(t, err) != "unavailable" {
			t.Fatalf("unconfigured service preview error = %v", err)
		}
		authority := &eventGuardRootAuthority{delegate: eventGuardHostRootAuthority()}
		if err := service.ConfigureRootSpaceLifecycle(authority); err != nil {
			t.Fatal(err)
		}
		if _, err := eventGuardPreviewRoles(fixture, service, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}); err != nil {
			t.Fatalf("configured authority did not enable lifecycle reads: %v", err)
		}
		if authority.reads < 1 {
			t.Fatal("configured authority was not consulted")
		}
	})
}
