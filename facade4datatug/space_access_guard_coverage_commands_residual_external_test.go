package facade4datatug_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func cmdGuardNativeTeamWithFault(t *testing.T) (*testsupport4datatug.ProtectedProject, testsupport4datatug.NativeBusinessSpace, *evalGuardFaultDB) {
	t.Helper()
	db := &evalGuardFaultDB{DB: sneatcoretesting.NewMemoryDB(), fault: errors.New("eval guard injected storage fault")}
	fixture := testsupport4datatug.NewProtectedProjectWithDatabase(t, db)
	testsupport4datatug.EnsureNativeContactusComposition()
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, db, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	return fixture, teams[0], db
}

func cmdGuardStateGeneration(t *testing.T, db dal.DB, ref m.TeamProjectRef, space string) int64 {
	t.Helper()
	state, ok := evalGuardReadState(t, db, ref)
	if !ok {
		t.Fatalf("no authority state for %s", space)
	}
	return state.Slots[space].Generation
}

func cmdGuardRewritePreviewActor(t *testing.T, db dal.DB, ref m.TeamProjectRef, previewID, actor string) {
	t.Helper()
	stored := new(cmdGuardPreviewRecord)
	r := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", "preview_"+previewID, stored)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatalf("read stored preview: %v", err)
	}
	stored.Actor = actor
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatalf("rewrite preview actor: %v", err)
	}
}

