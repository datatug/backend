package facade4datatug_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

func seedGrantSpace(t *testing.T, fixture *testsupport4datatug.ProtectedProject, id string) {
	t.Helper()
	ctx := context.Background()
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(id))
	space.Data.Type = "company"
	space.Data.Title = "Business team"
	space.Data.Status = dbmodels.StatusActive
	space.Data.UserIDs = []string{testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID}
	space.Data.CreatedAt, space.Data.UpdatedAt = time.Now().UTC(), time.Now().UTC()
	space.Data.CreatedBy, space.Data.UpdatedBy, space.Data.Version = testsupport4datatug.OwnerUID, testsupport4datatug.OwnerUID, 1
	err := fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		records := []record.Record{space.Record}
		for _, identity := range []struct{ user, contact string }{{testsupport4datatug.OwnerUID, testsupport4datatug.OwnerContactID}, {testsupport4datatug.MemberUID, testsupport4datatug.MemberContactID}} {
			user := dbo4userus.NewUserEntry(identity.user)
			if err := tx.Get(ctx, user.Record); err != nil {
				return err
			}
			source := dal4contactus.NewContactEntry(testsupport4datatug.SpaceID, identity.contact)
			if err := tx.Get(ctx, source.Record); err != nil {
				return err
			}
			contact := dal4contactus.NewContactEntry(space.ID, identity.contact)
			*contact.Data = *source.Data
			contact.Data.Roles = []string{"member"}
			contact.Data.MembershipGeneration = id + "_member_1"
			contact.Data.BindingGeneration = id + "_binding_1"
			contact.Data.Related = nil
			contact.Data.RelatedIDs = []string{"-"}
			user.Data.SetSpaceBrief(space.ID, &dbo4userus.UserSpaceBrief{SpaceBrief: space.Data.SpaceBrief, UserContactID: identity.contact, Roles: []string{"member"}})
			records = append(records, user.Record, contact.Record)
		}
		return tx.SetMulti(ctx, records)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNativeSpaceGrantRevocationSurvivesTargetMembershipLossAndGrowth(t *testing.T) {
	for _, mode := range []string{"owner_left", "oversized", "archived", "missing_root", "missing_graph", "missing_both"} {
		t.Run(mode, func(t *testing.T) {
			fixture := testsupport4datatug.NewProtectedProject(t)
			seedGrantSpace(t, fixture, "sales")
			ctx := context.Background()
			ref := grantProjectRef(fixture)
			changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "initial_grant")
			space := dbo4spaceus.NewSpaceEntry("sales")
			if err := fixture.DB.Get(ctx, space.Record); err != nil {
				t.Fatal(err)
			}
			err := fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				switch mode {
				case "owner_left":
					space.Data.UserIDs = []string{testsupport4datatug.MemberUID}
					return tx.Set(ctx, space.Record)
				case "oversized":
					for i := 0; i < 30; i++ {
						space.Data.UserIDs = append(space.Data.UserIDs, fmt.Sprint("extra_", i))
					}
					return tx.Set(ctx, space.Record)
				case "archived":
					space.Data.Status = dbmodels.StatusArchived
					return tx.Set(ctx, space.Record)
				case "missing_root":
					return tx.Delete(ctx, space.Record.Key())
				case "missing_graph":
					return tx.Delete(ctx, record.NewKeyWithParentAndID(space.Record.Key(), "ext", "linkage"))
				case "missing_both":
					return tx.DeleteMulti(ctx, []*record.Key{space.Record.Key(), record.NewKeyWithParentAndID(space.Record.Key(), "ext", "linkage")})
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", nil, m.SpaceAccessClearRoles, "clear_existing")
			if _, err = fixture.Service.ReadSharedProjectSummary(ctx, testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err == nil {
				t.Fatal("reduction left inherited content alive")
			}
			changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", nil, m.SpaceAccessUnlink, "unlink_existing")
			if mode == "missing_root" || mode == "missing_both" {
				if err = fixture.DB.Get(ctx, dbo4spaceus.NewSpaceEntry("sales").Record); !record.IsNotFound(err) {
					t.Fatalf("deleted Space recreated: %v", err)
				}
			}
		})
	}
}

func TestNativeSpaceGrantOrphanRecreationInvalidatesPreview(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	ctx := context.Background()
	ref := grantProjectRef(fixture)
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "initial_grant")
	key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "sales"), "ext", "linkage")
	data := map[string]any{}
	old := record.NewRecordWithData(key, &data)
	if err := fixture.DB.Get(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, key) }); err != nil {
		t.Fatal(err)
	}
	owner := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
	preview, err := fixture.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessClearRoles})
	if err != nil {
		t.Fatal(err)
	}
	if err = fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, old) }); err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "stale_orphan_clear"); err == nil {
		t.Fatal("recreated reciprocal authority did not invalidate preview")
	}
}

