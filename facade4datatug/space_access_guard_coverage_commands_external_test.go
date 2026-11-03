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

// cmdGuardFaultDB is a test-only DAL decorator. It wraps the original
// read-write/read-only transaction so a test can force a storage fault at one
// exact dispatch record while every other read and write stays real.
type cmdGuardFaultDB struct {
	dal.DB
	failDispatchRead  bool
	failDispatchWrite bool
}

type cmdGuardFaultTx struct {
	dal.ReadwriteTransaction
	db *cmdGuardFaultDB
}

type cmdGuardFaultReadTx struct {
	dal.ReadTransaction
	db *cmdGuardFaultDB
}

func (db *cmdGuardFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &cmdGuardFaultTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}

func (db *cmdGuardFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, &cmdGuardFaultReadTx{ReadTransaction: tx, db: db})
	}, options...)
}

func cmdGuardIsDispatchRecord(r record.Record) bool {
	id, ok := r.Key().ID.(string)
	return ok && strings.HasPrefix(id, "dispatch_")
}

func (tx *cmdGuardFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.db.failDispatchRead && cmdGuardIsDispatchRecord(r) {
		return errors.New("injected dispatch read fault")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx *cmdGuardFaultTx) Set(ctx context.Context, r record.Record) error {
	if tx.db.failDispatchWrite && cmdGuardIsDispatchRecord(r) {
		return errors.New("injected dispatch write fault")
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func (tx *cmdGuardFaultReadTx) Get(ctx context.Context, r record.Record) error {
	if tx.db.failDispatchRead && cmdGuardIsDispatchRecord(r) {
		return errors.New("injected dispatch read fault")
	}
	return tx.ReadTransaction.Get(ctx, r)
}

// Mirror records below use the same exported field names as the product
// records. The in-memory DAL stores records through encoding/json, so these are
// genuine reads/writes of the typed stored document, not fabricated events.
type cmdGuardPreviewRecord struct {
	Actor    string               `firestore:"actor"`
	Request  m.SpaceAccessRequest `firestore:"request"`
	Snapshot string               `firestore:"snapshot"`
	Preview  m.SpaceAccessPreview `firestore:"preview"`
}

type cmdGuardCommandRecord struct {
	Actor, OperationID, Payload string
	Result                      m.SpaceAccessCommit
}

type cmdGuardDispatchRecord struct {
	Operation m.SpaceAccessOperation
	Authority string
	ExpiresAt time.Time
	Consumed  bool
}

func cmdGuardRequireCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected SpaceAccessError code %q, got nil", want)
	}
	var spaceErr *facade4datatug.SpaceAccessError
	if !errors.As(err, &spaceErr) {
		t.Fatalf("expected SpaceAccessError code %q, got %T: %v", want, err, err)
	}
	if spaceErr.Code != want {
		t.Fatalf("SpaceAccessError code = %q, want %q (err: %v)", spaceErr.Code, want, err)
	}
}

func cmdGuardNewFixture(t *testing.T) *testsupport4datatug.ProtectedProject {
	t.Helper()
	return testsupport4datatug.NewProtectedProject(t)
}

func cmdGuardNativeTeam(t *testing.T) (*testsupport4datatug.ProtectedProject, testsupport4datatug.NativeBusinessSpace) {
	t.Helper()
	testsupport4datatug.EnsureNativeContactusComposition()
	fixture := testsupport4datatug.NewProtectedProject(t)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, fixture.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	return fixture, teams[0]
}

func cmdGuardNativeTeamWithDB(t *testing.T, db dal.DB) (*testsupport4datatug.ProtectedProject, testsupport4datatug.NativeBusinessSpace) {
	t.Helper()
	testsupport4datatug.EnsureNativeContactusComposition()
	fixture := testsupport4datatug.NewProtectedProjectWithDatabase(t, db)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, db, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	return fixture, teams[0]
}

func cmdGuardExpirePreview(t *testing.T, db dal.DB, ref m.TeamProjectRef, previewID string, expiresAt time.Time) {
	t.Helper()
	stored := new(cmdGuardPreviewRecord)
	r := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", "preview_"+previewID, stored)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatalf("read stored preview: %v", err)
	}
	if stored.Preview.PreviewID != previewID {
		t.Fatalf("stored preview id = %q, want %q", stored.Preview.PreviewID, previewID)
	}
	stored.Preview.ExpiresAt = expiresAt
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatalf("rewrite stored preview: %v", err)
	}
}

