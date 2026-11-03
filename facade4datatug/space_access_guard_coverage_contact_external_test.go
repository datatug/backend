package facade4datatug_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// evalGuardFaultDB is a test-only DAL wrapper. It can inject a read or write
// fault for one exact stored collection/id so a black-box test can prove that a
// storage failure rolls the contact/authority transaction back. It deliberately
// lives in this file with a unique name: the existing spaceAuditFaultDB covers
// a different audit-order concern.
type evalGuardFaultDB struct {
	dal.DB
	fault        error
	readArmed    bool
	readAfter    int
	readCollect  string
	readID       string
	writeArmed   bool
	writeCollect string
	writeID      string
	queryArmed   bool
	queryAfter   int
	updateArm    bool
	updCollect   string
	updID        string
}

type evalGuardFaultReadTx struct {
	dal.ReadTransaction
	db *evalGuardFaultDB
}

type evalGuardFaultWriteTx struct {
	dal.ReadwriteTransaction
	db *evalGuardFaultDB
}

func (db *evalGuardFaultDB) evalGuardFault() error {
	if db.fault != nil {
		return db.fault
	}
	return errors.New("eval guard injected storage fault")
}

func (db *evalGuardFaultDB) evalGuardReadFault(key *record.Key) error {
	if !db.readArmed || key == nil {
		return nil
	}
	if db.readCollect != "" && key.Collection() != db.readCollect {
		return nil
	}
	if db.readID != "" && fmt.Sprint(key.ID) != db.readID {
		return nil
	}
	if db.readAfter > 0 {
		db.readAfter--
		return nil
	}
	return db.evalGuardFault()
}

func (db *evalGuardFaultDB) evalGuardWriteFault(key *record.Key) error {
	if !db.writeArmed || key == nil {
		return nil
	}
	if db.writeCollect != "" && key.Collection() != db.writeCollect {
		return nil
	}
	if db.writeID != "" && fmt.Sprint(key.ID) != db.writeID {
		return nil
	}
	return db.evalGuardFault()
}

func (db *evalGuardFaultDB) evalGuardUpdateFault(key *record.Key) error {
	if !db.updateArm || key == nil {
		return nil
	}
	if db.updCollect != "" && key.Collection() != db.updCollect {
		return nil
	}
	if db.updID != "" && fmt.Sprint(key.ID) != db.updID {
		return nil
	}
	return db.evalGuardFault()
}

func (db *evalGuardFaultDB) evalGuardQueryFault() error {
	if !db.queryArmed {
		return nil
	}
	if db.queryAfter > 0 {
		db.queryAfter--
		return nil
	}
	return db.evalGuardFault()
}

func (db *evalGuardFaultDB) evalGuardClear() {
	db.readArmed, db.writeArmed, db.updateArm, db.queryArmed = false, false, false, false
	db.readAfter, db.queryAfter = 0, 0
}

func (db *evalGuardFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &evalGuardFaultWriteTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}

func (db *evalGuardFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, evalGuardFaultReadTx{ReadTransaction: tx, db: db})
	}, options...)
}

func (tx evalGuardFaultReadTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.db.evalGuardReadFault(r.Key()); err != nil {
		return err
	}
	return tx.ReadTransaction.Get(ctx, r)
}

func (tx evalGuardFaultReadTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if err := tx.db.evalGuardQueryFault(); err != nil {
		return nil, err
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

func (tx evalGuardFaultReadTx) GetMulti(ctx context.Context, records []record.Record) error {
	for _, r := range records {
		if err := tx.db.evalGuardReadFault(r.Key()); err != nil {
			return err
		}
	}
	return tx.ReadTransaction.GetMulti(ctx, records)
}

func (tx *evalGuardFaultWriteTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.db.evalGuardReadFault(r.Key()); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx *evalGuardFaultWriteTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if err := tx.db.evalGuardQueryFault(); err != nil {
		return nil, err
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

func (tx *evalGuardFaultWriteTx) GetMulti(ctx context.Context, records []record.Record) error {
	for _, r := range records {
		if err := tx.db.evalGuardReadFault(r.Key()); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.GetMulti(ctx, records)
}

func (tx *evalGuardFaultWriteTx) Set(ctx context.Context, r record.Record) error {
	if err := tx.db.evalGuardWriteFault(r.Key()); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func (tx *evalGuardFaultWriteTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	if err := tx.db.evalGuardUpdateFault(key); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

func evalGuardRequireCode(t *testing.T, err error, code string) {
	t.Helper()
	var access *facade4datatug.SpaceAccessError
	if !errors.As(err, &access) {
		t.Fatalf("expected SpaceAccessError %q, got %T %v", code, err, err)
	}
	if access.Code != code {
		t.Fatalf("expected SpaceAccessError %q, got %q", code, access.Code)
	}
}

func evalGuardRequireIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("expected error %v, got %T %v", target, err, err)
	}
}

func evalGuardOwnerContext() facade.ContextWithUser {
	return facade.NewContextWithUserID(context.Background(), testsupport4datatug.OwnerUID)
}

func evalGuardContactRef(space, contact string) contract4linkage.RelationshipEntityRef {
	return contract4linkage.RelationshipEntityRef{
		SpaceID: coretypes.SpaceID(space),
		ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: contact},
	}
}

func evalGuardProjectEntityRef(ref m.TeamProjectRef) contract4linkage.RelationshipEntityRef {
	return contract4linkage.RelationshipEntityRef{
		SpaceID: coretypes.SpaceID(ref.SpaceID),
		ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: ref.ProjectID},
	}
}

func evalGuardRunReadwrite(t *testing.T, db dal.DB, fn func(ctx context.Context, tx dal.ReadwriteTransaction) error) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), fn); err != nil {
		t.Fatal(err)
	}
}

func evalGuardDeleteRecord(t *testing.T, db dal.DB, r record.Record) {
	t.Helper()
	evalGuardRunReadwrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, r.Key())
	})
}

func evalGuardGetProject(t *testing.T, db dal.DB, ref m.TeamProjectRef) *m.SharedLinkedProject {
	t.Helper()
	r, p := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return p
}

func evalGuardMutateProject(t *testing.T, db dal.DB, ref m.TeamProjectRef, mutate func(*m.SharedLinkedProject)) {
	t.Helper()
	evalGuardRunReadwrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		mutate(p)
		return tx.Set(ctx, r)
	})
}

func evalGuardContactRequest(ref m.TeamProjectRef, intent m.SpaceAccessIntent, space, contact string, roles []string) m.SpaceAccessRequest {
	return m.SpaceAccessRequest{
		ProjectRef: ref,
		Intent:     intent,
		Roles:      roles,
		ContactRef: &m.SpaceAccessContactRef{SpaceID: space, ContactID: contact},
	}
}

