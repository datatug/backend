package facade4datatug_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

func contactGuardMutateContactGraph(t *testing.T, fixture *testsupport4datatug.ProtectedProject, space, contact string, mutate func(*contract4linkage.WithRelatedAndIDs)) {
	t.Helper()
	r, graph := m.NewProjectContactLinkageRecord(evalGuardContactRef(space, contact))
	if err := fixture.DB.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	mutate(graph)
	evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, r.Key(), []update.Update{update.ByFieldName("related", graph.Related), update.ByFieldName("relatedIDs", graph.RelatedIDs)})
	})
}

func contactGuardSuppressGeneration(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef, space, contact string) (string, int64) {
	t.Helper()
	state, ok := evalGuardReadState(t, fixture.DB, ref)
	if !ok {
		t.Fatal("missing grant state")
	}
	generation := state.Slots[space].Generation
	return evalGuardAdmissionKey(ref, space, space, contact, generation), generation
}

func TestSpaceAccessGuardCoverageContactResidualGuards(t *testing.T) {
	t.Run("direct_snapshot_project_role_error", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		ref := grantProjectRef(fixture)
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) {
			if project.Related["contactus"] == nil {
				project.Related["contactus"] = map[string]map[string]*contract4linkage.RelatedItem{"contacts": {}}
			}
			project.Related["contactus"]["contacts"][testsupport4datatug.OwnerContactID] = &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"not-a-role": {}}}
		})
		req := evalGuardContactRequest(ref, m.SpaceAccessSetContactRoles, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"})
		err := facade4datatug.GuardReadContactSnapshotDirect(fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, req)
		if err == nil {
			t.Fatal("contact snapshot accepted an invalid project role")
		}
	})

	t.Run("reciprocal_contact_graph_mismatch", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "contact_mismatch_seed")
		contactGuardMutateContactGraph(t, fixture, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, func(graph *contract4linkage.WithRelatedAndIDs) {
			edge := graph.Related["datatug"]["projects"][fixture.ProjectID]
			edge.RolesToItem = contract4linkage.RelationshipRoles{"contributor": {}}
		})
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "contact_mismatch_edit")
		cmdGuardRequireCode(t, err, "conflict")
	})

	t.Run("state_query_and_root_read_faults", func(t *testing.T) {
		fixture, db := evalGuardSuppressedSalesFaultFixture(t)
		ref := grantProjectRef(fixture)
		ownerCtx := evalGuardOwnerContext()
		req := evalGuardContactRequest(ref, m.SpaceAccessReadmitContact, "sales", testsupport4datatug.MemberContactID, nil)
		db.readArmed, db.readCollect, db.readID, db.readAfter = true, "spaceGrantCommands", "authority", 1
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, req); !errors.Is(err, db.fault) {
			t.Fatalf("contact state read fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		db.queryArmed = true
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, req); !errors.Is(err, db.fault) {
			t.Fatalf("contact active query fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		rootSentinel := errors.New("contact root read sentinel")
		err := facade4datatug.GuardRunWithRootReadFault(t, fixture.Service, rootSentinel, func() error {
			_, e := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, req)
			return e
		})
		if !errors.Is(err, rootSentinel) {
			t.Fatalf("readmit root read fault = %T %v, want sentinel", err, err)
		}
		db.evalGuardClear()
	})

	t.Run("readmit_actor_not_target_member", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "contact_actor_member_seed")
		ref := grantProjectRef(fixture)
		// Remove the owner from the target Space membership while keeping the
		// owner's direct project authority.
		sales := nativeSpace(t, fixture.DB, "sales")
		sales.Data.UserIDs = []string{testsupport4datatug.MemberUID}
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, sales.Record)
		})
		contact := nativeContact(t, fixture.DB, "sales", testsupport4datatug.OwnerContactID)
		evalGuardDeleteRecord(t, fixture.DB, contact.Record)
		_, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessReadmitContact, "sales", testsupport4datatug.MemberContactID, nil))
		cmdGuardRequireCode(t, err, "denied")
	})

	t.Run("directed_apply_faults", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "contact_apply_seed")
		cases := []struct {
			name  string
			match func(coretypes.SpaceID, contract4linkage.RelationshipItemRolesCommand) bool
		}{
			{name: "remove_forward", match: func(_ coretypes.SpaceID, c contract4linkage.RelationshipItemRolesCommand) bool {
				return c.Remove != nil && c.ItemRef.Collection == "contacts"
			}},
			{name: "remove_backward", match: func(_ coretypes.SpaceID, c contract4linkage.RelationshipItemRolesCommand) bool {
				return c.Remove != nil && c.ItemRef.Collection == "projects"
			}},
			{name: "add_forward", match: func(_ coretypes.SpaceID, c contract4linkage.RelationshipItemRolesCommand) bool {
				return c.Add != nil && c.ItemRef.Collection == "contacts"
			}},
			{name: "add_backward", match: func(_ coretypes.SpaceID, c contract4linkage.RelationshipItemRolesCommand) bool {
				return c.Add != nil && c.ItemRef.Collection == "projects"
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sentinel := errors.New("contact apply sentinel")
				err := facade4datatug.GuardRunWithApplyDirectedFault(t, func(spaceID coretypes.SpaceID, c contract4linkage.RelationshipItemRolesCommand) bool {
					return tc.match(spaceID, c)
				}, sentinel, func() error {
					_, e := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"contributor"}, "contact_apply_"+tc.name)
					return e
				})
				if !errors.Is(err, sentinel) {
					t.Fatalf("apply fault %s = %T %v, want sentinel", tc.name, err, err)
				}
			})
		}
	})

	t.Run("proposed_role_graph_error_after_apply", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "contact_proposed_seed")
		err := facade4datatug.GuardRunWithApplyDirectedHook(t, func(real facade4datatug.GuardApplyDirectedFunc, v *contract4linkage.WithRelatedAndIDs, now time.Time, userID string, spaceID coretypes.SpaceID, c contract4linkage.RelationshipItemRolesCommand) ([]update.Update, error) {
			updates, e := real(v, now, userID, spaceID, c)
			if e == nil && c.Add != nil && c.ItemRef.Collection == "contacts" {
				for _, item := range v.Related["contactus"]["contacts"] {
					if item != nil && len(item.RolesOfItem) > 0 {
						item.RolesOfItem["not-a-role"] = &contract4linkage.RelationshipRole{}
					}
				}
			}
			return updates, e
		}, func() error {
			_, e := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"contributor"}, "contact_proposed_error")
			return e
		})
		if err == nil {
			t.Fatal("contact snapshot accepted an invalid proposed role graph")
		}
	})

	t.Run("direct_owner_contact_read_fault", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "contact_owner_read_seed")
		db.readArmed, db.readCollect, db.readID, db.readAfter = true, "contacts", testsupport4datatug.MemberContactID, 1
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"contributor"}, "contact_owner_read_fault")
		if !errors.Is(err, db.fault) {
			t.Fatalf("direct owner contact read fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
	})

	t.Run("funding_denied", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		ref := grantProjectRef(fixture)
		admissionRecord, _ := m.NewProjectAdmissionRecord(ref.SpaceID, ref.ProjectID)
		evalGuardDeleteRecord(t, fixture.DB, admissionRecord)
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "contact_funding_denied")
		cmdGuardRequireCode(t, err, "entitlement_unavailable")
	})

	t.Run("suppression_anchor_scan_skips", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		// Revoked grant slots are skipped by the anchor scan.
		evalGuardMutateState(t, fixture.DB, ref, func(state *evalGuardGrantState) {
			slot := state.Slots["sales"]
			slot.Revoked = true
			state.Slots["sales"] = slot
		})
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessUnlinkContact, "sales", testsupport4datatug.MemberContactID, nil))
		if err != nil {
			t.Fatalf("revoked-slot suppression preview: %v", err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "contact_skip_revoked"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("suppression_row_key_mismatch", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		key, _ := contactGuardSuppressGeneration(t, fixture, ref, "sales", testsupport4datatug.MemberContactID)
		stored, ok := evalGuardReadAdmission(t, fixture.DB, ref, key)
		if !ok {
			t.Fatal("suppressed row missing")
		}
		stored.ContactID = "other_contact"
		stored.Seal()
		evalGuardWriteAdmission(t, fixture.DB, ref, key, stored)
		_, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessUnlinkContact, "sales", testsupport4datatug.MemberContactID, nil))
		cmdGuardRequireCode(t, err, "conflict")
	})

	t.Run("anchor_without_row_or_proof_skips", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		key, _ := contactGuardSuppressGeneration(t, fixture, ref, "sales", testsupport4datatug.MemberContactID)
		evalGuardDeleteRecord(t, fixture.DB, m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", key, new(m.SpaceGrantAdmission)))
		contact := nativeContact(t, fixture.DB, "sales", testsupport4datatug.MemberContactID)
		evalGuardDeleteRecord(t, fixture.DB, contact.Record)
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessUnlinkContact, "sales", testsupport4datatug.MemberContactID, nil))
		if err != nil {
			t.Fatalf("missing proof suppression preview: %v", err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "contact_skip_no_proof"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("current_principal_get_multi_fault", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"owner"}, "contact_principal_seed")
		db.readArmed, db.readCollect, db.readID = true, "users", testsupport4datatug.MemberUID
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.OwnerContactID, []string{"viewer"}, "contact_principal_fault")
		db.evalGuardClear()
		cmdGuardRequireCode(t, err, "recovery_unavailable")
	})

	t.Run("contact_and_suppression_write_faults", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		ref := grantProjectRef(fixture)
		addNativeSpaceMembers(t, fixture.DB, testsupport4datatug.SpaceID, 1)
		newContact := fmt.Sprintf("extra_contact_%s_0", testsupport4datatug.SpaceID)
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessSetContactRoles, testsupport4datatug.SpaceID, newContact, []string{"viewer"}))
		if err != nil {
			t.Fatal(err)
		}
		db.writeArmed, db.writeCollect = true, "contacts"
		db.updateArm, db.updCollect = true, "contacts"
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "contact_graph_write_fault"); !errors.Is(err, db.fault) {
			t.Fatalf("contact graph write fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "contact_graph_write_fault"); err != nil {
			t.Fatalf("contact graph retry failed: %v", err)
		}
	})

	t.Run("suppression_and_readmit_write_faults", func(t *testing.T) {
		fixture, db := evalGuardSuppressedSalesFaultFixture(t)
		ref := grantProjectRef(fixture)
		key, _ := contactGuardSuppressGeneration(t, fixture, ref, "sales", testsupport4datatug.MemberContactID)
		unlinkPreview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessUnlinkContact, "sales", testsupport4datatug.MemberContactID, nil))
		if err != nil {
			t.Fatal(err)
		}
		db.writeArmed, db.writeCollect, db.writeID = true, "spaceGrantAdmissions", key
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, unlinkPreview.PreviewID, "suppression_write_fault"); !errors.Is(err, db.fault) {
			t.Fatalf("suppression write fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, unlinkPreview.PreviewID, "suppression_write_fault"); err != nil {
			t.Fatalf("suppression retry failed: %v", err)
		}
		readmitPreview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessReadmitContact, "sales", testsupport4datatug.MemberContactID, nil))
		if err != nil {
			t.Fatal(err)
		}
		db.writeArmed, db.writeCollect, db.writeID = true, "spaceGrantAdmissions", key
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, readmitPreview.PreviewID, "readmit_write_fault"); !errors.Is(err, db.fault) {
			t.Fatalf("readmit write fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, readmitPreview.PreviewID, "readmit_write_fault"); err != nil {
			t.Fatalf("readmit retry failed: %v", err)
		}
	})

}

func TestSpaceAccessGuardCoverageContactResidualGraphAndEnvelope(t *testing.T) {
	t.Run("direct_graph_mismatch", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "contact_direct_mismatch_seed")
		ref := grantProjectRef(fixture)
		contactGuardMutateContactGraph(t, fixture, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, func(graph *contract4linkage.WithRelatedAndIDs) {
			graph.Related["datatug"]["projects"][fixture.ProjectID].RolesToItem = contract4linkage.RelationshipRoles{"contributor": {}}
		})
		req := evalGuardContactRequest(ref, m.SpaceAccessSetContactRoles, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"contributor"})
		err := facade4datatug.GuardReadContactSnapshotDirect(fixture.DB, fixture.Service, testsupport4datatug.OwnerUID, req)
		cmdGuardRequireCode(t, err, "conflict")
	})

	t.Run("proposed_graph_over_envelope", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		ref := grantProjectRef(fixture)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "contact_envelope_seed")
		cmdGuardInflateProjectSpaces(t, fixture.DB, ref, m.SpaceAccessMaxGrants+1)
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"contributor"}, "contact_envelope_edit")
		cmdGuardRequireCode(t, err, "grant_map_limit")
	})
}