func TestNativeSpaceGrantDispatchReauthorizesUnfencedLegacyOperations(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	ctx := context.Background()
	op := m.SpaceAccessOperation{ActorID: testsupport4datatug.OwnerUID, ProjectRef: grantProjectRef(fixture), SourceID: "native_source", OperationID: "one_operation", RequestDigest: strings.Repeat("a", 64)}
	ticket, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
	if err != nil || ticket.Fenced {
		t.Fatalf("legacy issue %+v %v", ticket, err)
	}
	altered := op
	altered.ActorID = testsupport4datatug.MemberUID
	if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, altered, ticket); err == nil {
		t.Fatal("legacy final fence accepted another unassigned actor")
	}
	contact := dal4contactus.NewContactEntry(testsupport4datatug.SpaceID, testsupport4datatug.OwnerContactID)
	if err = fixture.DB.Get(ctx, contact.Record); err != nil {
		t.Fatal(err)
	}
	contact.Data.Status = dbmodels.StatusArchived
	if err = fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, contact.Record) }); err != nil {
		t.Fatal(err)
	}
	dispatched := false
	if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket); err == nil {
		dispatched = true
	}
	if dispatched {
		t.Fatal("revocation after issue still dispatched legacy unfenced operation")
	}
}

func TestNativeSpaceGrantExplicitContactSuppressionAndReadmission(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	ctx := context.Background()
	ref := grantProjectRef(fixture)
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "grant_sales")
	owner := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
	member := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
	for _, intent := range []m.SpaceAccessIntent{m.SpaceAccessUnlinkContact, m.SpaceAccessReadmitContact} {
		req := m.SpaceAccessRequest{ProjectRef: ref, Intent: intent, ContactRef: &m.SpaceAccessContactRef{SpaceID: "sales", ContactID: testsupport4datatug.MemberContactID}}
		preview, err := fixture.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, req)
		if err != nil {
			t.Fatal(intent, "preview", err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, string(intent)); err != nil {
			t.Fatal(intent, "commit", err)
		}
		_, err = fixture.Service.ReadSharedProjectSummary(ctx, testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID)
		if intent == m.SpaceAccessUnlinkContact {
			if err == nil {
				t.Fatal("explicit contact unlink left inherited access alive")
			}
			view, e := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.OwnerUID, ref)
			if e != nil {
				t.Fatal(e)
			}
			found := false
			for _, row := range view.Contacts {
				if row.ContactRef.SpaceID == "sales" && row.ContactRef.ContactID == testsupport4datatug.MemberContactID {
					found = true
					if len(row.Roles) != 0 || row.State != "readmission_required" || len(row.EffectiveRoles) != 0 {
						t.Fatalf("suppressed projection %+v", row)
					}
				}
			}
			if !found {
				t.Fatal("visible suppressed contact has no safe readmit selector")
			}
			state, e := fixture.Service.AdmitSpaceAccess(member, testsupport4datatug.MemberUID, ref, "sales")
			if e != nil || state != "suppressed" {
				t.Fatalf("same-generation suppression lost %q %v", state, e)
			}
			if _, e = fixture.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}}); e == nil {
				t.Fatal("ordinary role edit silently readmitted a suppressed member")
			}
		} else if err != nil {
			t.Fatal("owner-confirmed readmission failed", err)
		}
	}
}