func evalGuardChangeContact(t *testing.T, fixture *testsupport4datatug.ProtectedProject, actor, space, contact string, roles []string, operation string) (m.SpaceAccessCommit, error) {
	t.Helper()
	ctx := facade.NewContextWithUserID(context.Background(), actor)
	ref := grantProjectRef(fixture)
	preview, err := fixture.Service.PreviewSpaceAccess(ctx, actor, evalGuardContactRequest(ref, m.SpaceAccessSetContactRoles, space, contact, roles))
	if err != nil {
		return m.SpaceAccessCommit{}, err
	}
	return fixture.Service.CommitSpaceAccess(ctx, actor, ref, preview.PreviewID, operation)
}

func evalGuardMustChangeContact(t *testing.T, fixture *testsupport4datatug.ProtectedProject, actor, space, contact string, roles []string, operation string) m.SpaceAccessCommit {
	t.Helper()
	commit, err := evalGuardChangeContact(t, fixture, actor, space, contact, roles, operation)
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

type evalGuardGrantSlot struct {
	Generation int64 `json:"generation" firestore:"generation"`
	Revoked    bool  `json:"revoked" firestore:"revoked"`
}

type evalGuardGrantState struct {
	Policy   string                        `json:"policy" firestore:"policy"`
	Revision int64                         `json:"revision" firestore:"revision"`
	Slots    map[string]evalGuardGrantSlot `json:"slots" firestore:"slots"`
}

func evalGuardReadState(t *testing.T, db dal.DB, ref m.TeamProjectRef) (*evalGuardGrantState, bool) {
	t.Helper()
	state := new(evalGuardGrantState)
	r := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", "authority", state)
	if err := db.Get(context.Background(), r); err != nil {
		if record.IsNotFound(err) {
			return nil, false
		}
		t.Fatal(err)
	}
	return state, true
}

func evalGuardWriteState(t *testing.T, db dal.DB, ref m.TeamProjectRef, state *evalGuardGrantState) {
	t.Helper()
	r := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", "authority", state)
	evalGuardRunReadwrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	})
}

func evalGuardMutateState(t *testing.T, db dal.DB, ref m.TeamProjectRef, mutate func(*evalGuardGrantState)) *evalGuardGrantState {
	t.Helper()
	state, ok := evalGuardReadState(t, db, ref)
	if !ok {
		state = &evalGuardGrantState{Policy: m.SpaceAccessPolicyVersion, Revision: 1, Slots: map[string]evalGuardGrantSlot{}}
	}
	if state.Slots == nil {
		state.Slots = map[string]evalGuardGrantSlot{}
	}
	mutate(state)
	evalGuardWriteState(t, db, ref, state)
	return state
}

func evalGuardAdmissionKey(ref m.TeamProjectRef, grantee, contactSpace, contact string, generation int64) string {
	probe := m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: grantee, GrantGeneration: generation, ContactSpaceID: contactSpace, ContactID: contact}
	return probe.Key()
}

func evalGuardReadAdmission(t *testing.T, db dal.DB, ref m.TeamProjectRef, key string) (*m.SpaceGrantAdmission, bool) {
	t.Helper()
	stored := new(m.SpaceGrantAdmission)
	r := m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", key, stored)
	if err := db.Get(context.Background(), r); err != nil {
		if record.IsNotFound(err) {
			return nil, false
		}
		t.Fatal(err)
	}
	return stored, true
}

func evalGuardWriteAdmission(t *testing.T, db dal.DB, ref m.TeamProjectRef, key string, admission *m.SpaceGrantAdmission) {
	t.Helper()
	r := m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", key, admission)
	evalGuardRunReadwrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	})
}

func evalGuardRecordExists(t *testing.T, db dal.DB, ref m.TeamProjectRef, collection, id string) bool {
	t.Helper()
	data := map[string]any{}
	r := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, collection, id, &data)
	if err := db.Get(context.Background(), r); err != nil {
		if record.IsNotFound(err) {
			return false
		}
		t.Fatal(err)
	}
	return true
}

func evalGuardFindContactRow(view m.SpaceAccessView, space, contact string) (m.SpaceAccessContact, bool) {
	for _, row := range view.Contacts {
		if row.ContactRef.SpaceID == space && row.ContactRef.ContactID == contact {
			return row, true
		}
	}
	return m.SpaceAccessContact{}, false
}

func evalGuardContactGraph(t *testing.T, db dal.DB, space, contact string) (*contract4linkage.WithRelatedAndIDs, bool) {
	t.Helper()
	r, graph := m.NewProjectContactLinkageRecord(evalGuardContactRef(space, contact))
	if err := db.Get(context.Background(), r); err != nil {
		if record.IsNotFound(err) {
			return nil, false
		}
		t.Fatal(err)
	}
	return graph, true
}

func evalGuardFaultFixture(t *testing.T) (*testsupport4datatug.ProtectedProject, *evalGuardFaultDB) {
	t.Helper()
	db := &evalGuardFaultDB{DB: sneatcoretesting.NewMemoryDB(), fault: errors.New("eval guard injected storage fault")}
	return testsupport4datatug.NewProtectedProjectWithDatabase(t, db), db
}

func evalGuardSuppressedSalesFixture(t *testing.T) *testsupport4datatug.ProtectedProject {
	t.Helper()
	fixture := testsupport4datatug.NewProtectedProject(t)
	return evalGuardSuppressSalesMember(t, fixture)
}

func evalGuardSuppressSalesMember(t *testing.T, fixture *testsupport4datatug.ProtectedProject) *testsupport4datatug.ProtectedProject {
	t.Helper()
	seedGrantSpace(t, fixture, "sales")
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "eval_suppress_grant")
	ref := grantProjectRef(fixture)
	ctx := evalGuardOwnerContext()
	req := evalGuardContactRequest(ref, m.SpaceAccessUnlinkContact, "sales", testsupport4datatug.MemberContactID, nil)
	preview, err := fixture.Service.PreviewSpaceAccess(ctx, testsupport4datatug.OwnerUID, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Service.CommitSpaceAccess(ctx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "eval_suppress_unlink"); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func evalGuardSuppressedSalesFaultFixture(t *testing.T) (*testsupport4datatug.ProtectedProject, *evalGuardFaultDB) {
	t.Helper()
	fixture, db := evalGuardFaultFixture(t)
	return evalGuardSuppressSalesMember(t, fixture), db
}

func evalGuardArchivedCloudSalesFixture(t *testing.T) *testsupport4datatug.ProtectedProject {
	t.Helper()
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"owner"}, m.SpaceAccessSetRoles, "eval_lifecycle_grant")
	ref := grantProjectRef(fixture)
	evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) {
		project.ConnectionCatalog = m.ConnectionCatalogOwn
	})
	ctx := facade.NewContextWithUserID(context.Background(), testsupport4datatug.OwnerUID)
	if err := fixture.Service.SetCloudProjectArchived(ctx, testsupport4datatug.OwnerUID, facade4datatug.CloudProjectArchiveCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Archived: true}); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func evalGuardOrphanSalesFixture(t *testing.T) *testsupport4datatug.ProtectedProject {
	t.Helper()
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "eval_orphan_grant")
	key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "sales"), "ext", "linkage")
	evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, key)
	})
	return fixture
}