func TestSpaceAccessGuardCoverageCommandsResidualGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("private_snapshot_validation_and_service", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		req := m.SpaceAccessRequest{ProjectRef: grantProjectRef(fixture), GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}
		// The public preview pre-validates the request; the private reader has
		// its own defensive validation for callers that do not.
		if _, err := facade4datatug.GuardReadCommandSnapshot(fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{}); err == nil {
			t.Fatal("private snapshot accepted an invalid request")
		} else {
			cmdGuardRequireCode(t, err, "unsupported_ref")
		}
		var nilService *facade4datatug.SharedProjectService
		if _, err := facade4datatug.GuardReadCommandSnapshot(fixture.DB, nilService, testsupport4datatug.OwnerUID, req); err == nil {
			t.Fatal("private snapshot accepted a nil service")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
	})

	t.Run("unsupported_project_and_malformed_epoch", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}
		cmdGuardSetProjectAccess(t, fixture.DB, ref, m.AccessPrivate)
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, req); err == nil {
			t.Fatal("preview accepted a non-managed project")
		} else {
			cmdGuardRequireCode(t, err, "unsupported_ref")
		}
		cmdGuardSetProjectAccess(t, fixture.DB, ref, m.AccessProtected)
		setProjectLifecycleEpoch(t, fixture, "not-a-canonical-epoch")
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, req); err == nil {
			t.Fatal("preview accepted a malformed project epoch")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
	})

	t.Run("recovery_unavailable_for_derived_only_owner", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		seedGrantSpace(t, fixture, "support")
		// The member has owner only through the sales Space grant; there is no
		// direct project owner for the member.
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"owner"}, m.SpaceAccessSetRoles, "derived_owner_grant")
		ref := grantProjectRef(fixture)
		// Remove the direct owner edge so only the derived Space-owner basis is
		// left; trusted recovery is not qualified.
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) {
			if contacts := project.Related["contactus"]["contacts"]; contacts != nil {
				contacts[testsupport4datatug.OwnerContactID] = &contract4linkage.RelatedItem{}
			}
		})
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		_, err := fixture.Service.PreviewSpaceAccess(memberCtx, testsupport4datatug.MemberUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "support", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
		cmdGuardRequireCode(t, err, "recovery_unavailable")
	})

	t.Run("state_and_endpoint_read_errors", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}
		db.readArmed, db.readCollect, db.readID, db.readAfter = true, "spaceGrantCommands", "authority", 1
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, req); !errors.Is(err, db.fault) {
			t.Fatalf("state read fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		db.readArmed, db.readCollect, db.readID = true, "", "linkage"
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, req); !errors.Is(err, db.fault) {
			t.Fatalf("endpoint read fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
	})

	t.Run("reciprocal_and_reduction_conflicts", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "reciprocal_grant")
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		// Remove the reciprocal Space linkage so a non-reducing edit surfaces
		// the graph error instead of silently deriving roles.
		key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "sales"), "ext", "linkage")
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, key)
		})
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}}); err == nil {
			t.Fatal("preview survived a missing reciprocal linkage")
		}
		// A reducing command on a Space that is not associated with the project
		// is a conflict.
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "support", Intent: m.SpaceAccessClearRoles}); err == nil {
			t.Fatal("reduction of an unassociated Space unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
	})

	t.Run("grant_map_limit_for_unassociated_space", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		seedGrantSpace(t, fixture, "support")
		ref := grantProjectRef(fixture)
		cmdGuardInflateProjectSpaces(t, fixture.DB, ref, m.SpaceAccessMaxGrants)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "support", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}); err == nil {
			t.Fatal("preview accepted an over-limit unassociated grant")
		} else {
			cmdGuardRequireCode(t, err, "grant_map_limit")
		}
	})

	t.Run("readmit_requires_existing_roles_and_clones_them", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		seedGrantSpace(t, fixture, "support")
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessReadmit}); err == nil {
			t.Fatal("readmit of an unassociated Space unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"contributor", "viewer"}, m.SpaceAccessSetRoles, "readmit_seed_grant")
		preview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessReadmit})
		if err != nil {
			t.Fatal(err)
		}
		if len(preview.Roles) != 2 || preview.Roles[0] != "contributor" || preview.Roles[1] != "viewer" {
			t.Fatalf("readmit did not clone current roles: %+v", preview.Roles)
		}
	})

	t.Run("admission_row_read_and_corruption", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		grant := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admission_row_grant")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err != nil {
			t.Fatal(err)
		}
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}
		probe := m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: team.ID, GrantGeneration: grant.Generation, ContactSpaceID: team.ID, ContactID: team.MemberContactID}
		db.readArmed, db.readCollect, db.readID = true, "spaceGrantAdmissions", probe.Key()
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, req); !errors.Is(err, db.fault) {
			t.Fatalf("admission row read fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		// Corrupt only the generated index so the cohort query does not match
		// the row; the deterministic RAW point read then rejects it.
		cmdGuardCorruptAdmission(t, fixture.DB, ref, team.ID, grant.Generation, team.MemberContactID, "generation")
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, req); err == nil {
			t.Fatal("preview accepted a corrupt current admission row")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
	})

	t.Run("command_read_and_preview_actor_guards", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "command_read_seed")
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		preview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}})
		if err != nil {
			t.Fatal(err)
		}
		commandKey := m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID, "command_read_fault")
		db.readArmed, db.readCollect, db.readID = true, "spaceGrantCommands", commandKey
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "command_read_fault"); !errors.Is(err, db.fault) {
			t.Fatalf("command read fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		cmdGuardRewritePreviewActor(t, fixture.DB, ref, preview.PreviewID, testsupport4datatug.MemberUID)
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "wrong_preview_actor"); err == nil {
			t.Fatal("commit accepted a preview owned by another actor")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("grantee_apply_and_write_faults", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "apply_fault_seed")
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		preview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}})
		if err != nil {
			t.Fatal(err)
		}
		before, _ := grantAuthorityRevision(t, fixture.DB, ref)

		db.updateArm, db.updCollect = true, "projects"
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "apply_tx_fault"); !errors.Is(err, db.fault) {
			t.Fatalf("grantee apply fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if after, _ := grantAuthorityRevision(t, fixture.DB, ref); after != before {
			t.Fatalf("failed apply changed revision %d -> %d", before, after)
		}
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "apply_tx_fault"); err != nil {
			t.Fatalf("retry after apply fault failed: %v", err)
		}
		// Prepare a second unchanged preview for the admission/state write faults.
		second, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"owner"}})
		if err != nil {
			t.Fatal(err)
		}
		before, _ = grantAuthorityRevision(t, fixture.DB, ref)
		db.writeArmed, db.writeCollect = true, "spaceGrantAdmissions"
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, second.PreviewID, "admission_write_fault"); !errors.Is(err, db.fault) {
			t.Fatalf("admission write fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if after, _ := grantAuthorityRevision(t, fixture.DB, ref); after != before {
			t.Fatalf("failed admission write changed revision %d -> %d", before, after)
		}
		db.writeArmed, db.writeCollect, db.writeID = true, "spaceGrantCommands", "authority"
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, second.PreviewID, "authority_write_fault"); !errors.Is(err, db.fault) {
			t.Fatalf("authority write fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, second.PreviewID, "authority_write_fault"); err != nil {
			t.Fatalf("retry after authority write fault failed: %v", err)
		}
	})

	t.Run("contact_enrollment_epoch_and_constructor_faults", func(t *testing.T) {
		fixture, _ := evalGuardFaultFixture(t)
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		// A real contact assignment with a blank project incarnation must
		// initialize and persist the epoch in the same commit.
		setProjectLifecycleEpoch(t, fixture, "")
		if _, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "epoch_pending_contact"); err != nil {
			t.Fatalf("contact commit with blank project epoch failed: %v", err)
		}
		if projectLifecycleEpoch(t, fixture) == "" {
			t.Fatal("pending project epoch was not persisted with the contact commit")
		}
		// Constructor error from the pinned Core facade must roll back.
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "ctor_seed_grant")
		preview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}})
		if err != nil {
			t.Fatal(err)
		}
		sentinel := errors.New("guard constructor sentinel")
		err = facade4datatug.GuardRunWithProjectFacadeFault(t, sentinel, func() error {
			_, e := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "facade_ctor_fault")
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("constructor fault = %T %v, want sentinel", err, err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "facade_ctor_fault"); err != nil {
			t.Fatalf("retry after constructor fault failed: %v", err)
		}
		// Initializer failure after the blank guard must not write.
		fixture2, db2 := evalGuardFaultFixture(t)
		_ = db2
		setProjectLifecycleEpoch(t, fixture2, "")
		before := evalGuardGetProject(t, fixture2.DB, grantProjectRef(fixture2))
		initSentinel := errors.New("guard init sentinel")
		err = facade4datatug.GuardRunWithInitializeFault(t, initSentinel, func() error {
			_, e := evalGuardChangeContact(t, fixture2, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "epoch_init_fault")
			return e
		})
		if !errors.Is(err, initSentinel) {
			t.Fatalf("initializer fault = %T %v, want sentinel", err, err)
		}
		after := evalGuardGetProject(t, fixture2.DB, grantProjectRef(fixture2))
		if before.LinkageRevision != after.LinkageRevision {
			t.Fatal("failed initializer changed the project graph")
		}
		if evalGuardRecordExists(t, fixture2.DB, grantProjectRef(fixture2), "spaceGrantAudit", m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, grantProjectRef(fixture2).SpaceID, grantProjectRef(fixture2).ProjectID, "epoch_init_fault")) {
			t.Fatal("failed initializer persisted an audit receipt")
		}
		// The contact prepare error must propagate and write nothing.
		fixture3, db3 := evalGuardFaultFixture(t)
		seedGrantSpace(t, fixture3, "sales")
		changeSpaceGrant(t, fixture3, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "prepare_seed_grant")
		ref3 := grantProjectRef(fixture3)
		ownerCtx3 := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		preview3, err := fixture3.Service.PreviewSpaceAccess(ownerCtx3, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref3, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}})
		if err != nil {
			t.Fatal(err)
		}
		prepareSentinel := errors.New("guard prepare sentinel")
		err = facade4datatug.GuardRunWithContactPrepareFault(t, prepareSentinel, func() error {
			_, e := fixture3.Service.CommitSpaceAccess(ownerCtx3, testsupport4datatug.OwnerUID, ref3, preview3.PreviewID, "prepare_fault")
			return e
		})
		if !errors.Is(err, prepareSentinel) {
			t.Fatalf("contact prepare fault = %T %v, want sentinel", err, err)
		}
		_ = db3
		if _, err = fixture3.Service.CommitSpaceAccess(ownerCtx3, testsupport4datatug.OwnerUID, ref3, preview3.PreviewID, "prepare_fault"); err != nil {
			t.Fatalf("retry after contact prepare fault failed: %v", err)
		}
	})

	t.Run("read_edge_skips_and_projection_fault", func(t *testing.T) {
		fixture := evalGuardOrphanSalesFixture(t)
		ref := grantProjectRef(fixture)
		// Add one extra project Space edge to a Space the owner is not a member
		// of: the row is skipped while the independent direct Owner survives.
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) {
			if project.Related["spaceus"] == nil {
				project.Related["spaceus"] = map[string]map[string]*contract4linkage.RelatedItem{}
			}
			if project.Related["spaceus"]["spaces"] == nil {
				project.Related["spaceus"]["spaces"] = map[string]*contract4linkage.RelatedItem{}
			}
			project.Related["spaceus"]["spaces"]["ghost@ghost"] = &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}}
		})
		view, err := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.OwnerUID, ref)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.EffectiveRoles) != 1 || view.EffectiveRoles[0] != "owner" {
			t.Fatalf("independent owner basis lost %+v", view.EffectiveRoles)
		}
		if _, ok := view.Spaces["ghost"]; ok {
			t.Fatal("non-member project Space edge was projected")
		}
		// The orphan sales Space is still a member row but has no reciprocal
		// edge, so it is skipped as well.
		if _, ok := view.Spaces["sales"]; ok {
			t.Fatal("reciprocal-less Space edge was projected")
		}

		faultFixture, db := evalGuardFaultFixture(t)
		evalGuardMustChangeContact(t, faultFixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "projection_fault_seed")
		db.readArmed, db.readCollect, db.readID, db.readAfter = true, "contacts", testsupport4datatug.MemberContactID, 1
		if _, err = faultFixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.OwnerUID, grantProjectRef(faultFixture)); !errors.Is(err, db.fault) {
			t.Fatalf("projection read fault = %T %v, want injected", err, err)
		}
	})
}