func cmdGuardReadCommand(t *testing.T, db dal.DB, actor string, ref m.TeamProjectRef, operationID string) cmdGuardCommandRecord {
	t.Helper()
	key := m.SpaceAccessIdentity(actor, ref.SpaceID, ref.ProjectID, operationID)
	stored := new(cmdGuardCommandRecord)
	r := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", key, stored)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatalf("read stored command %q: %v", operationID, err)
	}
	return *stored
}

func cmdGuardReadDispatch(t *testing.T, db dal.DB, ref m.TeamProjectRef, ticketID string) cmdGuardDispatchRecord {
	t.Helper()
	stored := new(cmdGuardDispatchRecord)
	r := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", "dispatch_"+ticketID, stored)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatalf("read stored dispatch ticket %q: %v", ticketID, err)
	}
	return *stored
}

func cmdGuardExpireDispatch(t *testing.T, db dal.DB, ref m.TeamProjectRef, ticketID string, expiresAt time.Time) {
	t.Helper()
	stored := new(cmdGuardDispatchRecord)
	r := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", "dispatch_"+ticketID, stored)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatalf("read stored dispatch ticket: %v", err)
	}
	stored.ExpiresAt = expiresAt
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatalf("rewrite stored dispatch ticket: %v", err)
	}
}

func cmdGuardSetProjectAccess(t *testing.T, db dal.DB, ref m.TeamProjectRef, access string) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, project := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		project.Access = access
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatalf("set project access: %v", err)
	}
}

func cmdGuardInflateProjectSpaces(t *testing.T, db dal.DB, ref m.TeamProjectRef, count int) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, project := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if project.Related == nil {
			project.Related = map[string]map[string]map[string]*contract4linkage.RelatedItem{}
		}
		if project.Related["spaceus"] == nil {
			project.Related["spaceus"] = map[string]map[string]*contract4linkage.RelatedItem{}
		}
		if project.Related["spaceus"]["spaces"] == nil {
			project.Related["spaceus"]["spaces"] = map[string]*contract4linkage.RelatedItem{}
		}
		for i := 0; i < count; i++ {
			id := fmt.Sprintf("inflated%02d", i)
			project.Related["spaceus"]["spaces"][id+"@"+id] = &contract4linkage.RelatedItem{}
		}
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatalf("inflate project grant map: %v", err)
	}
}

func cmdGuardDeleteAdmission(t *testing.T, db dal.DB, ref m.TeamProjectRef, space string, generation int64, contact string) {
	t.Helper()
	probe := m.SpaceGrantAdmission{
		OwningSpaceID:   ref.SpaceID,
		ProjectID:       ref.ProjectID,
		GranteeSpaceID:  space,
		GrantGeneration: generation,
		ContactSpaceID:  space,
		ContactID:       contact,
	}
	key := probe.Key()
	r := m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", key, new(m.SpaceGrantAdmission))
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, r.Key())
	}); err != nil {
		t.Fatalf("delete stored admission: %v", err)
	}
}

func cmdGuardCorruptAdmission(t *testing.T, db dal.DB, ref m.TeamProjectRef, space string, generation int64, contact, field string) {
	t.Helper()
	probe := m.SpaceGrantAdmission{
		OwningSpaceID:   ref.SpaceID,
		ProjectID:       ref.ProjectID,
		GranteeSpaceID:  space,
		GrantGeneration: generation,
		ContactSpaceID:  space,
		ContactID:       contact,
	}
	key := probe.Key()
	stored := new(m.SpaceGrantAdmission)
	r := m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", key, stored)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatalf("read stored admission: %v", err)
	}
	switch field {
	case "identity":
		stored.AdmissionIdentity = "corrupted-admission-identity"
	case "generation":
		stored.GenerationIndex = "corrupted-generation-index"
	default:
		t.Fatalf("unknown admission corruption field %q", field)
	}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatalf("corrupt stored admission: %v", err)
	}
}