func evalGuardPreviewSetRoles(t *testing.T, fixture *testsupport4datatug.ProtectedProject, actor, space string) (m.SpaceAccessPreview, error) {
	t.Helper()
	ref := grantProjectRef(fixture)
	ctx := facade.NewContextWithUserID(context.Background(), actor)
	return fixture.Service.PreviewSpaceAccess(ctx, actor, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: space, Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
}

func TestSpaceAccessGuardCoverageContactPreviewAndCommit(t *testing.T) {
	t.Run("direct contact assignment commits and changes roles", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		commit := evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_contact_assign")
		if commit.GranteeSpaceID != testsupport4datatug.SpaceID || commit.Revision < 1 {
			t.Fatalf("unexpected contact commit %+v", commit)
		}
		view, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, grantProjectRef(fixture))
		if err != nil {
			t.Fatal(err)
		}
		row, ok := evalGuardFindContactRow(view, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
		if !ok || len(row.Roles) != 1 || row.Roles[0] != "viewer" || row.State != "active" {
			t.Fatalf("direct contact projection %+v found=%v", row, ok)
		}
	})

	t.Run("unknown contact is denied", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, "unknown_eval_contact", []string{"viewer"}, "eval_unknown_contact")
		evalGuardRequireCode(t, err, "denied")
	})

	t.Run("missing contact linkage with existing roles is denied", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_missing_linkage_seed")
		contact := evalGuardContactRef(testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
		linkageRecord, _ := m.NewProjectContactLinkageRecord(contact)
		evalGuardDeleteRecord(t, fixture.DB, linkageRecord)
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"contributor"}, "eval_missing_linkage_edit")
		evalGuardRequireCode(t, err, "denied")
	})

	t.Run("archived contact cannot receive a new direct role", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_archived_seed")
		contact := nativeContact(t, fixture.DB, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
		contact.Data.Status = dbmodels.StatusArchived
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, contact.Record)
		})
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"contributor"}, "eval_archived_edit")
		evalGuardRequireCode(t, err, "denied")
	})

	t.Run("nonreciprocal contact graph is a conflict", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_conflict_seed")
		ref := grantProjectRef(fixture)
		projectRef := evalGuardProjectEntityRef(ref)
		contact := nativeContact(t, fixture.DB, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
		if _, err := contact.Data.ApplyDirectedRelationshipAndID(time.Now().UTC(), testsupport4datatug.OwnerUID, coretypes.SpaceID(testsupport4datatug.SpaceID), contract4linkage.RelationshipItemRolesCommand{ItemRef: projectRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesToItem: []string{"contributor"}}}); err != nil {
			t.Fatal(err)
		}
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, contact.Record)
		})
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_conflict_edit")
		evalGuardRequireCode(t, err, "conflict")
	})

	t.Run("cross Space new assignment requires current directory visibility", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		deleteNativeSpaceRoot(t, fixture, "sales")
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, "sales", testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_foreign_directory")
		evalGuardRequireCode(t, err, "denied")
	})

	t.Run("removing the last direct owner is refused", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"owner"}, m.SpaceAccessSetRoles, "eval_recovery_grant")
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.OwnerContactID, []string{"viewer"}, "eval_recovery_remove_owner")
		evalGuardRequireCode(t, err, "recovery_unavailable")
	})

	t.Run("direct owner with inactive principal cannot provide recovery", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"owner"}, "eval_principal_add_owner")
		user := dbo4userus.NewUserEntry(testsupport4datatug.MemberUID)
		if err := fixture.DB.Get(context.Background(), user.Record); err != nil {
			t.Fatal(err)
		}
		user.Data.Status = dbmodels.StatusArchived
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, user.Record)
		})
		_, err := evalGuardChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.OwnerContactID, []string{"viewer"}, "eval_principal_remove_owner")
		evalGuardRequireCode(t, err, "recovery_unavailable")
	})
}