func TestSpaceAccessGuardCoverageCommandsPolicy(t *testing.T) {
	t.Run("nil_wrong_actor_and_source_are_denied", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "policy_seed_grant")
		ref := grantProjectRef(fixture)
		req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}
		bridge, err := facade4datatug.GuardReadCommandSnapshot(fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, req)
		if err != nil {
			t.Fatal(err)
		}
		graph := bridge.Graph()
		other := contract4linkage.RelationshipEntityRef{SpaceID: "other"}
		base := contract4linkage.RelationshipMutationBatch{ActorUserID: testsupport4datatug.OwnerUID, Source: bridge.Ref(), Entities: []contract4linkage.RelationshipEntityMutation{{Ref: bridge.Ref(), Before: graph, Proposed: graph}, {Ref: other}}}
		if err = bridge.AuthorizeRelationshipMutation(base); err != nil {
			t.Fatal(err)
		}
		wrongActor := base
		wrongActor.ActorUserID = testsupport4datatug.MemberUID
		cmdGuardRequireCode(t, bridge.AuthorizeRelationshipMutation(wrongActor), "denied")
		wrongSource := base
		wrongSource.Source = contract4linkage.RelationshipEntityRef{SpaceID: "other"}
		cmdGuardRequireCode(t, bridge.AuthorizeRelationshipMutation(wrongSource), "denied")
		// Entity cardinality three is refused unless this is a permitted orphan.
		three := base
		three.Entities = append(three.Entities, base.Entities[0])
		cmdGuardRequireCode(t, bridge.AuthorizeRelationshipMutation(three), "denied")
		// Neither entity matches the snapshot source.
		noMatch := base
		noMatch.Entities = []contract4linkage.RelationshipEntityMutation{{Ref: other, Before: graph, Proposed: graph}, {Ref: other}}
		cmdGuardRequireCode(t, bridge.AuthorizeRelationshipMutation(noMatch), "denied")
	})

	t.Run("before_proposed_and_role_conflicts", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "policy_seed_grant2")
		ref := grantProjectRef(fixture)
		req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}
		bridge, err := facade4datatug.GuardReadCommandSnapshot(fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, req)
		if err != nil {
			t.Fatal(err)
		}
		graph := bridge.Graph()
		other := contract4linkage.RelationshipEntityRef{SpaceID: "other"}
		batch := func(before, proposed contract4linkage.WithRelatedAndIDs) contract4linkage.RelationshipMutationBatch {
			return contract4linkage.RelationshipMutationBatch{ActorUserID: testsupport4datatug.OwnerUID, Source: bridge.Ref(), Entities: []contract4linkage.RelationshipEntityMutation{{Ref: bridge.Ref(), Before: before, Proposed: proposed}, {Ref: other}}}
		}
		wrongBefore := bridge.Graph()
		wrongBefore.RelatedIDs = []string{"-" + "x"}
		cmdGuardRequireCode(t, bridge.AuthorizeRelationshipMutation(batch(wrongBefore, graph)), "conflict")

		// A proposed graph that overflows the supported envelope with nonempty
		// requested roles is an envelope error. Use an independent snapshot so
		// mutating its graph cannot pollute the shared baseline map.
		overFixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, overFixture, "sales")
		changeSpaceGrant(t, overFixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "policy_over_seed")
		overBridge, err := facade4datatug.GuardReadCommandSnapshot(overFixture.DB, overFixture.Service, testsupport4datatug.OwnerUID, req)
		if err != nil {
			t.Fatal(err)
		}
		over := overBridge.Graph()
		over.Related = contract4linkage.RelatedModules{"spaceus": {"spaces": map[string]*contract4linkage.RelatedItem{}}}
		for i := 0; i <= m.SpaceAccessMaxGrants; i++ {
			id := "over" + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26))
			over.Related["spaceus"]["spaces"][id+"@"+id] = &contract4linkage.RelatedItem{Associated: true}
		}
		overOther := contract4linkage.RelationshipEntityRef{SpaceID: "other"}
		overBatch := contract4linkage.RelationshipMutationBatch{ActorUserID: testsupport4datatug.OwnerUID, Source: overBridge.Ref(), Entities: []contract4linkage.RelationshipEntityMutation{{Ref: overBridge.Ref(), Before: overBridge.Graph(), Proposed: over}, {Ref: overOther}}}
		if err = overBridge.AuthorizeRelationshipMutation(overBatch); err == nil {
			t.Fatal("over-envelope proposed graph accepted")
		} else {
			cmdGuardRequireCode(t, err, "grant_map_limit")
		}

		// A malformed native Space edge surfaces the native graph error.
		malformed := graph
		malformed.Related = contract4linkage.RelatedModules{"spaceus": {"spaces": map[string]*contract4linkage.RelatedItem{"bad@bad": {Associated: true, SubPaths: map[string]*contract4linkage.RelatedItem{"sub": {}}}}}}
		if err = bridge.AuthorizeRelationshipMutation(batch(graph, malformed)); err == nil {
			t.Fatal("malformed native Space edge accepted")
		}

		// Missing association or different roles for set_roles is a conflict.
		empty := contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}
		cmdGuardRequireCode(t, bridge.AuthorizeRelationshipMutation(batch(graph, empty)), "conflict")
		bridge.SetRoles([]string{"contributor"})
		cmdGuardRequireCode(t, bridge.AuthorizeRelationshipMutation(batch(graph, graph)), "conflict")
		bridge.SetRoles([]string{"viewer"})

		// Unlink whose proposed graph is still associated is a conflict.
		unlinkFixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, unlinkFixture, "sales")
		changeSpaceGrant(t, unlinkFixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "policy_unlink_seed")
		unlinkRef := grantProjectRef(unlinkFixture)
		unlinkReq := m.SpaceAccessRequest{ProjectRef: unlinkRef, GranteeSpaceID: "sales", Intent: m.SpaceAccessUnlink}
		unlinkBridge, err := facade4datatug.GuardReadCommandSnapshot(unlinkFixture.DB, unlinkFixture.Service, testsupport4datatug.OwnerUID, unlinkReq)
		if err != nil {
			t.Fatal(err)
		}
		unlinkGraph := unlinkBridge.Graph()
		unlinkBatch := contract4linkage.RelationshipMutationBatch{ActorUserID: testsupport4datatug.OwnerUID, Source: unlinkBridge.Ref(), Entities: []contract4linkage.RelationshipEntityMutation{{Ref: unlinkBridge.Ref(), Before: unlinkGraph, Proposed: unlinkGraph}, {Ref: contract4linkage.RelationshipEntityRef{SpaceID: "other"}}}}
		cmdGuardRequireCode(t, unlinkBridge.AuthorizeRelationshipMutation(unlinkBatch), "conflict")
	})
}

