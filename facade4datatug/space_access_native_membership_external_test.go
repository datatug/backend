package facade4datatug_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/host4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type spaceAuditFaultDB struct {
	dal.DB
	failAudit      bool
	guardReadOrder bool
}

type spaceAuditFaultTx struct {
	dal.ReadwriteTransaction
	db    *spaceAuditFaultDB
	wrote bool
}

func (db *spaceAuditFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &spaceAuditFaultTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}

func (tx *spaceAuditFaultTx) guardRead() error {
	if tx.db.guardReadOrder && tx.wrote {
		return errors.New("provider read after first write")
	}
	return nil
}

func (tx *spaceAuditFaultTx) markWrote(err error) error {
	if err == nil {
		tx.wrote = true
	}
	return err
}

func (tx *spaceAuditFaultTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.guardRead(); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx *spaceAuditFaultTx) GetMulti(ctx context.Context, rows []record.Record) error {
	if err := tx.guardRead(); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.GetMulti(ctx, rows)
}

func (tx *spaceAuditFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if err := tx.guardRead(); err != nil {
		return nil, err
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

func (tx *spaceAuditFaultTx) Set(ctx context.Context, r record.Record) error {
	if tx.db.failAudit && r.Key().Collection() == "spaceGrantAudit" {
		return errors.New("audit write fault")
	}
	return tx.markWrote(tx.ReadwriteTransaction.Set(ctx, r))
}

func (tx *spaceAuditFaultTx) SetMulti(ctx context.Context, records []record.Record) error {
	return tx.markWrote(tx.ReadwriteTransaction.SetMulti(ctx, records))
}

func (tx *spaceAuditFaultTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	return tx.markWrote(tx.ReadwriteTransaction.Insert(ctx, r, options...))
}

func (tx *spaceAuditFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	return tx.markWrote(tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...))
}

func (tx *spaceAuditFaultTx) Delete(ctx context.Context, key *record.Key) error {
	return tx.markWrote(tx.ReadwriteTransaction.Delete(ctx, key))
}

func (tx *spaceAuditFaultTx) DeleteMulti(ctx context.Context, keys []*record.Key) error {
	return tx.markWrote(tx.ReadwriteTransaction.DeleteMulti(ctx, keys))
}

func nativeContact(t *testing.T, db dal.DB, space, contact string) dal4contactus.ContactEntry {
	t.Helper()
	entry := dal4contactus.NewContactEntry(coretypes.SpaceID(space), contact)
	if err := db.Get(context.Background(), entry.Record); err != nil {
		t.Fatal(err)
	}
	return entry
}

func nativeSpace(t *testing.T, db dal.DB, space string) dbo4spaceus.SpaceEntry {
	t.Helper()
	entry := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(space))
	if err := db.Get(context.Background(), entry.Record); err != nil {
		t.Fatal(err)
	}
	return entry
}