func TestSpaceAccessGuardCoverageContactSuppressionAnchors(t *testing.T) {
	t.Run("corrupt stored suppression row is a conflict", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		state, ok := evalGuardReadState(t, fixture.DB, ref)
		if !ok {
			t.Fatal("suppression did not persist grant authority")
		}
		generation := state.Slots["sales"].Generation
		key := evalGuardAdmissionKey(ref, "sales", "sales", testsupport4datatug.MemberContactID, generation)
		stored, ok := evalGuardReadAdmission(t, fixture.DB, ref, key)
		if !ok || stored.State != "suppressed" {
			t.Fatalf("suppressed admission missing %+v", stored)
		}
		stored.AdmissionIdentity = "tampered-suppression-identity"
		evalGuardWriteAdmission(t, fixture.DB, ref, key, stored)
		_, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessUnlinkContact, "sales", testsupport4datatug.MemberContactID, nil))
		evalGuardRequireCode(t, err, "conflict")
	})

	t.Run("missing current row is anchored through current native proof", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		state, _ := evalGuardReadState(t, fixture.DB, ref)
		generation := state.Slots["sales"].Generation
		key := evalGuardAdmissionKey(ref, "sales", "sales", testsupport4datatug.MemberContactID, generation)
		row := m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", key, new(m.SpaceGrantAdmission))
		evalGuardDeleteRecord(t, fixture.DB, row)
		req := evalGuardContactRequest(ref, m.SpaceAccessUnlinkContact, "sales", testsupport4datatug.MemberContactID, nil)
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "eval_suppress_no_row"); err != nil {
			t.Fatal(err)
		}
		stored, ok := evalGuardReadAdmission(t, fixture.DB, ref, key)
		if !ok || stored.State != "suppressed" || !stored.RefusalAnchorReliable {
			t.Fatalf("current native anchor was not persisted as a reliable refusal: %+v", stored)
		}
	})

	t.Run("missing member proof keeps the refusal but marks the anchor unreliable", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		contact := dal4contactus.NewContactEntry(coretypes.SpaceID("sales"), testsupport4datatug.MemberContactID)
		evalGuardDeleteRecord(t, fixture.DB, contact.Record)
		req := evalGuardContactRequest(ref, m.SpaceAccessUnlinkContact, "sales", testsupport4datatug.MemberContactID, nil)
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "eval_suppress_missing_proof"); err != nil {
			t.Fatal(err)
		}
		state, _ := evalGuardReadState(t, fixture.DB, ref)
		generation := state.Slots["sales"].Generation
		key := evalGuardAdmissionKey(ref, "sales", "sales", testsupport4datatug.MemberContactID, generation)
		stored, ok := evalGuardReadAdmission(t, fixture.DB, ref, key)
		if !ok || stored.State != "suppressed" || stored.RefusalAnchorReliable {
			t.Fatalf("missing proof was not recorded as an unreliable refusal: %+v", stored)
		}
	})

	t.Run("suppression anchor read fault returns the injected error", func(t *testing.T) {
		fixture, db := evalGuardSuppressedSalesFaultFixture(t)
		ref := grantProjectRef(fixture)
		before := evalGuardGetProject(t, fixture.DB, ref)
		db.readArmed, db.readCollect, db.readID = true, "spaceGrantAdmissions", ""
		_, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessUnlinkContact, "sales", testsupport4datatug.MemberContactID, nil))
		evalGuardRequireIs(t, err, db.fault)
		db.evalGuardClear()
		after := evalGuardGetProject(t, fixture.DB, ref)
		if before.LinkageRevision != after.LinkageRevision {
			t.Fatal("failed suppression preview mutated the project graph")
		}
	})

	t.Run("readmission requires a current nonrevoked grant generation", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		evalGuardMutateState(t, fixture.DB, ref, func(state *evalGuardGrantState) {
			slot := state.Slots["sales"]
			slot.Generation = 0
			state.Slots["sales"] = slot
		})
		_, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessReadmitContact, "sales", testsupport4datatug.MemberContactID, nil))
		evalGuardRequireCode(t, err, "denied")
	})

	t.Run("readmission requires the reciprocal native association", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "sales"), "ext", "linkage")
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, key)
		})
		_, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, evalGuardContactRequest(ref, m.SpaceAccessReadmitContact, "sales", testsupport4datatug.MemberContactID, nil))
		evalGuardRequireCode(t, err, "denied")
	})

	t.Run("confirmed readmission persists a current admission", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		req := evalGuardContactRequest(ref, m.SpaceAccessReadmitContact, "sales", testsupport4datatug.MemberContactID, nil)
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "eval_suppress_readmit"); err != nil {
			t.Fatal(err)
		}
		if _, err = fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err != nil {
			t.Fatal("confirmed readmission did not restore inherited access", err)
		}
	})
}

func TestSpaceAccessGuardCoverageContactRollback(t *testing.T) {
	cases := []struct {
		name        string
		arm         func(db *evalGuardFaultDB)
		operationID string
	}{
		{name: "project graph update", operationID: "eval_rollback_project", arm: func(db *evalGuardFaultDB) { db.updateArm, db.updCollect = true, "projects" }},
		{name: "contact graph write", operationID: "eval_rollback_contact", arm: func(db *evalGuardFaultDB) {
			db.writeArmed, db.writeCollect = true, "contacts"
			db.updateArm, db.updCollect = true, "contacts"
		}},
		{name: "authority state write", operationID: "eval_rollback_state", arm: func(db *evalGuardFaultDB) {
			db.writeArmed, db.writeCollect, db.writeID = true, "spaceGrantCommands", "authority"
		}},
		{name: "audit write", operationID: "eval_rollback_audit", arm: func(db *evalGuardFaultDB) { db.writeArmed, db.writeCollect = true, "spaceGrantAudit" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture, db := evalGuardFaultFixture(t)
			ref := grantProjectRef(fixture)
			before := evalGuardGetProject(t, fixture.DB, ref)
			beforeContactGraph, beforeContactGraphOK := evalGuardContactGraph(t, fixture.DB, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
			req := evalGuardContactRequest(ref, m.SpaceAccessSetContactRoles, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"})
			preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, req)
			if err != nil {
				t.Fatal(err)
			}
			tc.arm(db)
			if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, tc.operationID); err == nil {
				t.Fatal("injected write fault was ignored")
			}
			db.evalGuardClear()
			after := evalGuardGetProject(t, fixture.DB, ref)
			if after.LinkageRevision != before.LinkageRevision {
				t.Fatalf("failed contact commit changed project revision %d -> %d", before.LinkageRevision, after.LinkageRevision)
			}
			afterContactGraph, afterContactGraphOK := evalGuardContactGraph(t, fixture.DB, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
			if beforeContactGraphOK != afterContactGraphOK || beforeContactGraphOK && !reflect.DeepEqual(beforeContactGraph, afterContactGraph) {
				t.Fatal("failed contact commit changed the reciprocal contact graph")
			}
			if _, exists := evalGuardReadState(t, fixture.DB, ref); exists {
				t.Fatal("failed contact commit persisted grant authority")
			}
			auditKey := m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID, tc.operationID)
			if evalGuardRecordExists(t, fixture.DB, ref, "spaceGrantAudit", auditKey) {
				t.Fatal("failed contact commit persisted an audit receipt")
			}
			if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, tc.operationID); err != nil {
				t.Fatalf("unchanged preview did not retry after rollback: %v", err)
			}
			if _, exists := evalGuardReadState(t, fixture.DB, ref); !exists {
				t.Fatal("retried contact commit did not persist grant authority")
			}
			if !evalGuardRecordExists(t, fixture.DB, ref, "spaceGrantAudit", auditKey) {
				t.Fatal("retried contact commit did not persist an audit receipt")
			}
		})
	}
}