func TestSpaceAccessGuardCoverageCommandsContactPlanConflicts(t *testing.T) {
	for _, mode := range []string{"enrollment", "contact", "root"} {
		t.Run(mode, func(t *testing.T) {
			fixture := evalGuardSuppressedSalesFixture(t)
			ref := grantProjectRef(fixture)
			before := evalGuardGetProject(t, fixture.DB, ref)
			beforeState, _ := evalGuardReadState(t, fixture.DB, ref)
			beforeRevision := beforeState.Revision
			req := evalGuardContactRequest(ref, m.SpaceAccessReadmitContact, "sales", testsupport4datatug.MemberContactID, nil)
			_, err := facade4datatug.GuardContactCommitPlanConflict(fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, req, "plan_conflict_"+mode, mode)
			cmdGuardRequireCode(t, err, "conflict")
			after := evalGuardGetProject(t, fixture.DB, ref)
			if after.LinkageRevision != before.LinkageRevision {
				t.Fatalf("plan conflict %q changed project revision %d -> %d", mode, before.LinkageRevision, after.LinkageRevision)
			}
			if afterState, _ := evalGuardReadState(t, fixture.DB, ref); afterState.Revision != beforeRevision {
				t.Fatalf("plan conflict %q changed authority revision", mode)
			}
			if evalGuardRecordExists(t, fixture.DB, ref, "spaceGrantAudit", m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID, "plan_conflict_"+mode)) {
				t.Fatal("plan conflict persisted an audit receipt")
			}
		})
	}
}