func TestNativeSpaceLegacyBlankEpochPreviewConfirmAndRollback(t *testing.T) {
	db := &spaceAuditFaultDB{DB: sneatcoretesting.NewMemoryDB()}
	fixture := testsupport4datatug.NewProtectedProjectWithDatabase(t, db)
	seedLegacyBlankEpochGrantSpace(t, fixture, "sales")
	ref := grantProjectRef(fixture)
	if got := nativeContact(t, fixture.DB, "sales", testsupport4datatug.OwnerContactID).Data.MembershipGeneration; got != "" {
		t.Fatalf("fixture unexpectedly enrolled owner: %q", got)
	}
	if got := nativeSpace(t, fixture.DB, "sales").Data.LifecycleEpoch; got != "" {
		t.Fatalf("fixture unexpectedly enrolled root: %q", got)
	}
	preview, err := fixture.Service.PreviewSpaceAccess(facade.NewContextWithUserID(context.Background(), testsupport4datatug.OwnerUID), testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
	if err != nil {
		t.Fatal(err)
	}
	// Preview binds the ORIGINAL blank proof and must not prepare/write metadata.
	if got := nativeContact(t, fixture.DB, "sales", testsupport4datatug.OwnerContactID).Data.MembershipGeneration; got != "" {
		t.Fatalf("preview prepared owner membership: %q", got)
	}
	if got := nativeContact(t, fixture.DB, "sales", testsupport4datatug.MemberContactID).Data.MembershipGeneration; got != "" {
		t.Fatalf("preview prepared cohort member membership: %q", got)
	}
	if got := nativeSpace(t, fixture.DB, "sales").Data.LifecycleEpoch; got != "" {
		t.Fatalf("preview prepared root lifecycle epoch: %q", got)
	}
	db.failAudit = true
	db.guardReadOrder = true
	owner := facade.NewContextWithUserID(context.Background(), testsupport4datatug.OwnerUID)
	if _, err = fixture.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "legacy_enroll_rollback"); err == nil {
		t.Fatal("audit write fault did not roll back enrollment")
	}
	if got := nativeContact(t, fixture.DB, "sales", testsupport4datatug.OwnerContactID).Data.MembershipGeneration; got != "" {
		t.Fatalf("rollback persisted owner membership epoch: %q", got)
	}
	if got := nativeContact(t, fixture.DB, "sales", testsupport4datatug.MemberContactID).Data.MembershipGeneration; got != "" {
		t.Fatalf("rollback persisted cohort member membership epoch: %q", got)
	}
	if got := nativeSpace(t, fixture.DB, "sales").Data.LifecycleEpoch; got != "" {
		t.Fatalf("rollback persisted root lifecycle epoch: %q", got)
	}
	revision, stateExists := grantAuthorityRevision(t, fixture.DB, ref)
	if stateExists {
		t.Fatalf("rollback persisted grant authority revision %d", revision)
	}
	probe := &m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: "sales", GrantGeneration: revision + 1, ContactSpaceID: "sales", ContactID: testsupport4datatug.OwnerContactID}
	stored := new(m.SpaceGrantAdmission)
	if err = fixture.DB.Get(context.Background(), m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", probe.Key(), stored)); !record.IsNotFound(err) {
		t.Fatalf("rollback persisted admission: %v %+v", err, stored)
	}
	db.failAudit = false
	result, err := fixture.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "legacy_enroll_confirm")
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != revision+1 {
		t.Fatalf("unchanged preview was not retried against original proof: generation %d", result.Generation)
	}
	ownerContact := nativeContact(t, fixture.DB, "sales", testsupport4datatug.OwnerContactID)
	if !validFixtureEpoch(ownerContact.Data.MembershipGeneration) || !validFixtureEpoch(ownerContact.Data.BindingGeneration) {
		t.Fatalf("confirmation did not enroll contact: %+v", ownerContact.Data)
	}
	root := nativeSpace(t, fixture.DB, "sales")
	if !validFixtureEpoch(root.Data.LifecycleEpoch) {
		t.Fatalf("confirmation did not enroll root: %q", root.Data.LifecycleEpoch)
	}
}

func TestNativeSpaceBlankEpochPreviewInvalidatedByConcurrentProofChange(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedLegacyBlankEpochGrantSpace(t, fixture, "sales")
	ref := grantProjectRef(fixture)
	owner := facade.NewContextWithUserID(context.Background(), testsupport4datatug.OwnerUID)
	preview, err := fixture.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
	if err != nil {
		t.Fatal(err)
	}
	contact := nativeContact(t, fixture.DB, "sales", testsupport4datatug.MemberContactID)
	contact.Data.BindingGeneration = fixtureEpoch("sales", "concurrent_binding")
	if err = fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, contact.Record) }); err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "stale_blank_preview"); err == nil {
		t.Fatal("stale blank-epoch preview was accepted")
	}
	if got := nativeSpace(t, fixture.DB, "sales").Data.LifecycleEpoch; got != "" {
		t.Fatalf("rejected confirmation minted root metadata: %q", got)
	}
}

func TestNativeSpaceMalformedAndNonreciprocalMembershipFailClosed(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	seedGrantSpace(t, fixture, "sales")
	ref := grantProjectRef(fixture)
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "malformed_initial_grant")
	member := facade.NewContextWithUserID(context.Background(), testsupport4datatug.MemberUID)
	contact := nativeContact(t, fixture.DB, "sales", testsupport4datatug.MemberContactID)
	contact.Data.MembershipGeneration = "not_a_canonical_epoch"
	if err := fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, contact.Record) }); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Service.AdmitSpaceAccess(member, testsupport4datatug.MemberUID, ref, "sales"); err == nil {
		t.Fatal("malformed nonempty epoch was accepted")
	}
	contact.Data.MembershipGeneration = fixtureEpoch("sales", "valid_again")
	contact.Data.Roles = []string{"viewer"}
	if err := fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, contact.Record) }); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Service.AdmitSpaceAccess(member, testsupport4datatug.MemberUID, ref, "sales"); err == nil {
		t.Fatal("nonreciprocal membership role was accepted")
	}
}