func TestSpaceAccessGuardCoverageContactReadmitRollback(t *testing.T) {
	fixture, db := evalGuardSuppressedSalesFaultFixture(t)
	ref := grantProjectRef(fixture)
	state, ok := evalGuardReadState(t, fixture.DB, ref)
	if !ok {
		t.Fatal("suppressed fixture has no grant authority")
	}
	generation := state.Slots["sales"].Generation
	key := evalGuardAdmissionKey(ref, "sales", "sales", testsupport4datatug.MemberContactID, generation)
	suppressed, ok := evalGuardReadAdmission(t, fixture.DB, ref, key)
	if !ok || suppressed.State != "suppressed" {
		t.Fatalf("suppressed admission missing %+v", suppressed)
	}
	suppressedIdentity := suppressed.AdmissionIdentity
	suppressedGenerationIndex := suppressed.GenerationIndex
	beforeProject := evalGuardGetProject(t, fixture.DB, ref)
	beforeRevision := state.Revision
	operationID := "eval_readmit_rollback"
	req := evalGuardContactRequest(ref, m.SpaceAccessReadmitContact, "sales", testsupport4datatug.MemberContactID, nil)
	preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, req)
	if err != nil {
		t.Fatal(err)
	}
	db.writeArmed, db.writeCollect = true, "spaceGrantAudit"
	if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, operationID); err == nil {
		t.Fatal("injected readmission audit fault was ignored")
	}
	db.evalGuardClear()
	after, ok := evalGuardReadAdmission(t, fixture.DB, ref, key)
	if !ok || after.State != "suppressed" || after.AdmissionIdentity != suppressedIdentity || after.GenerationIndex != suppressedGenerationIndex {
		t.Fatalf("failed readmission changed the suppressed admission: %+v", after)
	}
	if afterState, exists := evalGuardReadState(t, fixture.DB, ref); !exists || afterState.Revision != beforeRevision {
		t.Fatalf("failed readmission changed authority revision: %+v", afterState)
	}
	if afterProject := evalGuardGetProject(t, fixture.DB, ref); afterProject.LinkageRevision != beforeProject.LinkageRevision {
		t.Fatal("failed readmission changed the project graph")
	}
	if evalGuardRecordExists(t, fixture.DB, ref, "spaceGrantAudit", m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID, operationID)) {
		t.Fatal("failed readmission persisted an audit receipt")
	}
	if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, operationID); err != nil {
		t.Fatalf("unchanged readmission preview did not retry after rollback: %v", err)
	}
	admitted, ok := evalGuardReadAdmission(t, fixture.DB, ref, key)
	if !ok || admitted.State != "admitted" || admitted.GenerationIndex == suppressedGenerationIndex {
		t.Fatalf("retried readmission did not replace the suppressed admission: %+v", admitted)
	}
	if _, err = fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err != nil {
		t.Fatal("retried readmission did not restore inherited access", err)
	}
}

func TestSpaceAccessGuardCoverageEvaluateDerivedRoles(t *testing.T) {
	t.Run("direct and derived roles are unioned", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		// The member holds an independent direct viewer role while the sales
		// Space derives a contributor role, so both bases must be present.
		fixture.LinkMemberAsViewer(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"contributor"}, m.SpaceAccessSetRoles, "eval_union_sales")
		view, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.MemberUID, grantProjectRef(fixture))
		if err != nil {
			t.Fatal(err)
		}
		roles := map[string]bool{}
		for _, role := range view.EffectiveRoles {
			roles[role] = true
		}
		if !roles["viewer"] || !roles["contributor"] || len(roles) != 2 {
			t.Fatalf("direct+derived union %+v", view.EffectiveRoles)
		}
		var direct, space bool
		for _, basis := range view.Bases {
			if basis.Kind == "direct" && len(basis.Roles) > 0 {
				direct = true
			}
			if basis.Kind == "space" && basis.SpaceID == "sales" {
				space = true
			}
		}
		if !direct || !space {
			t.Fatalf("independent bases missing direct=%v space=%v %+v", direct, space, view.Bases)
		}
		// Removing the derived basis leaves the independent direct role.
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", nil, m.SpaceAccessClearRoles, "eval_union_clear")
		view, err = fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.MemberUID, grantProjectRef(fixture))
		if err != nil {
			t.Fatal(err)
		}
		if len(view.EffectiveRoles) != 1 || view.EffectiveRoles[0] != "viewer" {
			t.Fatalf("surviving direct basis %+v", view.EffectiveRoles)
		}
	})

	t.Run("zero roles are denied", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		_, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.MemberUID, grantProjectRef(fixture))
		evalGuardRequireCode(t, err, "denied")
	})

	earlyCases := []struct {
		name   string
		mutate func(project *m.SharedLinkedProject)
	}{
		{name: "private access suppresses derived roles", mutate: func(project *m.SharedLinkedProject) { project.Access = m.AccessPrivate }},
		{name: "github storage suppresses derived roles", mutate: func(project *m.SharedLinkedProject) { project.Storage = m.GithubStoreID }},
		{name: "github binding suppresses derived roles", mutate: func(project *m.SharedLinkedProject) { project.GitHub = &m.GitHubProjectBinding{} }},
		{name: "archived stamp suppresses derived roles", mutate: func(project *m.SharedLinkedProject) { project.Archived = &m.Created{} }},
		{name: "archived status suppresses derived roles", mutate: func(project *m.SharedLinkedProject) { project.Status = "archived" }},
		{name: "deleted status suppresses derived roles", mutate: func(project *m.SharedLinkedProject) { project.Status = "deleted" }},
		{name: "blank project epoch suppresses derived roles", mutate: func(project *m.SharedLinkedProject) { project.ProjectLifecycleEpoch = "" }},
		{name: "malformed project epoch suppresses derived roles", mutate: func(project *m.SharedLinkedProject) { project.ProjectLifecycleEpoch = "not-a-canonical-epoch" }},
	}
	for _, tc := range earlyCases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := testsupport4datatug.NewProtectedProject(t)
			seedGrantSpace(t, fixture, "sales")
			changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "eval_early_grant")
			ref := grantProjectRef(fixture)
			baseline, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, ref)
			if err != nil || len(baseline.EffectiveRoles) != 2 {
				t.Fatalf("baseline union %+v %v", baseline.EffectiveRoles, err)
			}
			evalGuardMutateProject(t, fixture.DB, ref, tc.mutate)
			view, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, ref)
			if err != nil {
				t.Fatal(err)
			}
			if len(view.EffectiveRoles) != 1 || view.EffectiveRoles[0] != "owner" {
				t.Fatalf("derived Space role survived %q: %+v", tc.name, view.EffectiveRoles)
			}
		})
	}

	t.Run("corrupt authority state is a conflict", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "eval_state_conflict_grant")
		evalGuardMutateState(t, fixture.DB, grantProjectRef(fixture), func(state *evalGuardGrantState) { state.Policy = "foreign-policy" })
		_, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, grantProjectRef(fixture))
		evalGuardRequireCode(t, err, "conflict")
	})

	t.Run("malformed project Space map is a conflict", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "eval_map_conflict_grant")
		ref := grantProjectRef(fixture)
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) {
			project.Related["spaceus"]["spaces"]["bad-key"] = &contract4linkage.RelatedItem{}
		})
		_, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, ref)
		evalGuardRequireCode(t, err, "conflict")
	})

	t.Run("oversized project Space map is grant_map_limit", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "eval_map_limit_grant")
		ref := grantProjectRef(fixture)
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) {
			for i := 0; i <= m.SpaceAccessMaxGrants; i++ {
				id := fmt.Sprintf("space%02d", i)
				project.Related["spaceus"]["spaces"][id+"@"+id] = &contract4linkage.RelatedItem{}
			}
		})
		_, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, ref)
		evalGuardRequireCode(t, err, "grant_map_limit")
	})

	t.Run("direct role skip on archived, missing contact and missing principal", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_direct_skip_seed")
		ref := grantProjectRef(fixture)
		contact := nativeContact(t, fixture.DB, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
		contact.Data.Status = dbmodels.StatusArchived
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, contact.Record)
		})
		_, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.MemberUID, ref)
		evalGuardRequireCode(t, err, "denied")

		contact.Data.Status = dbmodels.StatusActive
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, contact.Record)
		})
		user := dbo4userus.NewUserEntry(testsupport4datatug.MemberUID)
		evalGuardDeleteRecord(t, fixture.DB, user.Record)
		_, err = fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.MemberUID, ref)
		evalGuardRequireCode(t, err, "denied")
	})

	t.Run("missing contact record is denied", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_missing_reciprocal_seed")
		contactRecord, _ := m.NewProjectContactLinkageRecord(evalGuardContactRef(testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID))
		evalGuardDeleteRecord(t, fixture.DB, contactRecord)
		_, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.MemberUID, grantProjectRef(fixture))
		evalGuardRequireCode(t, err, "denied")
	})

	t.Run("nonreciprocal reciprocal contact graph is a conflict", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_nonreciprocal_seed")
		ref := grantProjectRef(fixture)
		projectRef := evalGuardProjectEntityRef(ref)
		contact := nativeContact(t, fixture.DB, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
		if _, err := contact.Data.ApplyDirectedRelationshipAndID(time.Now().UTC(), testsupport4datatug.OwnerUID, coretypes.SpaceID(testsupport4datatug.SpaceID), contract4linkage.RelationshipItemRolesCommand{ItemRef: projectRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesToItem: []string{"contributor"}}}); err != nil {
			t.Fatal(err)
		}
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, contact.Record)
		})
		_, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, ref)
		evalGuardRequireCode(t, err, "conflict")
	})

	t.Run("direct contact read fault is returned", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_direct_fault_seed")
		db.readArmed, db.readCollect, db.readID = true, "contacts", testsupport4datatug.MemberContactID
		_, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, grantProjectRef(fixture))
		evalGuardRequireIs(t, err, db.fault)
	})
}