func TestSpaceAccessGuardCoverageCommandsPreviewAndCommitGuards(t *testing.T) {
	ctx := context.Background()
	validRef := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: "coverage_project"}

	t.Run("preview_unavailable_service", func(t *testing.T) {
		req := m.SpaceAccessRequest{ProjectRef: validRef, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}
		var nilService *facade4datatug.SharedProjectService
		if _, err := nilService.PreviewSpaceAccess(ctx, testsupport4datatug.OwnerUID, req); err == nil {
			t.Fatal("nil service preview unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
		zero := new(facade4datatug.SharedProjectService)
		if _, err := zero.PreviewSpaceAccess(ctx, testsupport4datatug.OwnerUID, req); err == nil {
			t.Fatal("zero-value service preview unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
	})

	t.Run("preview_unsupported_references", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		ref := grantProjectRef(fixture)
		githubRef := ref
		githubRef.StoreID = "github"
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: githubRef, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}); err == nil {
			t.Fatal("unsupported project store accepted")
		} else {
			cmdGuardRequireCode(t, err, "unsupported_ref")
		}
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "bad/id", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}); err == nil {
			t.Fatal("unsupported grantee reference accepted")
		} else {
			cmdGuardRequireCode(t, err, "unsupported_ref")
		}
	})

	t.Run("preview_denied_roles_and_missing_project", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		req := m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}
		if _, err := fixture.Service.PreviewSpaceAccess(memberCtx, testsupport4datatug.MemberUID, req); err == nil {
			t.Fatal("non-owner preview unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		missing := req
		missing.ProjectRef.ProjectID = "missing_project"
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, missing); err == nil {
			t.Fatal("missing project preview unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("preview_missing_root_and_no_mutation", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		deleteNativeSpaceRoot(t, fixture, "sales")
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}); err == nil {
			t.Fatal("preview succeeded without the grantee root")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if _, exists := grantAuthorityRevision(t, fixture.DB, ref); exists {
			t.Fatal("denied preview persisted grant authority")
		}
	})

	t.Run("preview_grant_map_limit", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		cmdGuardInflateProjectSpaces(t, fixture.DB, ref, m.SpaceAccessMaxGrants+1)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}); err == nil {
			t.Fatal("preview accepted an over-limit grant map")
		} else {
			cmdGuardRequireCode(t, err, "grant_map_limit")
		}
	})

	t.Run("commit_unavailable_contexts_and_services", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		var nilService *facade4datatug.SharedProjectService
		if _, err := nilService.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, "preview_id", "operation_id"); err == nil {
			t.Fatal("nil service commit unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		zero := new(facade4datatug.SharedProjectService)
		if _, err := zero.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, "preview_id", "operation_id"); err == nil {
			t.Fatal("zero-value service commit unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if _, err := fixture.Service.CommitSpaceAccess(nil, testsupport4datatug.OwnerUID, ref, "preview_id", "operation_id"); err == nil {
			t.Fatal("commit without context unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if _, err := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.MemberUID, ref, "preview_id", "operation_id"); err == nil {
			t.Fatal("commit with a mismatched context actor unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		githubRef := ref
		githubRef.StoreID = "github"
		if _, err := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, githubRef, "preview_id", "operation_id"); err == nil {
			t.Fatal("commit accepted an unsupported project store")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if _, err := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, "bad/id", "operation_id"); err == nil {
			t.Fatal("commit accepted an invalid preview identifier")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if _, err := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, "preview_id", "bad/id"); err == nil {
			t.Fatal("commit accepted an invalid operation identifier")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if _, err := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: "missing_project"}, "preview_id", "operation_id"); err == nil {
			t.Fatal("commit of a missing project unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("commit_denied_roles_unknown_preview_and_expiry", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		preview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, preview.PreviewID, "denied_role_commit"); err == nil {
			t.Fatal("non-owner commit unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, "missing_preview_id", "unknown_preview_commit"); err == nil {
			t.Fatal("unknown preview unexpectedly committed")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
		cmdGuardExpirePreview(t, fixture.DB, ref, preview.PreviewID, time.Now().UTC().Add(-time.Minute))
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "expired_preview_commit"); err == nil {
			t.Fatal("expired preview unexpectedly committed")
		} else {
			cmdGuardRequireCode(t, err, "expired")
		}
		if _, exists := grantAuthorityRevision(t, fixture.DB, ref); exists {
			t.Fatal("denied/expired commit persisted grant authority")
		}
	})

	t.Run("commit_mismatched_operation_replay", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		firstPreview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
		if err != nil {
			t.Fatal(err)
		}
		first, err := fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, firstPreview.PreviewID, "guarded_operation")
		if err != nil {
			t.Fatal(err)
		}
		revisionAfterFirst, exists := grantAuthorityRevision(t, fixture.DB, ref)
		if !exists {
			t.Fatal("first commit did not persist grant authority")
		}
		secondPreview, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"owner"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, secondPreview.PreviewID, "guarded_operation"); err == nil {
			t.Fatal("a replayed operation accepted a different preview")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
		if revisionAfter, _ := grantAuthorityRevision(t, fixture.DB, ref); revisionAfter != revisionAfterFirst {
			t.Fatalf("mismatched operation changed revision %d -> %d", revisionAfterFirst, revisionAfter)
		}
		if command := cmdGuardReadCommand(t, fixture.DB, testsupport4datatug.OwnerUID, ref, "guarded_operation"); command.Result != first || command.OperationID != "guarded_operation" {
			t.Fatalf("stored command was mutated: %+v", command)
		}
	})

	t.Run("commit_stale_preview_conflict", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		stale, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
		if err != nil {
			t.Fatal(err)
		}
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"contributor"}, m.SpaceAccessSetRoles, "intervening_grant")
		revisionBefore, _ := grantAuthorityRevision(t, fixture.DB, ref)
		if _, err = fixture.Service.CommitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, stale.PreviewID, "stale_preview_commit"); err == nil {
			t.Fatal("stale preview unexpectedly committed")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
		if revisionAfter, _ := grantAuthorityRevision(t, fixture.DB, ref); revisionAfter != revisionBefore {
			t.Fatalf("stale commit changed revision %d -> %d", revisionBefore, revisionAfter)
		}
	})
}