func TestNativeSpaceSuppressionSurvivesMissingContactEpochsUntilOwnerReadmit(t *testing.T) {
	testsupport4datatug.EnsureNativeContactusComposition()
	fixture := testsupport4datatug.NewProtectedProject(t)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, fixture.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	team := teams[0]
	ref := grantProjectRef(fixture)
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "suppression_initial_grant")
	owner := facade.NewContextWithUserID(context.Background(), testsupport4datatug.OwnerUID)
	member := facade.NewContextWithUserID(context.Background(), testsupport4datatug.MemberUID)
	req := m.SpaceAccessRequest{ProjectRef: ref, Intent: m.SpaceAccessUnlinkContact, ContactRef: &m.SpaceAccessContactRef{SpaceID: team.ID, ContactID: team.MemberContactID}}
	preview, err := fixture.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "suppression_unlink"); err != nil {
		t.Fatal(err)
	}
	contact := nativeContact(t, fixture.DB, team.ID, team.MemberContactID)
	contact.Data.MembershipGeneration = ""
	contact.Data.BindingGeneration = ""
	if err = fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, contact.Record) }); err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Service.AdmitSpaceAccess(member, testsupport4datatug.MemberUID, ref, team.ID); err == nil {
		t.Fatal("metadata repair silently readmitted a suppressed member")
	}
	if err = fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, ref); err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: team.ID, Intent: m.SpaceAccessSetRoles, Roles: []string{"contributor"}}); err == nil {
		t.Fatal("ordinary role edit lifted suppression after epoch loss")
	}
	readmit := m.SpaceAccessRequest{ProjectRef: ref, Intent: m.SpaceAccessReadmitContact, ContactRef: &m.SpaceAccessContactRef{SpaceID: team.ID, ContactID: team.MemberContactID}}
	preview, err = fixture.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, readmit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "suppression_owner_readmit"); err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err != nil {
		t.Fatal("explicit Owner readmit did not restore current access", err)
	}
}