var _ = time.Now

func TestSpaceAccessGuardCoverageCommandsReplayAuditAndEnrollment(t *testing.T) {
	ctx := context.Background()

	t.Run("idempotent_command_replay_returns_stored_result", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "replay_seed")
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		preview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}})
		if err != nil {
			t.Fatal(err)
		}
		first, err := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "replay_operation")
		if err != nil {
			t.Fatal(err)
		}
		replayed, err := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "replay_operation")
		if err != nil || replayed != first {
			t.Fatalf("idempotent replay = %+v, %v; want %+v", replayed, err, first)
		}
	})

	t.Run("audit_write_fault_rolls_back", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "audit_seed")
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		preview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"owner"}})
		if err != nil {
			t.Fatal(err)
		}
		before, _ := grantAuthorityRevision(t, fixture.DB, ref)
		db.writeArmed, db.writeCollect = true, "spaceGrantAudit"
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "audit_fault"); !errors.Is(err, db.fault) {
			t.Fatalf("audit write fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if after, _ := grantAuthorityRevision(t, fixture.DB, ref); after != before {
			t.Fatalf("failed audit write changed revision %d -> %d", before, after)
		}
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "audit_fault"); err != nil {
			t.Fatalf("retry after audit fault failed: %v", err)
		}
	})

	t.Run("cohort_admission_plan_conflicts", func(t *testing.T) {
		for _, mode := range []string{"contact", "root"} {
			t.Run(mode, func(t *testing.T) {
				fixture, team := cmdGuardNativeTeam(t)
				ref := grantProjectRef(fixture)
				changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "cohort_seed_"+mode)
				req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}}
				err := facade4datatug.GuardCommandCohortAdmissionConflict(fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, req, mode)
				cmdGuardRequireCode(t, err, "conflict")
			})
		}
	})

	t.Run("contact_enrollment_apply_and_epoch_write_faults", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		ref := grantProjectRef(fixture)
		// Blank the member's membership/binding epochs so the prepared
		// enrollment must apply a native write.
		memberContact := nativeContact(t, fixture.DB, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
		memberContact.Data.MembershipGeneration = ""
		memberContact.Data.BindingGeneration = ""
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, memberContact.Record)
		})
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessSetContactRoles, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}))
		if err != nil {
			t.Fatal(err)
		}
		db.updateArm, db.updCollect = true, "contacts"
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "enrollment_apply_fault"); !errors.Is(err, db.fault) {
			t.Fatalf("enrollment apply fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "enrollment_apply_fault"); err != nil {
			t.Fatalf("retry after enrollment apply fault failed: %v", err)
		}
		// A blank project epoch with a contact assignment writes the epoch after
		// enrollment; faulting that update rolls the whole commit back.
		fixture2, db2 := evalGuardFaultFixture(t)
		ref2 := grantProjectRef(fixture2)
		setProjectLifecycleEpoch(t, fixture2, "")
		preview2, err := fixture2.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref2, m.SpaceAccessSetContactRoles, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}))
		if err != nil {
			t.Fatal(err)
		}
		db2.updateArm, db2.updCollect = true, "projects"
		if _, err = fixture2.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref2, preview2.PreviewID, "epoch_write_fault"); !errors.Is(err, db2.fault) {
			t.Fatalf("project epoch write fault = %T %v, want injected", err, err)
		}
		db2.evalGuardClear()
		if projectLifecycleEpoch(t, fixture2) != "" {
			t.Fatal("failed epoch write persisted the project epoch")
		}
		if _, err = fixture2.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref2, preview2.PreviewID, "epoch_write_fault"); err != nil {
			t.Fatalf("retry after epoch write fault failed: %v", err)
		}
	})

	t.Run("ordinary_role_edit_cannot_readmit_suppressed", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		_, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}})
		cmdGuardRequireCode(t, err, "readmission_required")
	})
}