func TestSpaceAccessGuardCoverageCommandsReadGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("unsupported_reference_and_unavailable_service", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		githubRef := grantProjectRef(fixture)
		githubRef.StoreID = "github"
		if _, err := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.OwnerUID, githubRef); err == nil {
			t.Fatal("read accepted an unsupported project store")
		} else {
			cmdGuardRequireCode(t, err, "unsupported_ref")
		}
		var nilService *facade4datatug.SharedProjectService
		if _, err := nilService.ReadSpaceAccess(ctx, testsupport4datatug.OwnerUID, grantProjectRef(fixture)); err == nil {
			t.Fatal("nil service read unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
		zero := new(facade4datatug.SharedProjectService)
		if _, err := zero.ReadSpaceAccess(ctx, testsupport4datatug.OwnerUID, grantProjectRef(fixture)); err == nil {
			t.Fatal("zero-value service read unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
	})

	t.Run("missing_project_and_no_roles", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		if _, err := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.OwnerUID, m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: "missing_project"}); err == nil {
			t.Fatal("read of a missing project unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		seedGrantSpace(t, fixture, "sales")
		if _, err := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.TargetUID, grantProjectRef(fixture)); err == nil {
			t.Fatal("read without any project/Space role unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("missing_root_denies_space_derived_read", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "read_root_grant")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err != nil {
			t.Fatal(err)
		}
		deleteNativeSpaceRoot(t, fixture, team.ID)
		view, err := fixture.Service.ReadSpaceAccess(ctx, testsupport4datatug.MemberUID, ref)
		if err == nil {
			t.Fatal("read survived the loss of the admitted Space root")
		}
		cmdGuardRequireCode(t, err, "denied")
		if len(view.EffectiveRoles) != 0 {
			t.Fatalf("denied read leaked effective roles: %+v", view.EffectiveRoles)
		}
	})

	t.Run("corrupt_admission_fails_preview_conflict", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		grant := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "corrupt_admission_grant")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err != nil {
			t.Fatal(err)
		}
		cmdGuardCorruptAdmission(t, fixture.DB, ref, team.ID, grant.Generation, team.MemberContactID, "identity")
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		if _, err := fixture.Service.PreviewSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}}); err == nil {
			t.Fatal("preview accepted a corrupt stored admission identity")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
	})
}