func TestSpaceAccessGuardCoverageEvaluateFunding(t *testing.T) {
	t.Run("oversized active grant slot map is grant_map_limit", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		evalGuardMutateState(t, fixture.DB, grantProjectRef(fixture), func(state *evalGuardGrantState) {
			for i := 0; i <= m.SpaceAccessMaxGrants; i++ {
				state.Slots[fmt.Sprintf("grant%02d", i)] = evalGuardGrantSlot{Generation: 1}
			}
		})
		_, err := evalGuardPreviewSetRoles(t, fixture, testsupport4datatug.OwnerUID, "sales")
		evalGuardRequireCode(t, err, "grant_map_limit")
	})

	t.Run("current Business funding is reported", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		preview, err := evalGuardPreviewSetRoles(t, fixture, testsupport4datatug.OwnerUID, "sales")
		if err != nil {
			t.Fatal(err)
		}
		if preview.PayerKind != "business" {
			t.Fatalf("expected Business funding, got %q", preview.PayerKind)
		}
	})

	t.Run("missing project admission is entitlement_unavailable", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		projectRef := grantProjectRef(fixture)
		admissionRecord, _ := m.NewProjectAdmissionRecord(projectRef.SpaceID, projectRef.ProjectID)
		evalGuardDeleteRecord(t, fixture.DB, admissionRecord)
		_, err := evalGuardPreviewSetRoles(t, fixture, testsupport4datatug.OwnerUID, "sales")
		evalGuardRequireCode(t, err, "entitlement_unavailable")
	})

	t.Run("corrupt admission version is entitlement_unavailable", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		projectRef := grantProjectRef(fixture)
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			admissionRecord, admission := m.NewProjectAdmissionRecord(projectRef.SpaceID, projectRef.ProjectID)
			if err := tx.Get(ctx, admissionRecord); err != nil {
				return err
			}
			// Version 1 is structurally invalid for this contract; write the
			// stored document as a raw map so the typed write validator does not
			// reject the fixture before the read path can fail closed.
			b, err := json.Marshal(admission)
			if err != nil {
				return err
			}
			raw := map[string]any{}
			if err = json.Unmarshal(b, &raw); err != nil {
				return err
			}
			raw["Version"] = 1
			return tx.Set(ctx, record.NewRecordWithData(admissionRecord.Key(), &raw))
		})
		_, err := evalGuardPreviewSetRoles(t, fixture, testsupport4datatug.OwnerUID, "sales")
		evalGuardRequireCode(t, err, "entitlement_unavailable")
	})

	t.Run("cloud admission conflict is entitlement_unavailable", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) { project.ConnectionCatalog = m.ConnectionCatalogOwn })
		_, err := evalGuardPreviewSetRoles(t, fixture, testsupport4datatug.OwnerUID, "sales")
		evalGuardRequireCode(t, err, "entitlement_unavailable")
	})

	t.Run("cloud project without owner admission is entitlement_unavailable", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) { project.ConnectionCatalog = m.ConnectionCatalogOwn })
		admissionRecord, _ := m.NewProjectAdmissionRecord(ref.SpaceID, ref.ProjectID)
		evalGuardDeleteRecord(t, fixture.DB, admissionRecord)
		_, err := evalGuardPreviewSetRoles(t, fixture, testsupport4datatug.OwnerUID, "sales")
		evalGuardRequireCode(t, err, "entitlement_unavailable")
	})
}

func TestSpaceAccessGuardCoverageEvaluateNativeProjectAccess(t *testing.T) {
	t.Run("owner summary succeeds", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "eval_native_success")
		ref := grantProjectRef(fixture)
		if _, err := fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("member without roles is unauthorized", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		ref := grantProjectRef(fixture)
		_, err := fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID)
		evalGuardRequireIs(t, err, facade4datatug.ErrSharedProjectUnauthorized)
	})

	t.Run("cloud owner admission conflict denies dispatch", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		ref := grantProjectRef(fixture)
		evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) { project.ConnectionCatalog = m.ConnectionCatalogOwn })
		op := m.SpaceAccessOperation{ActorID: testsupport4datatug.OwnerUID, ProjectRef: ref, SourceID: "eval_cloud_conflict_source", OperationID: "eval_cloud_conflict", RequestDigest: strings.Repeat("a", 64)}
		_, err := fixture.Service.IssueSpaceAccessDispatchTicket(context.Background(), op)
		evalGuardRequireIs(t, err, facade4datatug.ErrSharedProjectConflict)
	})
}

