package facade4datatug_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contract4contactus"
	"github.com/sneat-co/sneat-go-core/facade"
)

func admitGuardBlankRoot(t *testing.T, fixture *testsupport4datatug.ProtectedProject, space string) {
	t.Helper()
	root := nativeSpace(t, fixture.DB, space)
	root.Data.LifecycleEpoch = ""
	if err := fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, root.Record)
	}); err != nil {
		t.Fatal(err)
	}
}

func admitGuardAdmissionKey(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef, space, contact string) string {
	t.Helper()
	state, ok := evalGuardReadState(t, fixture.DB, ref)
	if !ok {
		t.Fatal("missing grant state")
	}
	probe := m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: space, GrantGeneration: state.Slots[space].Generation, ContactSpaceID: space, ContactID: contact}
	return probe.Key()
}

func admitGuardMutateStored(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef, key string, mutate func(*m.SpaceGrantAdmission)) {
	t.Helper()
	stored, ok := evalGuardReadAdmission(t, fixture.DB, ref, key)
	if !ok {
		t.Fatal("stored admission missing")
	}
	mutate(stored)
	stored.Seal()
	evalGuardWriteAdmission(t, fixture.DB, ref, key, stored)
}

func TestSpaceAccessGuardCoverageAdmitResidualGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("project_guards", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_project_seed")
		missingRef := ref
		missingRef.ProjectID = "missing_admit_project"
		if _, err := fixture.Service.AdmitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, missingRef, team.ID); err == nil {
			t.Fatal("admission of a missing project succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		cmdGuardSetProjectAccess(t, fixture.DB, ref, m.AccessPrivate)
		if _, err := fixture.Service.AdmitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, team.ID); err == nil {
			t.Fatal("admission of a non-managed project succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		cmdGuardSetProjectAccess(t, fixture.DB, ref, m.AccessProtected)
		setProjectLifecycleEpoch(t, fixture, "not-a-canonical-epoch")
		if _, err := fixture.Service.AdmitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, team.ID); err == nil {
			t.Fatal("admission with a malformed project epoch succeeded")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
	})

	t.Run("reciprocal_and_root_guards", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_reciprocal_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		linkageKey := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", team.ID), "ext", "linkage")
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, linkageKey)
		})
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("admission survived a missing reciprocal role edge")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("root_proof_read_failure", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_root_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		deleteNativeSpaceRoot(t, fixture, team.ID)
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("admission survived a missing root proof")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("state_read_and_funding_and_query_faults", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_fault_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		db.readArmed, db.readCollect, db.readID = true, "spaceGrantCommands", "authority"
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); !errors.Is(err, db.fault) {
			t.Fatalf("admit state read fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		db.queryArmed = true
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); !errors.Is(err, db.fault) {
			t.Fatalf("admit active query fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
	})

	t.Run("funding_denied_is_propagated", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_funding_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		admissionRecord, _ := m.NewProjectAdmissionRecord(ref.SpaceID, ref.ProjectID)
		evalGuardDeleteRecord(t, fixture.DB, admissionRecord)
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("admission without current funding succeeded")
		} else {
			cmdGuardRequireCode(t, err, "entitlement_unavailable")
		}
	})

	t.Run("role_catalog_graph_error", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_catalog_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) {
			if project.Related["contactus"] == nil {
				project.Related["contactus"] = map[string]map[string]*contract4linkage.RelatedItem{"contacts": {}}
			}
			if project.Related["contactus"]["contacts"] == nil {
				project.Related["contactus"]["contacts"] = map[string]*contract4linkage.RelatedItem{}
			}
			project.Related["contactus"]["contacts"][testsupport4datatug.MemberContactID] = &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"not-a-role": {}}}
		})
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("admission ignored an invalid project contact role graph")
		}
	})

	t.Run("event_tuple_and_slot_guards", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_event_seed")
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		event := &contract4contactus.ContactAuthorityEvent{V: 1, SpaceID: team.ID, ContactID: team.MemberContactID, UserID: testsupport4datatug.MemberUID, MembershipGeneration: fixtureEpoch("event", "membership"), BindingGeneration: fixtureEpoch("event", "binding"), Status: "active", Member: true, TransitionKind: contract4contactus.ContactAuthorityTransitionNative, ObservedAt: time.Now().UTC()}
		if _, err := facade4datatug.GuardAdmitSpaceAccessEvent(memberCtx, fixture.Service, testsupport4datatug.MemberUID, ref, team.ID, event, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID)); err == nil {
			t.Fatal("admission accepted a mismatched persisted event tuple")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
		// Revoke/zero the current slot.
		evalGuardMutateState(t, fixture.DB, ref, func(state *evalGuardGrantState) {
			slot := state.Slots[team.ID]
			slot.Generation = 0
			state.Slots[team.ID] = slot
		})
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("admission accepted a zero grant generation")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("raw_stored_row_corruptions", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_raw_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		key := admitGuardAdmissionKey(t, fixture, ref, team.ID, team.MemberContactID)
		// Unknown state with self-consistent index.
		admitGuardMutateStored(t, fixture, ref, key, func(a *m.SpaceGrantAdmission) { a.State = "mystery" })
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("admission accepted an unknown stored state")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
		// Drop the corrupt row and let a real admission re-create the row.
		row := m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", key, new(m.SpaceGrantAdmission))
		evalGuardDeleteRecord(t, fixture.DB, row)
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err != nil {
			t.Fatalf("recreate admission row: %v", err)
		}
		admitGuardMutateStored(t, fixture, ref, key, func(a *m.SpaceGrantAdmission) {
			a.ContactID = "different_contact"
		})
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("admission accepted a self-consistent row at the wrong key")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
	})

	t.Run("refusal_readmission_guards", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_refusal_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		key := admitGuardAdmissionKey(t, fixture, ref, team.ID, team.MemberContactID)
		// Same tuple, refused, with a blank root proof: readmission required.
		admitGuardBlankRoot(t, fixture, team.ID)
		admitGuardMutateStored(t, fixture, ref, key, func(a *m.SpaceGrantAdmission) {
			a.RootLifecycleEpoch = ""
			a.State = "blocked"
		})
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("legacy blank-proof refusal was admitted")
		} else {
			cmdGuardRequireCode(t, err, "readmission_required")
		}
		// Restore the root and make the refusal anchor unreliable.
		root := nativeSpace(t, fixture.DB, team.ID)
		root.Data.LifecycleEpoch = fixtureEpoch("admit", "root", team.ID)
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, root.Record)
		})
		admitGuardMutateStored(t, fixture, ref, key, func(a *m.SpaceGrantAdmission) {
			a.RootLifecycleEpoch = fixtureEpoch("admit", "different", team.ID)
			a.State = "suppressed"
			a.RefusalAnchorReliable = false
		})
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("unreliable refusal anchor was admitted")
		} else {
			cmdGuardRequireCode(t, err, "readmission_required")
		}
		// Admitted row, different tuple, nil event, blank project epoch.
		setProjectLifecycleEpoch(t, fixture, "")
		admitGuardMutateStored(t, fixture, ref, key, func(a *m.SpaceGrantAdmission) {
			a.RootLifecycleEpoch = fixtureEpoch("admit", "another", team.ID)
			a.State = "admitted"
		})
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("stale admitted tuple was silently upgraded")
		} else {
			cmdGuardRequireCode(t, err, "readmission_required")
		}
	})

	t.Run("admission_get_fault", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_get_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		key := admitGuardAdmissionKey(t, fixture, ref, team.ID, team.MemberContactID)
		db.readArmed, db.readCollect, db.readID = true, "spaceGrantAdmissions", key
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); !errors.Is(err, db.fault) {
			t.Fatalf("admission row read fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
	})

	t.Run("prepare_faults", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_prepare_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		rootSentinel := errors.New("admit root prepare sentinel")
		err := facade4datatug.GuardRunWithRootPrepareFault(t, fixture.Service, rootSentinel, func() error {
			_, e := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID)
			return e
		})
		if !errors.Is(err, rootSentinel) {
			t.Fatalf("root prepare fault = %T %v, want sentinel", err, err)
		}
		prepareSentinel := errors.New("admit contact prepare sentinel")
		err = facade4datatug.GuardRunWithContactPrepareFault(t, prepareSentinel, func() error {
			_, e := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID)
			return e
		})
		if !errors.Is(err, prepareSentinel) {
			t.Fatalf("contact prepare fault = %T %v, want sentinel", err, err)
		}
	})

	t.Run("blank_epoch_initial_admission_and_write_faults", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_epoch_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		setProjectLifecycleEpoch(t, fixture, "")
		state, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID)
		if err != nil || state != "admitted" {
			t.Fatalf("blank project epoch initial admission = %q %v", state, err)
		}
		if projectLifecycleEpoch(t, fixture) == "" {
			t.Fatal("blank project epoch was not persisted with the initial admission")
		}
	})

	t.Run("initialize_error_rollback", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_init_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		setProjectLifecycleEpoch(t, fixture, "")
		before, _ := grantAuthorityRevision(t, fixture.DB, ref)
		sentinel := errors.New("admit init sentinel")
		err := facade4datatug.GuardRunWithInitializeFault(t, sentinel, func() error {
			_, e := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID)
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("admit init fault = %T %v, want sentinel", err, err)
		}
		db.evalGuardClear()
		if after, _ := grantAuthorityRevision(t, fixture.DB, ref); after != before {
			t.Fatalf("failed init changed revision %d -> %d", before, after)
		}
	})

	t.Run("write_faults_rollback", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_write_fault_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		before, _ := grantAuthorityRevision(t, fixture.DB, ref)
		db.writeArmed, db.writeCollect = true, "spaceGrantAdmissions"
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); !errors.Is(err, db.fault) {
			t.Fatalf("admission write fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if after, _ := grantAuthorityRevision(t, fixture.DB, ref); after != before {
			t.Fatalf("failed admission write changed revision %d -> %d", before, after)
		}
		db.writeArmed, db.writeCollect, db.writeID = true, "spaceGrantCommands", "authority"
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); !errors.Is(err, db.fault) {
			t.Fatalf("authority write fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if after, _ := grantAuthorityRevision(t, fixture.DB, ref); after != before {
			t.Fatalf("failed authority write changed revision %d -> %d", before, after)
		}
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err != nil {
			t.Fatalf("retry after admission write faults failed: %v", err)
		}
	})
}