func TestSpaceAccessGuardCoverageAdmitGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("context_and_reference_guards", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		ref := grantProjectRef(fixture)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		if _, err := fixture.Service.AdmitSpaceAccess(nil, testsupport4datatug.OwnerUID, ref, testsupport4datatug.SpaceID); err == nil {
			t.Fatal("admission without context unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if _, err := fixture.Service.AdmitSpaceAccess(ownerCtx, testsupport4datatug.MemberUID, ref, testsupport4datatug.SpaceID); err == nil {
			t.Fatal("admission with a mismatched context actor unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		githubRef := ref
		githubRef.StoreID = "github"
		if _, err := fixture.Service.AdmitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, githubRef, testsupport4datatug.SpaceID); err == nil {
			t.Fatal("admission accepted an unsupported project store")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if _, err := fixture.Service.AdmitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, "bad/id"); err == nil {
			t.Fatal("admission accepted an invalid Space identifier")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("unavailable_service", func(t *testing.T) {
		ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: "coverage_project"}
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		var nilService *facade4datatug.SharedProjectService
		if _, err := nilService.AdmitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, testsupport4datatug.SpaceID); err == nil {
			t.Fatal("nil service admission unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
		zero := new(facade4datatug.SharedProjectService)
		if _, err := zero.AdmitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, testsupport4datatug.SpaceID); err == nil {
			t.Fatal("zero-value service admission unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
	})

	t.Run("missing_project_and_non_managed_project", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		ownerCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.OwnerUID)
		missingRef := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: "missing_project"}
		if _, err := fixture.Service.AdmitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, missingRef, testsupport4datatug.SpaceID); err == nil {
			t.Fatal("admission of a missing project unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		ref := grantProjectRef(fixture)
		cmdGuardSetProjectAccess(t, fixture.DB, ref, m.AccessPrivate)
		if _, err := fixture.Service.AdmitSpaceAccess(ownerCtx, testsupport4datatug.OwnerUID, ref, testsupport4datatug.SpaceID); err == nil {
			t.Fatal("admission of a non-managed project unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("missing_membership", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		targetCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.TargetUID)
		if _, err := fixture.Service.AdmitSpaceAccess(targetCtx, testsupport4datatug.TargetUID, ref, "sales"); err == nil {
			t.Fatal("admission without native membership unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})
}

func TestSpaceAccessGuardCoverageAdmitNativeMembershipAndFence(t *testing.T) {
	ctx := context.Background()

	t.Run("admit_success_and_current_binding_replay", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		grant := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "native_admit_grant")
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, grant.Generation, team.MemberContactID)
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		state, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID)
		if err != nil || state != "admitted" {
			t.Fatalf("native admission = %q, %v", state, err)
		}
		revision, exists := grantAuthorityRevision(t, fixture.DB, ref)
		if !exists || revision < 1 {
			t.Fatalf("native admission did not persist authority revision: %d %v", revision, exists)
		}
		replayed, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID)
		if err != nil || replayed != "admitted" {
			t.Fatalf("current-binding replay = %q, %v", replayed, err)
		}
		if replayedRevision, _ := grantAuthorityRevision(t, fixture.DB, ref); replayedRevision != revision {
			t.Fatalf("idempotent replay advanced revision %d -> %d", revision, replayedRevision)
		}
	})

	t.Run("missing_root_and_malformed_membership", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "root_and_membership_grant")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		contact := nativeContact(t, fixture.DB, team.ID, team.MemberContactID)
		contact.Data.MembershipGeneration = "not-a-canonical-epoch"
		if err := fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, contact.Record)
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("malformed membership generation unexpectedly admitted")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		deleteNativeSpaceRoot(t, fixture, team.ID)
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
			t.Fatal("admission survived the loss of the grantee root")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("final_fence_write_and_read_authority", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "final_fence_grant")
		memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
		if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err != nil {
			t.Fatal(err)
		}
		if err := fixture.Service.FinalSpaceAccessFence(ctx, testsupport4datatug.MemberUID, ref, false); err != nil {
			t.Fatalf("admitted viewer read fence: %v", err)
		}
		if err := fixture.Service.FinalSpaceAccessFence(ctx, testsupport4datatug.MemberUID, ref, true); err == nil {
			t.Fatal("viewer write fence unexpectedly passed")
		} else if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("viewer write fence = %T %v, want ErrSharedProjectUnauthorized", err, err)
		}
		if err := fixture.Service.FinalSpaceAccessFence(ctx, testsupport4datatug.OwnerUID, ref, true); err != nil {
			t.Fatalf("owner write fence: %v", err)
		}
	})

	t.Run("final_fence_without_stored_admission", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		grant := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "fence_without_admission_grant")
		cmdGuardDeleteAdmission(t, fixture.DB, ref, team.ID, grant.Generation, team.MemberContactID)
		if err := fixture.Service.FinalSpaceAccessFence(ctx, testsupport4datatug.MemberUID, ref, false); err == nil {
			t.Fatal("read fence passed without a stored admission")
		} else if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("missing admission fence = %T %v, want ErrSharedProjectUnauthorized", err, err)
		}
	})

	t.Run("final_fence_corrupt_admission_identity_and_index", func(t *testing.T) {
		for _, field := range []string{"identity", "generation"} {
			t.Run(field, func(t *testing.T) {
				fixture, team := cmdGuardNativeTeam(t)
				ref := grantProjectRef(fixture)
				grant := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "fence_corrupt_"+field)
				memberCtx := facade.NewContextWithUserID(ctx, testsupport4datatug.MemberUID)
				if _, err := fixture.Service.AdmitSpaceAccess(memberCtx, testsupport4datatug.MemberUID, ref, team.ID); err != nil {
					t.Fatal(err)
				}
				cmdGuardCorruptAdmission(t, fixture.DB, ref, team.ID, grant.Generation, team.MemberContactID, field)
				if err := fixture.Service.FinalSpaceAccessFence(ctx, testsupport4datatug.MemberUID, ref, false); err == nil {
					t.Fatal("read fence passed with a corrupt admission")
				} else if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
					t.Fatalf("corrupt admission fence = %T %v, want ErrSharedProjectUnauthorized", err, err)
				}
				probe := m.SpaceGrantAdmission{
					OwningSpaceID:   ref.SpaceID,
					ProjectID:       ref.ProjectID,
					GranteeSpaceID:  team.ID,
					GrantGeneration: grant.Generation,
					ContactSpaceID:  team.ID,
					ContactID:       team.MemberContactID,
				}
				stored := new(m.SpaceGrantAdmission)
				if err := fixture.DB.Get(ctx, m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", probe.Key(), stored)); err != nil {
					t.Fatal(err)
				}
				if field == "identity" && stored.AdmissionIdentity != "corrupted-admission-identity" {
					t.Fatalf("fence rewrote the corrupt admission identity: %+v", stored)
				}
				if field == "generation" && stored.GenerationIndex != "corrupted-generation-index" {
					t.Fatalf("fence rewrote the corrupt generation index: %+v", stored)
				}
			})
		}
	})

	t.Run("final_fence_missing_project", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		missingRef := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: "missing_project"}
		err := fixture.Service.FinalSpaceAccessFence(ctx, testsupport4datatug.OwnerUID, missingRef, false)
		if err == nil {
			t.Fatal("fence of a missing project unexpectedly succeeded")
		}
		if !record.IsNotFound(err) {
			t.Fatalf("missing project fence = %T %v, want record not found", err, err)
		}
	})
}
func TestSpaceAccessGuardCoverageDispatchIssueGuards(t *testing.T) {
	ctx := context.Background()
	validRef := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: "coverage_project"}
	validOp := func() m.SpaceAccessOperation {
		return m.SpaceAccessOperation{
			ActorID:       testsupport4datatug.OwnerUID,
			ProjectRef:    validRef,
			SourceID:      "native_coverage_source",
			OperationID:   "coverage_operation",
			RequestDigest: strings.Repeat("a", 64),
		}
	}

	t.Run("unavailable_service", func(t *testing.T) {
		op := validOp()
		var nilService *facade4datatug.SharedProjectService
		if _, err := nilService.IssueSpaceAccessDispatchTicket(ctx, op); err == nil {
			t.Fatal("nil service ticket issue unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
		zero := new(facade4datatug.SharedProjectService)
		if _, err := zero.IssueSpaceAccessDispatchTicket(ctx, op); err == nil {
			t.Fatal("zero-value service ticket issue unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
	})

	t.Run("unsupported_operation_fields", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		cases := map[string]func(*m.SpaceAccessOperation){
			"missing_actor":        func(op *m.SpaceAccessOperation) { op.ActorID = "" },
			"unsupported_store":    func(op *m.SpaceAccessOperation) { op.ProjectRef.StoreID = "github" },
			"missing_space":        func(op *m.SpaceAccessOperation) { op.ProjectRef.SpaceID = "" },
			"missing_source":       func(op *m.SpaceAccessOperation) { op.SourceID = "" },
			"oversized_source":     func(op *m.SpaceAccessOperation) { op.SourceID = strings.Repeat("s", 513) },
			"invalid_operation_id": func(op *m.SpaceAccessOperation) { op.OperationID = "bad/id" },
			"short_request_digest": func(op *m.SpaceAccessOperation) { op.RequestDigest = strings.Repeat("a", 63) },
			"long_request_digest":  func(op *m.SpaceAccessOperation) { op.RequestDigest = strings.Repeat("a", 65) },
		}
		for name, mutate := range cases {
			op := validOp()
			op.ProjectRef = grantProjectRef(fixture)
			op.OperationID = "unsupported_" + name
			mutate(&op)
			if _, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op); err == nil {
				t.Fatalf("%s ticket issue unexpectedly succeeded", name)
			} else {
				cmdGuardRequireCode(t, err, "denied")
			}
		}
	})

	t.Run("missing_project_and_malformed_project_epoch", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		op := validOp()
		op.ProjectRef = m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: "missing_project"}
		op.OperationID = "missing_project_issue"
		if _, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op); err == nil {
			t.Fatal("issue for a missing project unexpectedly succeeded")
		} else if !record.IsNotFound(err) {
			t.Fatalf("missing project issue = %T %v, want not found", err, err)
		}
		// A malformed nonempty incarnation fails closed only for a managed
		// project; make the project managed before storing the corrupt epoch.
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "malformed_epoch_managed")
		setProjectLifecycleEpoch(t, fixture, "not-a-canonical-epoch")
		op = validOp()
		op.ProjectRef = grantProjectRef(fixture)
		op.OperationID = "malformed_epoch_issue"
		if _, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op); err == nil {
			t.Fatal("issue accepted a malformed project lifecycle epoch")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("managed_issue_replay_conflict_and_expiry", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "dispatch_issue_grant")
		op := validOp()
		op.ProjectRef = ref
		op.OperationID = "managed_issue_replay"
		first, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
		if err != nil {
			t.Fatal(err)
		}
		if !first.Fenced || first.ID != m.SpaceAccessIdentity("dispatch", op.ActorID, ref.SpaceID, ref.ProjectID, op.SourceID, op.OperationID) {
			t.Fatalf("managed issue ticket = %+v", first)
		}
		replayed, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
		if err != nil || replayed != first {
			t.Fatalf("idempotent issue replay = %+v, %v", replayed, err)
		}
		conflicting := op
		conflicting.RequestDigest = strings.Repeat("b", 64)
		if _, err = fixture.Service.IssueSpaceAccessDispatchTicket(ctx, conflicting); err == nil {
			t.Fatal("issue accepted a conflicting operation for the same ticket id")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
		cmdGuardExpireDispatch(t, fixture.DB, ref, first.ID, time.Now().UTC().Add(-time.Second))
		if _, err = fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op); err == nil {
			t.Fatal("issue reissued an expired ticket")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
	})
}