func TestNativeSpaceGrantMultipleOwnersCanRemoveOriginalOwner(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	ctx := context.Background()
	ref := grantProjectRef(fixture)
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"owner"}, m.SpaceAccessSetRoles, "grant_owner")
	owner := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
	edit := func(contact string, roles []string, op string) error {
		req := m.SpaceAccessRequest{ProjectRef: ref, Intent: m.SpaceAccessSetContactRoles, Roles: roles, ContactRef: &m.SpaceAccessContactRef{SpaceID: ref.SpaceID, ContactID: contact}}
		preview, err := fixture.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, req)
		if err != nil {
			return err
		}
		_, err = fixture.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, op)
		return err
	}
	if err := edit(testsupport4datatug.MemberContactID, []string{"owner"}, "add_second_owner"); err != nil {
		t.Fatal(err)
	}
	if err := edit(testsupport4datatug.OwnerContactID, []string{"viewer"}, "remove_original_owner"); err != nil {
		t.Fatal("original permission owner remained pinned", err)
	}
	view, err := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.OwnerUID, ref)
	if err != nil || !view.CanManage {
		t.Fatalf("inherited Owner lost normal authority %+v %v", view, err)
	}
	if err = edit(testsupport4datatug.MemberContactID, []string{"viewer"}, "remove_last_direct"); err == nil {
		t.Fatal("unqualified Space-only Owner recovery mode activated")
	}
}
func grantProjectRef(fixture *testsupport4datatug.ProtectedProject) m.TeamProjectRef {
	return m.TeamProjectRef{StoreID: "firestore", SpaceID: testsupport4datatug.SpaceID, ProjectID: fixture.ProjectID}
}
func changeSpaceGrant(t *testing.T, fixture *testsupport4datatug.ProtectedProject, actor, space string, roles []string, intent m.SpaceAccessIntent, operation string) m.SpaceAccessCommit {
	t.Helper()
	ctx := facade.NewContextWithUserID(context.Background(), actor)
	ref := grantProjectRef(fixture)
	preview, err := fixture.Service.PreviewSpaceAccess(ctx, actor, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: space, Intent: intent, Roles: roles})
	if err != nil {
		t.Fatal("preview", err)
	}
	result, err := fixture.Service.CommitSpaceAccess(ctx, actor, ref, preview.PreviewID, operation)
	if err != nil {
		t.Fatal("commit", err)
	}
	return result
}

func TestNativeSpaceGrantRolesUnionRevocationAndEmptyAssociation(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	seedGrantSpace(t, fixture, "support")
	ctx := context.Background()
	ref := grantProjectRef(fixture)
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer", "viewer"}, m.SpaceAccessSetRoles, "sales_viewer")
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "support", []string{"contributor", "viewer"}, m.SpaceAccessSetRoles, "support_contributor")
	view, err := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.MemberUID, ref)
	if err != nil || len(view.EffectiveRoles) != 2 || view.CanManage {
		t.Fatalf("derived union %+v %v", view, err)
	}
	if _, err = fixture.Service.ReadSharedProjectSummary(ctx, testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err != nil {
		t.Fatal("normal content gate did not recognize native admission", err)
	}
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "support", nil, m.SpaceAccessClearRoles, "support_clear")
	view, err = fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.MemberUID, ref)
	if err != nil || len(view.EffectiveRoles) != 1 || view.EffectiveRoles[0] != "viewer" || len(view.Spaces["support"].Roles) != 0 {
		t.Fatalf("clear must preserve association and other basis %+v %v", view, err)
	}
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", nil, m.SpaceAccessClearRoles, "sales_clear")
	if _, err = fixture.Service.ReadSharedProjectSummary(ctx, testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err == nil {
		t.Fatal("empty role association granted content")
	}
}