func TestSpaceAccessGuardCoverageAdmitRootReadAndEnrollmentFaults(t *testing.T) {
	ctx := context.Background()

	t.Run("root_proof_read_port_failure", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_root_read_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		sentinel := errors.New("admit root read sentinel")
		err := facade4datatug.GuardRunWithRootReadFault(t, fixture.Service, sentinel, func() error {
			_, e := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID)
			return e
		})
		cmdGuardRequireCode(t, err, "denied")
	})

	t.Run("enrollment_apply_fault_rolls_back", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_enroll_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		admitGuardBlankRoot(t, fixture, team.ID)
		memberContact := nativeContact(t, fixture.DB, team.ID, team.MemberContactID)
		memberContact.Data.MembershipGeneration = ""
		memberContact.Data.BindingGeneration = ""
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, memberContact.Record)
		})
		before, _ := grantAuthorityRevision(t, fixture.DB, ref)
		db.updateArm, db.updCollect = true, "contacts"
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); !errors.Is(err, db.fault) {
			t.Fatalf("admit enrollment apply fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if after, _ := grantAuthorityRevision(t, fixture.DB, ref); after != before {
			t.Fatalf("failed enrollment apply changed revision %d -> %d", before, after)
		}
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err != nil {
			t.Fatalf("retry after enrollment apply fault failed: %v", err)
		}
	})

	t.Run("project_epoch_write_fault_rolls_back", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "admit_epoch_fault_seed")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, cmdGuardStateGeneration(t, fixture.DB, ref, team.ID), team.MemberContactID)
		setProjectLifecycleEpoch(t, fixture, "")
		before, _ := grantAuthorityRevision(t, fixture.DB, ref)
		db.updateArm, db.updCollect = true, "projects"
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); !errors.Is(err, db.fault) {
			t.Fatalf("admit project epoch write fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if projectLifecycleEpoch(t, fixture) != "" {
			t.Fatal("failed admit persisted the project epoch")
		}
		if after, _ := grantAuthorityRevision(t, fixture.DB, ref); after != before {
			t.Fatalf("failed epoch write changed revision %d -> %d", before, after)
		}
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err != nil {
			t.Fatalf("retry after epoch write fault failed: %v", err)
		}
	})
}