func TestSpaceAccessGuardCoverageCommandsAndContactCapacity(t *testing.T) {
	t.Run("commands_capacity_exceeded", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		addNativeSpaceMembers(t, f.db, "sales", 4)
		_, err := f.preview(testsupport4datatug.OwnerUID, "sales", []string{"viewer"})
		cmdGuardRequireCode(t, err, "capacity_exceeded")
	})

	t.Run("contact_capacity_exceeded", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		addNativeSpaceMembers(t, f.db, "sales", 4)
		ctx := facade.NewContextWithUserID(context.Background(), testsupport4datatug.OwnerUID)
		for i := 0; i < 4; i++ {
			contactID := fmt.Sprintf("extra_contact_sales_%d", i)
			req := evalGuardContactRequest(f.ref(), m.SpaceAccessSetContactRoles, "sales", contactID, []string{"viewer"})
			preview, err := f.service.PreviewSpaceAccess(ctx, testsupport4datatug.OwnerUID, req)
			if err != nil {
				cmdGuardRequireCode(t, err, "capacity_exceeded")
				return
			}
			if _, err = f.service.CommitSpaceAccess(ctx, testsupport4datatug.OwnerUID, f.ref(), preview.PreviewID, "contact_capacity_"+contactID); err != nil {
				cmdGuardRequireCode(t, err, "capacity_exceeded")
				return
			}
		}
		t.Fatal("contact assignments never reached the Pro contact limit")
	})
}