func TestSpaceAccessGuardCoverageDispatchConsumeGuards(t *testing.T) {
	ctx := context.Background()
	validOp := func(ref m.TeamProjectRef, operation string) m.SpaceAccessOperation {
		return m.SpaceAccessOperation{
			ActorID:       testsupport4datatug.OwnerUID,
			ProjectRef:    ref,
			SourceID:      "native_consume_source",
			OperationID:   operation,
			RequestDigest: strings.Repeat("c", 64),
		}
	}

	t.Run("unavailable_service_and_invalid_operation", func(t *testing.T) {
		ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: "coverage_project"}
		op := validOp(ref, "coverage_consume")
		var nilService *facade4datatug.SharedProjectService
		if err := nilService.ConsumeSpaceAccessDispatchTicket(ctx, op, m.SpaceAccessDispatchTicket{}); err == nil {
			t.Fatal("nil service consume unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
		zero := new(facade4datatug.SharedProjectService)
		if err := zero.ConsumeSpaceAccessDispatchTicket(ctx, op, m.SpaceAccessDispatchTicket{}); err == nil {
			t.Fatal("zero-value service consume unexpectedly succeeded")
		} else {
			cmdGuardRequireCode(t, err, "unavailable")
		}
		fixture := cmdGuardNewFixture(t)
		badOp := validOp(grantProjectRef(fixture), "consume_bad_source")
		badOp.SourceID = ""
		if err := fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, badOp, m.SpaceAccessDispatchTicket{}); err == nil {
			t.Fatal("consume accepted an unsupported operation")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
	})

	t.Run("invalid_missing_expired_and_replayed_tickets", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "dispatch_consume_grant")
		op := validOp(ref, "consume_ticket_lifecycle")
		ticket, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
		if err != nil || !ticket.Fenced {
			t.Fatalf("issue before consume = %+v, %v", ticket, err)
		}
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, m.SpaceAccessDispatchTicket{}); err == nil {
			t.Fatal("unfenced ticket unexpectedly consumed")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, m.SpaceAccessDispatchTicket{Fenced: true, ID: "bad/id"}); err == nil {
			t.Fatal("invalid ticket identifier unexpectedly consumed")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, m.SpaceAccessDispatchTicket{Fenced: true, ID: "missing_ticket"}); err == nil {
			t.Fatal("unknown ticket unexpectedly consumed")
		} else {
			cmdGuardRequireCode(t, err, "denied")
		}
		revisionBefore, _ := grantAuthorityRevision(t, fixture.DB, ref)
		tampered := op
		tampered.RequestDigest = strings.Repeat("d", 64)
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, tampered, ticket); err == nil {
			t.Fatal("tampered request digest unexpectedly consumed")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
		otherActor := op
		otherActor.ActorID = testsupport4datatug.TargetUID
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, otherActor, ticket); err == nil {
			t.Fatal("tampered actor unexpectedly consumed")
		} else if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("tampered actor consume = %T %v, want ErrSharedProjectUnauthorized", err, err)
		}
		if revisionAfter, _ := grantAuthorityRevision(t, fixture.DB, ref); revisionAfter != revisionBefore {
			t.Fatalf("refused consumes changed revision %d -> %d", revisionBefore, revisionAfter)
		}
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket); err != nil {
			t.Fatalf("valid ticket did not consume: %v", err)
		}
		consumed := cmdGuardReadDispatch(t, fixture.DB, ref, ticket.ID)
		if !consumed.Consumed {
			t.Fatal("consumption did not persist the consumed flag")
		}
		revisionAfterConsume, _ := grantAuthorityRevision(t, fixture.DB, ref)
		if revisionAfterConsume <= revisionBefore {
			t.Fatalf("consumption did not advance authority revision: %d -> %d", revisionBefore, revisionAfterConsume)
		}
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket); err == nil {
			t.Fatal("replayed ticket unexpectedly consumed twice")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
		if finalRevision, _ := grantAuthorityRevision(t, fixture.DB, ref); finalRevision != revisionAfterConsume {
			t.Fatalf("replayed consume changed revision %d -> %d", revisionAfterConsume, finalRevision)
		}
	})

	t.Run("expired_ticket", func(t *testing.T) {
		fixture := cmdGuardNewFixture(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "dispatch_expiry_grant")
		op := validOp(ref, "consume_expired_ticket")
		ticket, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
		if err != nil || !ticket.Fenced {
			t.Fatalf("issue before expiry = %+v, %v", ticket, err)
		}
		revisionBefore, _ := grantAuthorityRevision(t, fixture.DB, ref)
		cmdGuardExpireDispatch(t, fixture.DB, ref, ticket.ID, time.Now().UTC().Add(-time.Second))
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket); err == nil {
			t.Fatal("expired ticket unexpectedly consumed")
		} else {
			cmdGuardRequireCode(t, err, "conflict")
		}
		if stored := cmdGuardReadDispatch(t, fixture.DB, ref, ticket.ID); stored.Consumed {
			t.Fatal("expired ticket was marked consumed")
		}
		if revisionAfter, _ := grantAuthorityRevision(t, fixture.DB, ref); revisionAfter != revisionBefore {
			t.Fatalf("expired consume changed revision %d -> %d", revisionBefore, revisionAfter)
		}
	})
}