func TestSpaceAccessGuardCoverageEvaluateLifecycleRoles(t *testing.T) {
	t.Run("derived Owner can restore an archived project", func(t *testing.T) {
		fixture := evalGuardArchivedCloudSalesFixture(t)
		ref := grantProjectRef(fixture)
		ctx := facade.NewContextWithUserID(context.Background(), testsupport4datatug.MemberUID)
		if err := fixture.Service.SetCloudProjectArchived(ctx, testsupport4datatug.MemberUID, facade4datatug.CloudProjectArchiveCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Archived: false}); err != nil {
			t.Fatal(err)
		}
		if project := evalGuardGetProject(t, fixture.DB, ref); project.Archived != nil {
			t.Fatal("restore did not clear the archived stamp")
		}
	})

	corruptions := []struct {
		name    string
		corrupt func(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef)
	}{
		{
			name: "revoked grant slot suppresses derived lifecycle roles",
			corrupt: func(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef) {
				evalGuardMutateState(t, fixture.DB, ref, func(state *evalGuardGrantState) {
					slot := state.Slots["sales"]
					slot.Revoked = true
					state.Slots["sales"] = slot
				})
			},
		},
		{
			name: "foreign authority policy suppresses derived lifecycle roles",
			corrupt: func(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef) {
				evalGuardMutateState(t, fixture.DB, ref, func(state *evalGuardGrantState) { state.Policy = "foreign-policy" })
			},
		},
		{
			name: "missing admission row suppresses derived lifecycle roles",
			corrupt: func(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef) {
				state, _ := evalGuardReadState(t, fixture.DB, ref)
				key := evalGuardAdmissionKey(ref, "sales", "sales", testsupport4datatug.MemberContactID, state.Slots["sales"].Generation)
				row := m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", key, new(m.SpaceGrantAdmission))
				evalGuardDeleteRecord(t, fixture.DB, row)
			},
		},
		{
			name: "tampered admission row suppresses derived lifecycle roles",
			corrupt: func(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef) {
				state, _ := evalGuardReadState(t, fixture.DB, ref)
				key := evalGuardAdmissionKey(ref, "sales", "sales", testsupport4datatug.MemberContactID, state.Slots["sales"].Generation)
				stored, ok := evalGuardReadAdmission(t, fixture.DB, ref, key)
				if !ok {
					t.Fatal("member admission missing")
				}
				stored.AdmissionIdentity = "tampered-lifecycle-identity"
				evalGuardWriteAdmission(t, fixture.DB, ref, key, stored)
			},
		},
		{
			name: "stale admission tuple suppresses derived lifecycle roles",
			corrupt: func(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef) {
				state, _ := evalGuardReadState(t, fixture.DB, ref)
				key := evalGuardAdmissionKey(ref, "sales", "sales", testsupport4datatug.MemberContactID, state.Slots["sales"].Generation)
				stored, ok := evalGuardReadAdmission(t, fixture.DB, ref, key)
				if !ok {
					t.Fatal("member admission missing")
				}
				stored.MembershipGeneration = fixtureEpoch("eval", "stale-membership")
				stored.Seal()
				evalGuardWriteAdmission(t, fixture.DB, ref, key, stored)
			},
		},
		{
			name: "missing reciprocal Space graph suppresses derived lifecycle roles",
			corrupt: func(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef) {
				key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "sales"), "ext", "linkage")
				evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Delete(ctx, key)
				})
			},
		},
		{
			name: "blank root epoch suppresses derived lifecycle roles",
			corrupt: func(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef) {
				root := nativeSpace(t, fixture.DB, "sales")
				root.Data.LifecycleEpoch = ""
				evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, root.Record)
				})
			},
		},
		{
			name: "archived root suppresses derived lifecycle roles",
			corrupt: func(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef) {
				root := nativeSpace(t, fixture.DB, "sales")
				root.Data.Status = dbmodels.StatusArchived
				evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, root.Record)
				})
			},
		},
		{
			name: "malformed project Space map suppresses derived lifecycle roles",
			corrupt: func(t *testing.T, fixture *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef) {
				evalGuardMutateProject(t, fixture.DB, ref, func(project *m.SharedLinkedProject) {
					project.Related["spaceus"]["spaces"]["bad-key"] = &contract4linkage.RelatedItem{}
				})
			},
		},
	}
	for _, tc := range corruptions {
		t.Run(tc.name, func(t *testing.T) {
			fixture := evalGuardArchivedCloudSalesFixture(t)
			ref := grantProjectRef(fixture)
			tc.corrupt(t, fixture, ref)
			ctx := facade.NewContextWithUserID(context.Background(), testsupport4datatug.MemberUID)
			err := fixture.Service.SetCloudProjectArchived(ctx, testsupport4datatug.MemberUID, facade4datatug.CloudProjectArchiveCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Archived: false})
			evalGuardRequireIs(t, err, facade4datatug.ErrProjectNotFound)

			// A direct Owner basis is independent of the suppressed derived basis.
			ownerCtx := evalGuardOwnerContext()
			if err = fixture.Service.SetCloudProjectArchived(ownerCtx, testsupport4datatug.OwnerUID, facade4datatug.CloudProjectArchiveCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Archived: false}); err != nil {
				t.Fatalf("direct Owner restore depended on derived Space evidence: %v", err)
			}
		})
	}
}