func TestSpaceAccessGuardCoverageCommandsEnrollmentAndPolicyEdges(t *testing.T) {
	ctx := context.Background()

	t.Run("enrollment_apply_seam_fault", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "apply_seam_seed")
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		preview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}})
		if err != nil {
			t.Fatal(err)
		}
		sentinel := errors.New("enrollment apply seam")
		err = facade4datatug.GuardRunWithEnrollmentApplyFault(t, sentinel, func() error {
			_, e := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "apply_seam_fault")
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("enrollment apply seam = %T %v, want sentinel", err, err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "apply_seam_fault"); err != nil {
			t.Fatalf("retry after enrollment apply seam failed: %v", err)
		}
	})

	t.Run("incomplete_prepared_enrollment_in_commit", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "incomplete_seed")
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		preview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}})
		if err != nil {
			t.Fatal(err)
		}
		err = facade4datatug.GuardRunWithIncompletePreparedEnrollment(t, func() error {
			_, e := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "incomplete_enrollment")
			return e
		})
		cmdGuardRequireCode(t, err, "conflict")
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "incomplete_enrollment"); err != nil {
			t.Fatalf("retry after incomplete enrollment failed: %v", err)
		}
	})

	t.Run("malformed_grantee_native_edge", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "policy_edge_seed")
		ref := grantProjectRef(fixture)
		bridge, err := facade4datatug.GuardReadCommandSnapshot(fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
		if err != nil {
			t.Fatal(err)
		}
		malformed := bridge.Graph()
		malformed.Related["spaceus"]["spaces"]["sales@sales"].SubPaths = map[string]*contract4linkage.RelatedItem{"sub": {}}
		bridge.SetGraph(malformed)
		other := contract4linkage.RelationshipEntityRef{SpaceID: "other"}
		batch := contract4linkage.RelationshipMutationBatch{ActorUserID: testsupport4datatug.OwnerUID, Source: bridge.Ref(), Entities: []contract4linkage.RelationshipEntityMutation{{Ref: bridge.Ref(), Before: malformed, Proposed: malformed}, {Ref: other}}}
		cmdGuardRequireCode(t, bridge.AuthorizeRelationshipMutation(batch), "conflict")
	})
}

func TestSpaceAccessGuardCoverageCommandsContactEnrollmentApplySeam(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	ref := grantProjectRef(fixture)
	preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessSetContactRoles, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}))
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("contact enrollment apply seam")
	err = facade4datatug.GuardRunWithEnrollmentApplyFault(t, sentinel, func() error {
		_, e := fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "contact_apply_seam")
		return e
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("contact enrollment apply seam = %T %v, want sentinel", err, err)
	}
	if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "contact_apply_seam"); err != nil {
		t.Fatalf("retry after contact apply seam failed: %v", err)
	}
}