func TestSpaceAccessGuardCoverageDispatchFaults(t *testing.T) {
	ctx := context.Background()

	t.Run("read_fault_denies_without_partial_mutation", func(t *testing.T) {
		db := &cmdGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		fixture, team := cmdGuardNativeTeamWithDB(t, db)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "dispatch_read_fault_grant")
		op := m.SpaceAccessOperation{ActorID: testsupport4datatug.OwnerUID, ProjectRef: ref, SourceID: "dispatch_read_fault_source", OperationID: "dispatch_read_fault_operation", RequestDigest: strings.Repeat("e", 64)}
		ticket, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
		if err != nil || !ticket.Fenced {
			t.Fatalf("issue before read fault = %+v, %v", ticket, err)
		}
		revisionBefore, _ := grantAuthorityRevision(t, fixture.DB, ref)
		db.failDispatchRead = true
		err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket)
		db.failDispatchRead = false
		if err == nil {
			t.Fatal("dispatch read fault was ignored")
		}
		cmdGuardRequireCode(t, err, "denied")
		if stored := cmdGuardReadDispatch(t, fixture.DB, ref, ticket.ID); stored.Consumed {
			t.Fatal("failed read-fault consume marked the ticket consumed")
		}
		if revisionAfter, _ := grantAuthorityRevision(t, fixture.DB, ref); revisionAfter != revisionBefore {
			t.Fatalf("failed read-fault consume changed revision %d -> %d", revisionBefore, revisionAfter)
		}
	})

	t.Run("write_fault_rolls_back_state_and_ticket", func(t *testing.T) {
		db := &cmdGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		fixture, team := cmdGuardNativeTeamWithDB(t, db)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "dispatch_write_fault_grant")
		op := m.SpaceAccessOperation{ActorID: testsupport4datatug.OwnerUID, ProjectRef: ref, SourceID: "dispatch_write_fault_source", OperationID: "dispatch_write_fault_operation", RequestDigest: strings.Repeat("f", 64)}
		ticket, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
		if err != nil || !ticket.Fenced {
			t.Fatalf("issue before write fault = %+v, %v", ticket, err)
		}
		revisionBefore, _ := grantAuthorityRevision(t, fixture.DB, ref)
		db.failDispatchWrite = true
		err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket)
		db.failDispatchWrite = false
		if err == nil {
			t.Fatal("dispatch write fault was ignored")
		}
		if !strings.Contains(err.Error(), "injected dispatch write fault") {
			t.Fatalf("write fault error = %T %v", err, err)
		}
		if stored := cmdGuardReadDispatch(t, fixture.DB, ref, ticket.ID); stored.Consumed {
			t.Fatal("failed write-fault consume persisted the consumed flag")
		}
		if revisionAfter, _ := grantAuthorityRevision(t, fixture.DB, ref); revisionAfter != revisionBefore {
			t.Fatalf("failed write-fault consume changed revision %d -> %d", revisionBefore, revisionAfter)
		}
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket); err != nil {
			t.Fatalf("ticket was not usable after rollback: %v", err)
		}
	})
}