func TestNativeSpaceRootArchiveRestoreInvalidatesAdmissionAndTicket(t *testing.T) {
	testsupport4datatug.EnsureNativeContactusComposition()
	fixture := testsupport4datatug.NewProtectedProject(t)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, fixture.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	team := teams[0]
	ref := grantProjectRef(fixture)
	initial := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "root_lifecycle_grant")
	member := facade.NewContextWithUserID(context.Background(), testsupport4datatug.MemberUID)
	if state, err := fixture.Service.AdmitSpaceAccess(member, testsupport4datatug.MemberUID, ref, team.ID); err != nil || state != "admitted" {
		t.Fatalf("initial explicit admission = %q, %v", state, err)
	}
	oldRootEpoch := rootEpoch(t, fixture, team.ID)
	contact := nativeContact(t, fixture.DB, team.ID, team.MemberContactID)
	oldExpected := m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: team.ID, GrantGeneration: initial.Generation, RootLifecycleEpoch: oldRootEpoch, ProjectLifecycleEpoch: projectLifecycleEpoch(t, fixture), MembershipGeneration: contact.Data.MembershipGeneration, BindingGeneration: contact.Data.BindingGeneration, ContactSpaceID: team.ID, ContactID: contact.ID, State: "admitted"}
	oldKey := oldExpected.Key()
	oldStored := new(m.SpaceGrantAdmission)
	if err := fixture.DB.Get(context.Background(), m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", oldKey, oldStored)); err != nil {
		t.Fatal(err)
	}
	if *oldStored != oldExpected || oldStored.RootLifecycleEpoch != oldRootEpoch {
		t.Fatalf("initial persisted admission = %+v, want %+v", oldStored, oldExpected)
	}
	oldIdentity := oldStored.AdmissionIdentity

	authority := host4datatug.RootSpaceLifecycle()
	ownerCtx := facade.NewContextWithUserID(facade.WithSneatDB(context.Background(), fixture.DB), testsupport4datatug.OwnerUID)
	var before contract4spaceus.RootSpaceLifecycleSnapshot
	err := fixture.DB.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		before, e = authority.ReadRootSpaceLifecycleInSession(ctx, tx, coretypes.SpaceID(team.ID))
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	archived, err := authority.TransitionRootSpaceStatus(ownerCtx, contract4spaceus.RootSpaceStatusTransitionRequest{SpaceID: coretypes.SpaceID(team.ID), TargetStatus: dbmodels.StatusArchived})
	if err != nil {
		t.Fatal(err)
	}
	if archived.LifecycleEpoch == before.LifecycleEpoch {
		t.Fatal("archive did not rotate root lifecycle epoch")
	}
	same, err := authority.TransitionRootSpaceStatus(ownerCtx, contract4spaceus.RootSpaceStatusTransitionRequest{SpaceID: coretypes.SpaceID(team.ID), TargetStatus: dbmodels.StatusArchived})
	if err != nil || same.LifecycleEpoch != archived.LifecycleEpoch {
		t.Fatalf("repeated archive was not a stable no-op: %+v %v", same, err)
	}
	restored, err := authority.TransitionRootSpaceStatus(ownerCtx, contract4spaceus.RootSpaceStatusTransitionRequest{SpaceID: coretypes.SpaceID(team.ID), TargetStatus: dbmodels.StatusActive})
	if err != nil {
		t.Fatal(err)
	}
	if restored.LifecycleEpoch == archived.LifecycleEpoch {
		t.Fatal("restore did not rotate root lifecycle epoch")
	}
	// The readonly fence proves the OLD persisted tuple is denied without the
	// draining read that could legitimately fresh-admit this healthy member.
	if err = fixture.Service.FinalSpaceAccessFence(context.Background(), testsupport4datatug.MemberUID, ref, false); err == nil {
		t.Fatal("old admission survived root archive and restore before any drain")
	}
	stillOld := new(m.SpaceGrantAdmission)
	if err = fixture.DB.Get(context.Background(), m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", oldKey, stillOld)); err != nil {
		t.Fatal(err)
	}
	if stillOld.AdmissionIdentity != oldIdentity || stillOld.RootLifecycleEpoch != oldRootEpoch {
		t.Fatalf("fence read drained or replaced the old admission: %+v", stillOld)
	}
	if state, err := fixture.Service.AdmitSpaceAccess(member, testsupport4datatug.MemberUID, ref, team.ID); err != nil || state != "admitted" {
		t.Fatalf("explicit re-admission after restore = %q, %v", state, err)
	}
	readmitted := new(m.SpaceGrantAdmission)
	if err = fixture.DB.Get(context.Background(), m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", oldKey, readmitted)); err != nil {
		t.Fatal(err)
	}
	if readmitted.RootLifecycleEpoch != restored.LifecycleEpoch || readmitted.AdmissionIdentity == oldIdentity || readmitted.State != "admitted" {
		t.Fatalf("explicit re-admission did not persist the restored root epoch: %+v", readmitted)
	}
	if _, err = fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err != nil {
		t.Fatal("current admission did not authorize after restore", err)
	}

	// This actor's authority is the admitted grantee Space itself, not an
	// independent direct Owner basis that would survive an unrelated root change.
	op := m.SpaceAccessOperation{ActorID: testsupport4datatug.MemberUID, ProjectRef: ref, SourceID: "native_root_source", OperationID: "root_lifecycle_operation", RequestDigest: strings.Repeat("a", 64)}
	ticket, err := fixture.Service.IssueSpaceAccessDispatchTicket(context.Background(), op)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = authority.TransitionRootSpaceStatus(ownerCtx, contract4spaceus.RootSpaceStatusTransitionRequest{SpaceID: coretypes.SpaceID(team.ID), TargetStatus: dbmodels.StatusArchived}); err != nil {
		t.Fatal(err)
	}
	if _, err = authority.TransitionRootSpaceStatus(ownerCtx, contract4spaceus.RootSpaceStatusTransitionRequest{SpaceID: coretypes.SpaceID(team.ID), TargetStatus: dbmodels.StatusActive}); err != nil {
		t.Fatal(err)
	}
	if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(context.Background(), op, ticket); err == nil {
		t.Fatal("dispatch ticket survived root archive->restore without an intermediate read")
	}

	// A current admission still cannot survive loss of the root epoch that it
	// binds. The readonly fence must deny it before any draining read.
	if state, err := fixture.Service.AdmitSpaceAccess(member, testsupport4datatug.MemberUID, ref, team.ID); err != nil || state != "admitted" {
		t.Fatalf("pre-metadata-loss admission = %q, %v", state, err)
	}
	root := nativeSpace(t, fixture.DB, team.ID)
	oldEpoch := root.Data.LifecycleEpoch
	root.Data.LifecycleEpoch = ""
	if err = fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, root.Record) }); err != nil {
		t.Fatal(err)
	}
	if err = fixture.Service.FinalSpaceAccessFence(context.Background(), testsupport4datatug.MemberUID, ref, false); err == nil {
		t.Fatal("lost root lifecycle metadata left an old admission authorized")
	}
	changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "lost_root_metadata_regrant")
	newEpoch := nativeSpace(t, fixture.DB, team.ID).Data.LifecycleEpoch
	if newEpoch == "" || newEpoch == oldEpoch || !validFixtureEpoch(newEpoch) {
		t.Fatalf("legacy root metadata loss did not mint a fresh random epoch: old=%q new=%q", oldEpoch, newEpoch)
	}
}

func validFixtureEpoch(epoch string) bool {
	return m.ValidateProjectLifecycleEpoch(epoch) == nil
}
