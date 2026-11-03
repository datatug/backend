package facade4datatug_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type linkGuardAudit struct {
	AdmissionTuples      []m.SpaceGrantAdmission `firestore:"admissionTuples,omitempty"`
	AdmissionIdentities  []string                `firestore:"admissionIdentities,omitempty"`
	Actor, Intent        string
	SpaceID, Policy      string
	Reason               string
	Before, After        []string
	Revision, Generation int64
	RootLifecycleEpoch   string
	At                   time.Time
}

type linkGuardState struct {
	Policy   string                        `firestore:"policy"`
	Revision int64                         `firestore:"revision"`
	Slots    map[string]linkGuardGrantSlot `firestore:"slots"`
}
type linkGuardGrantSlot struct {
	Generation int64 `firestore:"generation"`
	Revoked    bool  `firestore:"revoked"`
}

func linkGuardReadState(t *testing.T, db dal.DB, ref m.TeamProjectRef) linkGuardState {
	t.Helper()
	state := linkGuardState{}
	r := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", "authority", &state)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return state
}

func linkGuardReadAudit(t *testing.T, db dal.DB, ref m.TeamProjectRef, operation string) linkGuardAudit {
	t.Helper()
	audit := linkGuardAudit{}
	key := m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID, operation)
	r := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantAudit", key, &audit)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return audit
}

func linkGuardNativeSetup(t *testing.T) (*testsupport4datatug.ProtectedProject, testsupport4datatug.NativeBusinessSpace, testsupport4datatug.NativeBusinessSpace, m.TeamProjectRef) {
	t.Helper()
	testsupport4datatug.EnsureNativeContactusComposition()
	fixture := testsupport4datatug.NewProtectedProject(t)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, fixture.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	if len(teams) < 2 {
		t.Fatalf("native fixture returned %d teams, want 2", len(teams))
	}
	return fixture, teams[0], teams[1], grantProjectRef(fixture)
}

func linkGuardAdmissions(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef, team testsupport4datatug.NativeBusinessSpace, generation int64) []m.SpaceGrantAdmission {
	t.Helper()
	out := []m.SpaceGrantAdmission{}
	for _, contact := range []string{team.OwnerContactID, team.MemberContactID} {
		probe := eventGuardExpectedAdmission(t, fixture, ref, team.ID, contact, generation)
		stored, err := eventGuardReadAdmission(fixture.DB, ref, probe)
		if err != nil {
			t.Fatalf("read native admission %s/%s: %v", team.ID, contact, err)
		}
		if stored.State != "admitted" {
			t.Fatalf("native admission %s/%s state = %q, want admitted", team.ID, contact, stored.State)
		}
		out = append(out, stored)
	}
	return out
}

func linkGuardCommitLink(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef, space, operation string) m.SpaceAccessCommit {
	t.Helper()
	ctx := facade.NewContextWithUserID(context.Background(), testsupport4datatug.OwnerUID)
	req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: space, Intent: m.SpaceAccessLink}
	preview, err := fixture.Service.PreviewSpaceAccess(ctx, testsupport4datatug.OwnerUID, req)
	if err != nil {
		t.Fatalf("link preview: %v", err)
	}
	if preview.Roles == nil || len(preview.Roles) != 0 {
		t.Fatalf("Link preview roles = %#v, want empty", preview.Roles)
	}
	commit, err := fixture.Service.CommitSpaceAccess(ctx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, operation)
	if err != nil {
		t.Fatalf("link commit: %v", err)
	}
	return commit
}