func TestSpaceAccessGuardCoverageProjectionContacts(t *testing.T) {
	t.Run("inactive and deleted direct contacts remain unavailable", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_projection_seed")
		ref := grantProjectRef(fixture)
		contact := nativeContact(t, fixture.DB, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
		contact.Data.Status = dbmodels.StatusArchived
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, contact.Record)
		})
		view, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, ref)
		if err != nil {
			t.Fatal(err)
		}
		row, ok := evalGuardFindContactRow(view, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
		if !ok || row.State != "unavailable" || len(row.EffectiveRoles) != 0 {
			t.Fatalf("archived contact row %+v found=%v", row, ok)
		}
		evalGuardDeleteRecord(t, fixture.DB, contact.Record)
		view, err = fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, ref)
		if err != nil {
			t.Fatal(err)
		}
		row, ok = evalGuardFindContactRow(view, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID)
		if !ok || row.State != "unavailable" {
			t.Fatalf("deleted contact row %+v found=%v", row, ok)
		}
	})

	t.Run("foreign direct contact is hidden when directory visibility is lost", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedGrantSpace(t, fixture, "sales")
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, "sales", testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_projection_foreign_seed")
		ref := grantProjectRef(fixture)
		view, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, ref)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := evalGuardFindContactRow(view, "sales", testsupport4datatug.MemberContactID); !ok {
			t.Fatal("visible foreign direct contact was not projected")
		}
		sales := nativeSpace(t, fixture.DB, "sales")
		sales.Data.UserIDs = []string{testsupport4datatug.MemberUID}
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, sales.Record)
		})
		view, err = fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, ref)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := evalGuardFindContactRow(view, "sales", testsupport4datatug.MemberContactID); ok {
			t.Fatal("foreign contact leaked after the actor lost directory visibility")
		}
	})

	t.Run("suppressed contact is projected as readmission_required", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		view, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, grantProjectRef(fixture))
		if err != nil {
			t.Fatal(err)
		}
		row, ok := evalGuardFindContactRow(view, "sales", testsupport4datatug.MemberContactID)
		if !ok {
			t.Fatal("suppressed contact has no readmission selector")
		}
		if row.State != "readmission_required" || row.BlockedReason != "readmission_required" || len(row.Roles) != 0 || len(row.EffectiveRoles) != 0 {
			t.Fatalf("suppressed projection %+v", row)
		}
	})

	t.Run("contact read error is returned by the projection path", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		evalGuardMustChangeContact(t, fixture, testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"}, "eval_projection_fault_seed")
		db.readArmed, db.readCollect, db.readID, db.readAfter = true, "contacts", testsupport4datatug.MemberContactID, 1
		_, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, grantProjectRef(fixture))
		evalGuardRequireIs(t, err, db.fault)
	})

	t.Run("revoked slots are skipped by the suppression projection", func(t *testing.T) {
		fixture := evalGuardSuppressedSalesFixture(t)
		ref := grantProjectRef(fixture)
		evalGuardMutateState(t, fixture.DB, ref, func(state *evalGuardGrantState) {
			slot := state.Slots["sales"]
			slot.Revoked = true
			state.Slots["sales"] = slot
		})
		view, err := fixture.Service.ReadSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, ref)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := evalGuardFindContactRow(view, "sales", testsupport4datatug.MemberContactID); ok {
			t.Fatal("revoked grant slot still produced a suppressed contact row")
		}
	})
}

func TestSpaceAccessGuardCoverageReduceOrphan(t *testing.T) {
	t.Run("positive orphan clear reduces the project graph", func(t *testing.T) {
		fixture := evalGuardOrphanSalesFixture(t)
		ref := grantProjectRef(fixture)
		before := evalGuardGetProject(t, fixture.DB, ref)
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessClearRoles})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "eval_orphan_clear"); err != nil {
			t.Fatal(err)
		}
		after := evalGuardGetProject(t, fixture.DB, ref)
		edge := after.Related["spaceus"]["spaces"]["sales@sales"]
		if edge == nil || !edge.Associated || len(edge.RolesOfItem) != 0 || len(edge.RolesToItem) != 0 {
			t.Fatalf("orphan clear did not reduce roles: %+v", edge)
		}
		if after.LinkageRevision != before.LinkageRevision+1 {
			t.Fatalf("orphan clear linkage revision %d -> %d", before.LinkageRevision, after.LinkageRevision)
		}
		if !evalGuardRecordExists(t, fixture.DB, ref, "spaceGrantAudit", m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID, "eval_orphan_clear")) {
			t.Fatal("orphan clear audit receipt missing")
		}
	})

	t.Run("positive orphan unlink removes the association", func(t *testing.T) {
		fixture := evalGuardOrphanSalesFixture(t)
		ref := grantProjectRef(fixture)
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessUnlink})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "eval_orphan_unlink"); err != nil {
			t.Fatal(err)
		}
		after := evalGuardGetProject(t, fixture.DB, ref)
		if edge := after.Related["spaceus"]["spaces"]["sales@sales"]; edge != nil && edge.Associated {
			t.Fatalf("orphan unlink left the association: %+v", edge)
		}
		state, ok := evalGuardReadState(t, fixture.DB, ref)
		if ok {
			if _, exists := state.Slots["sales"]; exists {
				t.Fatal("orphan unlink left the grant slot")
			}
		}
	})

	t.Run("write failure leaves the orphan graph untouched", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "eval_orphan_fault_grant")
		key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "sales"), "ext", "linkage")
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, key)
		})
		ref := grantProjectRef(fixture)
		before := evalGuardGetProject(t, fixture.DB, ref)
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessClearRoles})
		if err != nil {
			t.Fatal(err)
		}
		db.updateArm, db.updCollect = true, "projects"
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "eval_orphan_write_fault"); err == nil {
			t.Fatal("injected orphan write fault was ignored")
		}
		db.evalGuardClear()
		after := evalGuardGetProject(t, fixture.DB, ref)
		if after.LinkageRevision != before.LinkageRevision {
			t.Fatalf("failed orphan reduce changed linkage revision %d -> %d", before.LinkageRevision, after.LinkageRevision)
		}
		if evalGuardRecordExists(t, fixture.DB, ref, "spaceGrantAudit", m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID, "eval_orphan_write_fault")) {
			t.Fatal("failed orphan reduce persisted an audit receipt")
		}
	})

	t.Run("read failure leaves the orphan graph untouched", func(t *testing.T) {
		fixture, db := evalGuardFaultFixture(t)
		seedGrantSpace(t, fixture, "sales")
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "eval_orphan_read_grant")
		key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "sales"), "ext", "linkage")
		evalGuardRunReadwrite(t, fixture.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, key)
		})
		ref := grantProjectRef(fixture)
		before := evalGuardGetProject(t, fixture.DB, ref)
		preview, err := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessClearRoles})
		if err != nil {
			t.Fatal(err)
		}
		db.readArmed, db.readCollect, db.readAfter = true, "projects", 2
		if _, err = fixture.Service.CommitSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, ref, preview.PreviewID, "eval_orphan_read_fault"); err == nil {
			t.Fatal("injected orphan read fault was ignored")
		}
		db.evalGuardClear()
		after := evalGuardGetProject(t, fixture.DB, ref)
		if after.LinkageRevision != before.LinkageRevision {
			t.Fatalf("failed orphan reduce changed linkage revision %d -> %d", before.LinkageRevision, after.LinkageRevision)
		}
		if evalGuardRecordExists(t, fixture.DB, ref, "spaceGrantAudit", m.SpaceAccessIdentity(testsupport4datatug.OwnerUID, ref.SpaceID, ref.ProjectID, "eval_orphan_read_fault")) {
			t.Fatal("failed orphan reduce persisted an audit receipt")
		}
	})
}