func TestNativeSpaceGrantMembershipEpochRevocationAndReplay(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	ctx := context.Background()
	ref := grantProjectRef(fixture)
	owner := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
	req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"owner", "contributor", "viewer"}}
	preview, err := fixture.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, req)
	if err != nil {
		t.Fatal(err)
	}
	first, err := fixture.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "confirmed_grant")
	if err != nil {
		t.Fatal(err)
	}
	second, err := fixture.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "confirmed_grant")
	if err != nil || first != second {
		t.Fatalf("idempotent replay %+v %+v %v", first, second, err)
	}
	view, err := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.MemberUID, ref)
	if err != nil || !view.CanManage {
		t.Fatalf("derived Owner cannot manage %+v %v", view, err)
	}
	changeSpaceGrant(t, fixture, testsupport4datatug.MemberUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "inherited_owner_edit")
	contact := dal4contactus.NewContactEntry("sales", testsupport4datatug.MemberContactID)
	if err = fixture.DB.Get(ctx, contact.Record); err != nil {
		t.Fatal(err)
	}
	contact.Data.MembershipGeneration = "left_and_rejoined"
	if err = fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, contact.Record) }); err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Service.ReadSharedProjectSummary(ctx, testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err == nil {
		t.Fatal("stale admission survived membership epoch change")
	}
}

func TestNativeSpacePersonalDirectoryDirectContactsRemainVisible(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	fixture.LinkMemberAsViewer(t)
	ctx := context.Background()
	space := dbo4spaceus.NewSpaceEntry(testsupport4datatug.SpaceID)
	if err := fixture.DB.Get(ctx, space.Record); err != nil {
		t.Fatal(err)
	}
	space.Data.Type = "personal"
	if err := fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, space.Record) }); err != nil {
		t.Fatal(err)
	}
	view, err := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.OwnerUID, grantProjectRef(fixture))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range view.Contacts {
		if row.ContactRef.ContactID == testsupport4datatug.MemberContactID {
			found = true
			if len(row.Roles) != 1 || row.Roles[0] != "viewer" {
				t.Fatalf("direct roles %+v", row)
			}
		}
	}
	if !found {
		t.Fatal("personal owning-Space directory vanished behind business grant eligibility")
	}
}

func TestNativeSpaceRepeatedEpochsReplaceCurrentAdmissionAndClearIgnoresHistory(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	ctx := context.Background()
	ref := grantProjectRef(fixture)
	initial := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "initial_epoch_grant")
	contact := dal4contactus.NewContactEntry("sales", testsupport4datatug.MemberContactID)
	if err := fixture.DB.Get(ctx, contact.Record); err != nil {
		t.Fatal(err)
	}
	member := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
	var previousIdentity string
	for i := 0; i < 405; i++ {
		contact.Data.MembershipGeneration = fmt.Sprintf("epoch_%d", i)
		if err := fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, contact.Record) }); err != nil {
			t.Fatal(err)
		}
		state, err := fixture.Service.AdmitSpaceAccess(member, testsupport4datatug.MemberUID, ref, "sales")
		if err != nil || state != "admitted" {
			t.Fatalf("epoch %d state %s %v", i, state, err)
		}
		expected := m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: "sales", GrantGeneration: initial.Generation, MembershipGeneration: contact.Data.MembershipGeneration, BindingGeneration: contact.Data.BindingGeneration, ContactSpaceID: "sales", ContactID: contact.ID, State: "admitted"}
		key := expected.Key()
		stored := new(m.SpaceGrantAdmission)
		if err = fixture.DB.Get(ctx, m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", key, stored)); err != nil {
			t.Fatal(err)
		}
		if *stored != expected || stored.AdmissionIdentity == previousIdentity {
			t.Fatalf("current epoch tuple not replaced %+v", stored)
		}
		previousIdentity = stored.AdmissionIdentity
	}
	// Retained historical generations exceed the supported current envelope;
	// they must neither consume current slots nor prevent privilege reduction.
	if err := fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < 405; i++ {
			a := &m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: "sales", GrantGeneration: int64(1000 + i), MembershipGeneration: "history", BindingGeneration: "history", ContactSpaceID: "sales", ContactID: fmt.Sprintf("historical_%d", i), State: "admitted"}
			if err := tx.Set(ctx, m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", a.Key(), a)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"contributor"}, m.SpaceAccessSetRoles, "after_epoch_history")
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", nil, m.SpaceAccessClearRoles, "clear_despite_history")
	if _, err := fixture.Service.ReadSharedProjectSummary(ctx, testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err == nil {
		t.Fatal("historical admitted payload restored revoked grant")
	}
}