// TestSpaceAccessGuardCoverageLinkAdmissionLoop proves the baseline receipt
// history for a NON-reducing Link over an existing target grant. The snapshot
// loads the active admissions while Link keeps nil roles, so the commit must
// persist the old current rows as revoked and bind those revoked tuples into
// the audit receipt. The authority slot change is what closes access; the
// independent other-Space grant stays effective.
func TestSpaceAccessGuardCoverageLinkAdmissionLoop(t *testing.T) {
	fixture, target, other, ref := linkGuardNativeSetup(t)
	initial := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, target.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "link_loop_initial_grant")
	otherGrant := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, other.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "link_loop_other_grant")

	beforeRows := linkGuardAdmissions(t, fixture, ref, target, initial.Generation)
	otherRows := linkGuardAdmissions(t, fixture, ref, other, otherGrant.Generation)
	beforeState := linkGuardReadState(t, fixture.DB, ref)

	commit := linkGuardCommitLink(t, fixture, ref, target.ID, "link_loop_existing_grant")

	afterState := linkGuardReadState(t, fixture.DB, ref)
	afterSlot := afterState.Slots[target.ID]
	if !afterSlot.Revoked || afterSlot.Generation != beforeState.Revision+1 {
		t.Fatalf("link slot = %+v, want revoked generation %d", afterSlot, beforeState.Revision+1)
	}
	if afterState.Revision != beforeState.Revision+1 || commit.Revision != afterState.Revision || commit.Generation != afterSlot.Generation {
		t.Fatalf("link revisions state=%+v commit=%+v want revision %d", afterState, commit, beforeState.Revision+1)
	}

	for _, original := range beforeRows {
		stored, err := eventGuardReadAdmission(fixture.DB, ref, original)
		if err != nil {
			t.Fatalf("read linked admission: %v", err)
		}
		expected := original
		expected.State = "revoked"
		expected.Seal()
		if stored != expected {
			t.Fatalf("linked admission = %+v, want revoked baseline history %+v", stored, expected)
		}
		if stored.AdmissionIdentity != original.AdmissionIdentity {
			t.Fatalf("link changed the stable admission identity %q -> %q", original.AdmissionIdentity, stored.AdmissionIdentity)
		}
		if stored.GenerationIndex == original.GenerationIndex {
			t.Fatal("revoked row kept the admitted generation index")
		}
	}
	// The independent other-Space grant and its current rows are untouched.
	for _, original := range otherRows {
		stored, err := eventGuardReadAdmission(fixture.DB, ref, original)
		if err != nil || stored != original {
			t.Fatalf("unrelated other-Space admission changed: %+v (%v), want %+v", stored, err, original)
		}
	}
	if slot := linkGuardReadState(t, fixture.DB, ref).Slots[other.ID]; slot != beforeState.Slots[other.ID] {
		t.Fatalf("link touched the other grant slot: %+v want %+v", slot, beforeState.Slots[other.ID])
	}

	audit := linkGuardReadAudit(t, fixture.DB, ref, "link_loop_existing_grant")
	if audit.Intent != string(m.SpaceAccessLink) || audit.Generation != afterSlot.Generation || audit.Revision != afterState.Revision {
		t.Fatalf("link audit = %+v", audit)
	}
	if len(audit.AdmissionTuples) != len(beforeRows) || len(audit.AdmissionIdentities) != len(beforeRows) {
		t.Fatalf("link audit tuples = %d identities = %d, want %d revoked rows", len(audit.AdmissionTuples), len(audit.AdmissionIdentities), len(beforeRows))
	}
	for i, tuple := range audit.AdmissionTuples {
		if tuple.State != "revoked" || tuple.GranteeSpaceID != target.ID {
			t.Fatalf("audit tuple %d = %+v, want revoked target row", i, tuple)
		}
	}
	for _, original := range beforeRows {
		if !slices.Contains(audit.AdmissionIdentities, original.AdmissionIdentity) {
			t.Fatalf("audit identities %v miss %q", audit.AdmissionIdentities, original.AdmissionIdentity)
		}
	}

	// The target basis is denied while the independent other grant remains.
	view, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.MemberUID, ref)
	if err != nil {
		t.Fatal(err)
	}
	if grant := view.Spaces[target.ID]; len(grant.Roles) != 0 {
		t.Fatalf("revoked link still projected target roles: %+v", grant)
	}
	for _, basis := range view.Bases {
		if basis.Kind == "space" && basis.SpaceID == target.ID && len(basis.Roles) > 0 {
			t.Fatalf("revoked link kept a target authority basis: %+v", basis)
		}
	}
	if grant, ok := view.Spaces[other.ID]; !ok || !slices.Contains(grant.Roles, "viewer") {
		t.Fatalf("independent other-Space grant was lost: %+v", view.Spaces)
	}
}

// TestSpaceAccessGuardCoverageLinkAdmissionLoopRollback arms an exact write
// during the Link commit. The transaction must roll back both the native graph
// change and the transient revoked copies, leaving the original admitted rows,
// authority slot/revision and audit/command absence intact. Both the admission
// write and the later audit write are covered so the injected fault is proven
// to hit inside the transaction rather than a pre-write path.
func TestSpaceAccessGuardCoverageLinkAdmissionLoopRollback(t *testing.T) {
	for _, target := range []string{"spaceGrantAdmissions", "spaceGrantAudit"} {
		t.Run(target, func(t *testing.T) {
			db := &evalGuardFaultDB{DB: sneatcoretesting.NewMemoryDB(), fault: errors.New("link loop " + target + " write fault")}
			testsupport4datatug.EnsureNativeContactusComposition()
			fixture := testsupport4datatug.NewProtectedProjectWithDatabase(t, db)
			teams := testsupport4datatug.CreateNativeBusinessSpaces(t, db, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
			targetTeam := teams[0]
			ref := grantProjectRef(fixture)
			initial := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, targetTeam.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "link_loop_rollback_initial")
			beforeRows := linkGuardAdmissions(t, fixture, ref, targetTeam, initial.Generation)
			beforeState := linkGuardReadState(t, fixture.DB, ref)
			beforeProject := evalGuardGetProject(t, fixture.DB, ref)

			db.writeArmed, db.writeCollect = true, target
			ctx := facade.NewContextWithUserID(context.Background(), testsupport4datatug.OwnerUID)
			req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: targetTeam.ID, Intent: m.SpaceAccessLink}
			preview, err := fixture.Service.PreviewSpaceAccess(ctx, testsupport4datatug.OwnerUID, req)
			if err != nil {
				t.Fatalf("rollback link preview: %v", err)
			}
			_, err = fixture.Service.CommitSpaceAccess(ctx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "link_loop_rollback_"+target)
			if !errors.Is(err, db.fault) {
				t.Fatalf("link rollback error = %T %v, want injected %s write fault", err, err, target)
			}
			db.evalGuardClear()

			for _, original := range beforeRows {
				stored, e := eventGuardReadAdmission(fixture.DB, ref, original)
				if e != nil || stored != original {
					t.Fatalf("rolled-back admission = %+v (%v), want %+v", stored, e, original)
				}
			}
			afterState := linkGuardReadState(t, fixture.DB, ref)
			if afterState.Revision != beforeState.Revision || afterState.Slots[targetTeam.ID] != beforeState.Slots[targetTeam.ID] {
				t.Fatalf("link rollback changed authority state: %+v want %+v", afterState, beforeState)
			}
			afterProject := evalGuardGetProject(t, fixture.DB, ref)
			if afterProject.LinkageRevision != beforeProject.LinkageRevision {
				t.Fatalf("link rollback advanced project linkage revision %d -> %d", beforeProject.LinkageRevision, afterProject.LinkageRevision)
			}
			operation := "link_loop_rollback_" + target
			if evalGuardRecordExists(t, fixture.DB, ref, "spaceGrantAudit", m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID, operation)) {
				t.Fatal("failed link wrote an audit receipt")
			}
			if evalGuardRecordExists(t, fixture.DB, ref, "spaceGrantCommands", m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID, operation)) {
				t.Fatal("failed link wrote a command receipt")
			}
			// The original grant still authorizes the target for the member.
			view, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.MemberUID, ref)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := view.Spaces[targetTeam.ID]; !ok {
				t.Fatalf("rolled-back link revoked the original target grant: %+v", view.Spaces)
			}
		})
	}
}
