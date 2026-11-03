package facade4datatug_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	facade4datatug "github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

var errFundGuardInjected = errors.New("fund guard injected storage fault")

const (
	fundGuardSpace   = "sales"
	fundGuardProject = "guard-project"
)

// fundGuardIDs and fundGuardAuthority are inert host ports: these tests never
// create a project through the service, they use the native fixture instead.
type fundGuardIDs struct{}

func (fundGuardIDs) NewID(context.Context) (string, error) { return "fund-guard", nil }

type fundGuardAuthority struct{}

func (fundGuardAuthority) PrepareSharedProjectCreate(context.Context, facade4datatug.SharedProjectCreateBinding) (facade4datatug.PreparedSharedProjectCreate, error) {
	return facade4datatug.PreparedSharedProjectCreate{}, facade4datatug.ErrSharedProjectUnavailable
}

// fundGuardInvites satisfies the sharing port without writing invites; the
// funding tests only need the paid/share-and-join composition to be present.
type fundGuardInvites struct{}

func (fundGuardInvites) CreateMemberInvite(facade.ContextWithUser, facade4datatug.CloudProjectInviteRequest) (facade4datatug.CloudProjectInviteTicket, error) {
	return facade4datatug.CloudProjectInviteTicket{}, facade4datatug.ErrCloudProjectSharingUnavailable
}
func (fundGuardInvites) ReadInvite(context.Context, string, string) (facade4datatug.CloudProjectInviteState, error) {
	return facade4datatug.CloudProjectInviteState{}, facade4datatug.ErrCloudProjectInviteInvalid
}
func (fundGuardInvites) ClaimInvite(facade.ContextWithUser, string, string, string) error {
	return facade4datatug.ErrCloudProjectSharingUnavailable
}
func (fundGuardInvites) LeaveSpace(facade.ContextWithUser, string, string) error {
	return facade4datatug.ErrCloudProjectSharingUnavailable
}

// fundGuardStringIDQueries mirrors the Firestore query reader's refusal of an
// unscoped row prototype so the inventory seed can run on the memory DB.
type fundGuardStringIDQueries struct{ dal.DB }

func (q fundGuardStringIDQueries) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	if structured, ok := query.(dal.StructuredQuery); !ok || structured.IntoRecord().Key().IDKind != reflect.String {
		return nil, errors.New("injected non-string query identity")
	}
	return q.DB.ExecuteQueryToRecordsReader(ctx, query)
}

// fundGuardFaultDB injects one storage fault into a transaction. It is the
// fundGuard equivalent of spaceAuditFaultDB; flags can be enabled after a
// successful preview so the fault is observed only on confirmation.
type fundGuardFaultDB struct {
	dal.DB
	failGetKey           string
	failInsertCollection string
}

type fundGuardFaultReadTx struct {
	dal.ReadTransaction
	db *fundGuardFaultDB
}

func (tx *fundGuardFaultReadTx) Get(ctx context.Context, r record.Record) error {
	if tx.db.failGetKey != "" && r.Key().String() == tx.db.failGetKey {
		return errFundGuardInjected
	}
	return tx.ReadTransaction.Get(ctx, r)
}

type fundGuardFaultWriteTx struct {
	dal.ReadwriteTransaction
	db *fundGuardFaultDB
}

func (tx *fundGuardFaultWriteTx) Get(ctx context.Context, r record.Record) error {
	if tx.db.failGetKey != "" && r.Key().String() == tx.db.failGetKey {
		return errFundGuardInjected
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx *fundGuardFaultWriteTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if tx.db.failInsertCollection != "" && r.Key().Collection() == tx.db.failInsertCollection {
		return errFundGuardInjected
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, options...)
}

func (db *fundGuardFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, &fundGuardFaultReadTx{ReadTransaction: tx, db: db})
	}, options...)
}

func (db *fundGuardFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &fundGuardFaultWriteTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}

// fundGuardSeedQuotaDB seeds the owner's quota immediately after the first
// successful read-only transaction, i.e. after ensureCloudSpaceQuota observed
// a missing quota and before InitializeProtectedProjectQuota runs.
type fundGuardSeedQuotaDB struct {
	dal.DB
	armed bool
	seed  func() error
}

func (db *fundGuardSeedQuotaDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	if err := db.DB.RunReadonlyTransaction(ctx, worker, options...); err != nil {
		return err
	}
	if !db.armed {
		return nil
	}
	db.armed = false
	return db.seed()
}

// fundGuardPlans resolves "acct-<user>" for every user and serves the current
// paid-owner tuple only for users seeded as Pro. A Free payer gets the empty
// ownership tuple, exactly as Paymentus does for a missing owner row.
type fundGuardPlans struct {
	pro  map[string]bool
	errs map[string]error
}

func (p *fundGuardPlans) PersonalAccount(_ context.Context, user string) (facade4datatug.PersonalAccount, error) {
	if err := p.errs[user]; err != nil {
		return facade4datatug.PersonalAccount{}, err
	}
	if user == "" {
		return facade4datatug.PersonalAccount{}, facade4datatug.ErrPersonalAccountUnavailable
	}
	return facade4datatug.PersonalAccount{ID: "acct-" + user, Title: "Personal"}, nil
}
func (p *fundGuardPlans) ReadPersonalAccount(ctx context.Context, _ dal.ReadTransaction, user string) (facade4datatug.PersonalAccount, error) {
	return p.PersonalAccount(ctx, user)
}
func (p *fundGuardPlans) VerifyPersonalOwner(_ context.Context, _ dal.ReadTransaction, actor, payer string) error {
	if payer != "acct-"+actor {
		return facade4datatug.ErrSharedProjectUnauthorized
	}
	return nil
}
func (p *fundGuardPlans) ReadOwner(_ context.Context, _ dal.ReadTransaction, mode, product, payer string) (facade4datatug.PlanOwnerFence, error) {
	if p.pro[payer] {
		return facade4datatug.PlanOwnerFence{Mode: mode, Family: product, AccountID: payer, OwnerSubscriptionID: "sub-" + payer, OwnerGeneration: 1, SubscriptionRevision: 1}, nil
	}
	return facade4datatug.PlanOwnerFence{Mode: mode, Family: product, AccountID: payer}, nil
}

type fundGuardFixture struct {
	t       *testing.T
	db      dal.DB
	base    *testsupport4datatug.ProtectedProject
	service *facade4datatug.SharedProjectService
	plans   *fundGuardPlans
	config  facade4datatug.PlanConfig
	now     time.Time
}

func fundGuardEmptyLinkage() contract4linkage.WithRelatedAndIDs {
	return contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}
}

func fundGuardNewFixture(t *testing.T) *fundGuardFixture {
	t.Helper()
	return fundGuardNewFixtureOnDB(t, sneatcoretesting.NewMemoryDB())
}

func fundGuardNewFixtureOnDB(t *testing.T, db dal.DB) *fundGuardFixture {
	t.Helper()
	return fundGuardNewFixtureWithMemberRole(t, db, "contributor")
}

func fundGuardNewFixtureWithMemberRole(t *testing.T, db dal.DB, memberRole string) *fundGuardFixture {
	t.Helper()
	base := testsupport4datatug.NewProtectedProjectWithDatabase(t, db)
	seedGrantSpace(t, base, fundGuardSpace)
	settings, err := host4datatug.ReadPlanSettings()
	if err != nil {
		t.Fatal(err)
	}
	plans := &fundGuardPlans{pro: map[string]bool{}, errs: map[string]error{}}
	now := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	links := &facade4datatug.PaidProjectOwnerLinksOptions{
		Roles:    facade4datatug.ProjectRoleCatalog{Version: "guard-roles-v1", Roles: []string{"viewer", "contributor", "owner"}, OwnerRole: "owner"},
		Owner:    host4datatug.ProjectContacts(),
		Contacts: host4datatug.ProjectContacts(),
	}
	service, err := facade4datatug.NewPaidSharedProjectService(db, fundGuardIDs{}, fundGuardAuthority{}, func() time.Time { return now }, facade4datatug.PaidSharedProjectOptions{
		Version: "guard-payments-v1", Mode: "live", Product: "datatug", Config: settings.Config,
		Directory: plans, Personal: plans, Owner: plans, ContactLinks: links,
		RootLifecycle: host4datatug.RootSpaceLifecycle(),
	})
	if err != nil {
		t.Fatal(err)
	}
	fundGuardEnableSharing(t, db, service)
	f := &fundGuardFixture{t: t, db: db, base: base, service: service, plans: plans, config: settings.Config, now: now}
	f.seedCloudProject(memberRole)
	return f
}

func fundGuardEnableSharing(t *testing.T, db dal.DB, service *facade4datatug.SharedProjectService) {
	t.Helper()
	if err := service.EnableCloudProjectSharing(facade4datatug.CloudProjectSharingOptions{
		Invites: fundGuardInvites{}, AppOrigin: "https://datatug.app", InventoryQuery: fundGuardStringIDQueries{DB: db},
	}); err != nil {
		t.Fatal(err)
	}
}

// seedCloudProject stores a managed cloud project in the fixture's canonical
// business Space with genuine reciprocal contact role edges.
func (f *fundGuardFixture) seedCloudProject(memberRole string) {
	f.t.Helper()
	ownerContact := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(fundGuardSpace), ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: testsupport4datatug.OwnerContactID}}
	projectItem := contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: fundGuardProject}
	projectGraph := fundGuardEmptyLinkage()
	_, _ = projectGraph.ApplyDirectedRelationshipAndID(f.now, testsupport4datatug.OwnerUID, coretypes.SpaceID(fundGuardSpace), contract4linkage.RelationshipItemRolesCommand{ItemRef: ownerContact.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{"owner"}}})
	_, _ = projectGraph.ApplyDirectedRelationshipAndID(f.now, testsupport4datatug.MemberUID, coretypes.SpaceID(fundGuardSpace), contract4linkage.RelationshipItemRolesCommand{ItemRef: contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(fundGuardSpace), ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: testsupport4datatug.MemberContactID}}.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{memberRole}}})
	memberGraph := fundGuardEmptyLinkage()
	_, _ = memberGraph.ApplyDirectedRelationshipAndID(f.now, testsupport4datatug.MemberUID, coretypes.SpaceID(fundGuardSpace), contract4linkage.RelationshipItemRolesCommand{ItemRef: projectItem, Add: &contract4linkage.RolesCommand{RolesToItem: []string{memberRole}}})
	ownerGraph := fundGuardEmptyLinkage()
	_, _ = ownerGraph.ApplyDirectedRelationshipAndID(f.now, testsupport4datatug.OwnerUID, coretypes.SpaceID(fundGuardSpace), contract4linkage.RelationshipItemRolesCommand{ItemRef: projectItem, Add: &contract4linkage.RolesCommand{RolesToItem: []string{"owner"}}})
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		pr, project := m.NewSharedLinkedProjectRecord(fundGuardSpace, fundGuardProject)
		project.Title = "Guard project"
		project.Access = m.AccessProtected
		project.Storage = m.FirestoreStoreID
		project.ConnectionCatalog = m.ConnectionCatalogOwn
		project.DedicatedSpace = true
		project.LinkageRevision = 1
		project.Created = &m.Created{At: f.now}
		project.WithRelatedAndIDs = projectGraph
		if err := tx.Insert(ctx, pr); err != nil {
			return err
		}
		ownerKey := dal4contactus.NewContactEntry(coretypes.SpaceID(fundGuardSpace), testsupport4datatug.OwnerContactID).Record.Key()
		if err := tx.Update(ctx, ownerKey, []update.Update{update.ByFieldPath([]string{"related"}, ownerGraph.Related), update.ByFieldPath([]string{"relatedIDs"}, ownerGraph.RelatedIDs)}); err != nil {
			return err
		}
		memberKey := dal4contactus.NewContactEntry(coretypes.SpaceID(fundGuardSpace), testsupport4datatug.MemberContactID).Record.Key()
		return tx.Update(ctx, memberKey, []update.Update{update.ByFieldPath([]string{"related"}, memberGraph.Related), update.ByFieldPath([]string{"relatedIDs"}, memberGraph.RelatedIDs)})
	}); err != nil {
		f.t.Fatal(err)
	}
}

// seedPro makes user a current Pro until tomorrow and, when allocated is not
// nil, stores the owner's protected-project quota at that count.
func (f *fundGuardFixture) seedPro(user string, allocated *int64) {
	f.t.Helper()
	payer := "acct-" + user
	f.plans.pro[payer] = true
	limits := f.config.ProLimits
	paidUntil := f.now.Add(24 * time.Hour)
	plan := m.PlanRecord{V: 1, Plan: "pro", Status: "active", Period: "month", PaidUntil: &paidUntil, Limits: &limits}
	app := m.PlanApplication{V: 1, Mode: "live", Family: "datatug", AccountID: payer, OwnerSubscriptionID: "sub-" + payer, OwnerGeneration: 1, SubscriptionRevision: 1, EffectDigest: "effect", LimitsVersion: "grant-1", LastProSubscriptionID: "sub-" + payer, LastProOwnerGeneration: 1, LastProQuoteKey: "quote", LastProPlanID: "datatug-pro-monthly", LastProPaidServiceProofID: "paid", LastProProtectedProjects: *limits.ProtectedProjects, LastProProtectedProjectUsers: *limits.ProtectedProjectUsers}
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Set(ctx, record.NewRecordWithData(m.NewCurrentPlanKey(payer), &plan)); err != nil {
			return err
		}
		if err := tx.Set(ctx, record.NewRecordWithData(m.NewPlanApplicationKey("live", "datatug", payer), &app)); err != nil {
			return err
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	if allocated != nil {
		f.writeQuota(*allocated, 1)
	}
}

func (f *fundGuardFixture) writeQuota(allocated, revision int64) {
	f.t.Helper()
	r, q := m.NewProtectedProjectQuotaRecord("live", "datatug", "acct-"+testsupport4datatug.OwnerUID)
	*q = m.ProtectedProjectQuota{Version: 1, Mode: "live", Product: "datatug", PayerID: "acct-" + testsupport4datatug.OwnerUID, BasisDigest: "seeded", Allocated: allocated, Revision: revision}
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fundGuardFixture) writeRawQuota(allocated, revision int64) {
	f.t.Helper()
	r, _ := m.NewProtectedProjectQuotaRecord("live", "datatug", "acct-"+testsupport4datatug.OwnerUID)
	// Version 2 is structurally invalid for the supported quota contract. It
	// bypasses the typed record's Validate so a corrupt stored row can be
	// exercised without weakening the production validator.
	raw := map[string]any{
		"Version": 2, "Mode": "live", "Product": "datatug",
		"PayerID": "acct-" + testsupport4datatug.OwnerUID, "BasisDigest": "seeded",
		"Allocated": allocated, "Revision": revision,
	}
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(r.Key(), &raw))
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fundGuardFixture) ref() m.TeamProjectRef {
	return m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: fundGuardSpace, ProjectID: fundGuardProject}
}

func (f *fundGuardFixture) project() (record.Record, *m.SharedLinkedProject) {
	f.t.Helper()
	r, project := m.NewSharedLinkedProjectRecord(fundGuardSpace, fundGuardProject)
	if err := f.db.Get(context.Background(), r); err != nil {
		f.t.Fatal(err)
	}
	return r, project
}

func (f *fundGuardFixture) updateProject(mutate func(*m.SharedLinkedProject)) {
	f.t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, project := m.NewSharedLinkedProjectRecord(fundGuardSpace, fundGuardProject)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		mutate(project)
		return tx.Set(ctx, r)
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fundGuardFixture) quota() *m.ProtectedProjectQuota {
	f.t.Helper()
	r, q := m.NewProtectedProjectQuotaRecord("live", "datatug", "acct-"+testsupport4datatug.OwnerUID)
	if err := f.db.Get(context.Background(), r); err != nil {
		if record.IsNotFound(err) {
			return nil
		}
		f.t.Fatal(err)
	}
	return q
}

func (f *fundGuardFixture) rawQuota() map[string]any {
	f.t.Helper()
	r, _ := m.NewProtectedProjectQuotaRecord("live", "datatug", "acct-"+testsupport4datatug.OwnerUID)
	raw := map[string]any{}
	if err := f.db.Get(context.Background(), record.NewRecordWithData(r.Key(), &raw)); err != nil {
		if record.IsNotFound(err) {
			return nil
		}
		f.t.Fatal(err)
	}
	return raw
}

func (f *fundGuardFixture) admission() *m.ProjectAdmission {
	f.t.Helper()
	r, a := m.NewProjectAdmissionRecord(fundGuardSpace, fundGuardProject)
	if err := f.db.Get(context.Background(), r); err != nil {
		if record.IsNotFound(err) {
			return nil
		}
		f.t.Fatal(err)
	}
	return a
}

func (f *fundGuardFixture) planAndApp() (m.PlanRecord, m.PlanApplication) {
	f.t.Helper()
	var plan m.PlanRecord
	r := record.NewRecordWithData(m.NewCurrentPlanKey("acct-"+testsupport4datatug.OwnerUID), &plan)
	if err := f.db.Get(context.Background(), r); err != nil {
		f.t.Fatal(err)
	}
	var app m.PlanApplication
	r = record.NewRecordWithData(m.NewPlanApplicationKey("live", "datatug", "acct-"+testsupport4datatug.OwnerUID), &app)
	if err := f.db.Get(context.Background(), r); err != nil {
		f.t.Fatal(err)
	}
	return plan, app
}

func (f *fundGuardFixture) preview(actor, grantee string, roles []string) (m.SpaceAccessPreview, error) {
	return f.service.PreviewSpaceAccess(context.Background(), actor, m.SpaceAccessRequest{ProjectRef: f.ref(), GranteeSpaceID: grantee, Intent: m.SpaceAccessSetRoles, Roles: roles})
}

func (f *fundGuardFixture) commit(actor string, preview m.SpaceAccessPreview, operation string) (m.SpaceAccessCommit, error) {
	ctx := facade.NewContextWithUserID(context.Background(), actor)
	return f.service.CommitSpaceAccess(ctx, actor, f.ref(), preview.PreviewID, operation)
}

func (f *fundGuardFixture) grant(actor, grantee string, roles []string, operation string) m.SpaceAccessCommit {
	f.t.Helper()
	preview, err := f.preview(actor, grantee, roles)
	if err != nil {
		f.t.Fatal(err)
	}
	result, err := f.commit(actor, preview, operation)
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

func fundGuardErrorCode(t *testing.T, err error) string {
	t.Helper()
	var accessErr *facade4datatug.SpaceAccessError
	if !errors.As(err, &accessErr) {
		t.Fatalf("expected a typed space access refusal, got %v", err)
	}
	return accessErr.Code
}

func fundGuardSpaceKey(space string) *record.Key { return record.NewKeyWithID("spaces", space) }

func fundGuardAllocated(n int64) *int64 { return &n }

func (f *fundGuardFixture) deleteSpaceLinkage(space string) {
	f.t.Helper()
	key := record.NewKeyWithParentAndID(fundGuardSpaceKey(space), "ext", "linkage")
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, key)
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fundGuardFixture) writeAuthority(policy string, revision int64) {
	f.t.Helper()
	data := map[string]any{"policy": policy, "revision": revision, "slots": map[string]any{}}
	r := m.NewSpaceAccessRecord(fundGuardSpace, fundGuardProject, "spaceGrantCommands", "authority", &data)
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fundGuardFixture) stateExists() bool {
	f.t.Helper()
	data := map[string]any{}
	r := m.NewSpaceAccessRecord(fundGuardSpace, fundGuardProject, "spaceGrantCommands", "authority", &data)
	if err := f.db.Get(context.Background(), r); err != nil {
		if record.IsNotFound(err) {
			return false
		}
		f.t.Fatal(err)
	}
	return true
}

func (f *fundGuardFixture) addMalformedSpaceAssociation() {
	f.t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, project := m.NewSharedLinkedProjectRecord(fundGuardSpace, fundGuardProject)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		spaces := project.Related["spaceus"]["spaces"]
		if spaces == nil {
			return errors.New("fixture has no Space association to corrupt")
		}
		spaces["not-an-association"] = spaces[fundGuardSpace+"@"+fundGuardSpace]
		return tx.Set(ctx, r)
	}); err != nil {
		f.t.Fatal(err)
	}
}

func TestSpaceAccessGuardCoverageFundingSeedsCompleteInventoryQuota(t *testing.T) {
	f := fundGuardNewFixture(t)
	f.seedPro(testsupport4datatug.OwnerUID, nil)
	planBefore, appBefore := f.planAndApp()
	preview, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
	if err != nil {
		t.Fatal("complete-inventory quota seed refused:", err)
	}
	if preview.PayerKind != "pro" {
		t.Fatalf("preview payer = %q", preview.PayerKind)
	}
	quota := f.quota()
	if quota == nil || quota.Allocated != 0 || quota.Revision != 1 || quota.Mode != "live" || quota.Product != "datatug" || quota.PayerID != "acct-"+testsupport4datatug.OwnerUID || quota.BasisDigest == "" {
		t.Fatalf("seeded quota = %+v", quota)
	}
	if f.admission() != nil {
		t.Fatal("a preview wrote the owner admission")
	}
	result, err := f.commit(testsupport4datatug.OwnerUID, preview, "seed_then_commit")
	if err != nil {
		t.Fatal(err)
	}
	admission := f.admission()
	if admission == nil {
		t.Fatal("confirmation did not write the owner admission")
	}
	if admission.ActorID != testsupport4datatug.OwnerUID || admission.PayerID != "acct-"+testsupport4datatug.OwnerUID || admission.Mode != "live" || admission.Product != "datatug" || admission.SpaceID != fundGuardSpace || admission.ProjectID != fundGuardProject || admission.CommandID != "space_access" || admission.RequestDigest == "" || admission.QuotaRevision != 2 {
		t.Fatalf("owner admission = %+v", admission)
	}
	if result.Generation == 0 || result.Revision == 0 {
		t.Fatalf("commit result = %+v", result)
	}
	quota = f.quota()
	if quota == nil || quota.Allocated != 1 || quota.Revision != 2 || quota.Mode != "live" || quota.Product != "datatug" || quota.PayerID != "acct-"+testsupport4datatug.OwnerUID || quota.BasisDigest == "" {
		t.Fatalf("allocated quota = %+v", quota)
	}
	planAfter, appAfter := f.planAndApp()
	if !reflect.DeepEqual(planBefore, planAfter) || !reflect.DeepEqual(appBefore, appAfter) {
		t.Fatal("funding changed plan or payment provenance")
	}
}

func TestSpaceAccessGuardCoverageFundingRefusesNonCloudProject(t *testing.T) {
	f := fundGuardNewFixture(t)
	f.seedPro(testsupport4datatug.OwnerUID, nil)
	fundGuardEnableSharing(t, f.db, f.base.Service)
	seedGrantSpace(t, f.base, "sales")
	ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: f.base.ProjectID}
	preview, err := f.base.Service.PreviewSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: ref, GranteeSpaceID: "sales", Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
	if err != nil {
		t.Fatal("non-cloud project refused only by the cloud quota guard:", err)
	}
	if preview.PreviewID == "" {
		t.Fatal("non-cloud preview was not produced")
	}
	if f.quota() != nil {
		t.Fatal("non-cloud project triggered a cloud quota seed")
	}
}

func TestSpaceAccessGuardCoverageFundingRefusesWrongAccessAndArchived(t *testing.T) {
	for _, mode := range []string{"private", "archived"} {
		t.Run(mode, func(t *testing.T) {
			f := fundGuardNewFixture(t)
			f.seedPro(testsupport4datatug.OwnerUID, nil)
			f.updateProject(func(project *m.SharedLinkedProject) {
				if mode == "private" {
					project.Access = m.AccessPrivate
					return
				}
				project.Archived = &m.Created{At: f.now}
			})
			_, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
			if code := fundGuardErrorCode(t, err); code != "unsupported_ref" {
				t.Fatalf("refusal code = %q", code)
			}
			if f.quota() != nil || f.admission() != nil {
				t.Fatal("refused cloud quota guard mutated funding")
			}
		})
	}
}

func TestSpaceAccessGuardCoverageFundingRefusesNonOwner(t *testing.T) {
	f := fundGuardNewFixture(t)
	f.seedPro(testsupport4datatug.OwnerUID, nil)
	_, err := f.preview(testsupport4datatug.MemberUID, fundGuardSpace, []string{"viewer"})
	if code := fundGuardErrorCode(t, err); code != "denied" {
		t.Fatalf("non-owner refusal code = %q", code)
	}
	if f.quota() != nil || f.admission() != nil {
		t.Fatal("non-owner refusal mutated funding")
	}
}

func TestSpaceAccessGuardCoverageFundingRefusesPayerQuotaAndBasisFailures(t *testing.T) {
	t.Run("payer_resolution_failure", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		f.plans.errs[testsupport4datatug.OwnerUID] = errFundGuardInjected
		if _, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"}); !errors.Is(err, errFundGuardInjected) {
			t.Fatalf("payer failure = %v", err)
		}
		if f.quota() != nil || f.admission() != nil {
			t.Fatal("payer failure mutated funding")
		}
	})
	t.Run("quota_read_failure", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		f.writeRawQuota(0, 1)
		_, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
		if err == nil {
			t.Fatal("corrupt quota was accepted")
		}
		var accessErr *facade4datatug.SpaceAccessError
		if errors.As(err, &accessErr) {
			if accessErr.Code != "entitlement_unavailable" {
				t.Fatalf("quota read refusal code = %q", accessErr.Code)
			}
		} else if !strings.Contains(err.Error(), "invalid protected project quota") {
			t.Fatalf("quota read refusal = %T %v", err, err)
		}
		if raw := f.rawQuota(); len(raw) == 0 {
			t.Fatal("quota read refusal removed the corrupt quota")
		}
		if f.admission() != nil {
			t.Fatal("quota read refusal wrote an admission")
		}
	})
	t.Run("seed_basis_failure", func(t *testing.T) {
		f := fundGuardNewFixture(t)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, project := m.NewSharedLinkedProjectRecord("missing_guard_space", "orphan_guard_project")
			project.Access = m.AccessProtected
			project.Storage = m.FirestoreStoreID
			project.ConnectionCatalog = m.ConnectionCatalogOwn
			project.LinkageRevision = 1
			project.RelatedIDs = []string{contract4linkage.NoRelatedID}
			return tx.Insert(ctx, r)
		}); err != nil {
			t.Fatal(err)
		}
		_, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
		if code := fundGuardErrorCode(t, err); code != "entitlement_unavailable" {
			t.Fatalf("seed basis refusal code = %q", code)
		}
		if f.quota() != nil || f.admission() != nil {
			t.Fatal("seed basis failure mutated funding")
		}
	})
	t.Run("party_read_failure", func(t *testing.T) {
		faults := &fundGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		f := fundGuardNewFixtureOnDB(t, faults)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		faults.failGetKey = fundGuardSpaceKey(fundGuardSpace).String()
		_, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
		if !errors.Is(err, errFundGuardInjected) && fundGuardErrorCode(t, err) != "entitlement_unavailable" {
			t.Fatalf("party read refusal = %v", err)
		}
		if f.quota() != nil || f.admission() != nil {
			t.Fatal("party read failure mutated funding")
		}
	})
}

func TestSpaceAccessGuardCoverageFundingSeedConflictAndError(t *testing.T) {
	t.Run("conflict_is_idempotent", func(t *testing.T) {
		racing := &fundGuardSeedQuotaDB{DB: sneatcoretesting.NewMemoryDB()}
		f := fundGuardNewFixtureOnDB(t, racing)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		racing.armed = true
		racing.seed = func() error {
			return racing.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, q := m.NewProtectedProjectQuotaRecord("live", "datatug", "acct-"+testsupport4datatug.OwnerUID)
				*q = m.ProtectedProjectQuota{Version: 1, Mode: "live", Product: "datatug", PayerID: "acct-" + testsupport4datatug.OwnerUID, BasisDigest: "seeded", Allocated: 0, Revision: 1}
				return tx.Insert(ctx, r)
			})
		}
		preview, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
		if err != nil {
			t.Fatal("concurrent quota initialization was not treated as idempotent:", err)
		}
		if preview.PreviewID == "" {
			t.Fatal("preview was not produced after the seed conflict")
		}
		if quota := f.quota(); quota == nil || quota.Allocated != 0 || quota.Revision != 1 {
			t.Fatalf("concurrent seed quota = %+v", quota)
		}
		if f.admission() != nil {
			t.Fatal("seed conflict wrote an admission")
		}
	})
	t.Run("other_error_is_unavailable", func(t *testing.T) {
		faults := &fundGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		f := fundGuardNewFixtureOnDB(t, faults)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		faults.failInsertCollection = "protectedProjectQuota"
		_, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
		if code := fundGuardErrorCode(t, err); code != "entitlement_unavailable" {
			t.Fatalf("quota initialization failure code = %q", code)
		}
		if f.quota() != nil || f.admission() != nil {
			t.Fatal("failed quota initialization mutated funding")
		}
	})
}

func TestSpaceAccessGuardCoverageFundingPendingRefusalsAfterPreview(t *testing.T) {
	for _, mode := range []string{"capacity_exceeded", "missing_quota", "quota_read_failure", "payer_resolution_failure", "party_read_failure"} {
		t.Run(mode, func(t *testing.T) {
			var faults *fundGuardFaultDB
			if mode == "party_read_failure" {
				faults = &fundGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
			}
			var f *fundGuardFixture
			if faults != nil {
				f = fundGuardNewFixtureOnDB(t, faults)
			} else {
				f = fundGuardNewFixture(t)
			}
			f.seedPro(testsupport4datatug.OwnerUID, nil)
			preview, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "capacity_exceeded":
				f.writeQuota(5, 2)
			case "missing_quota":
				r, _ := m.NewProtectedProjectQuotaRecord("live", "datatug", "acct-"+testsupport4datatug.OwnerUID)
				if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Delete(ctx, r.Key())
				}); err != nil {
					t.Fatal(err)
				}
			case "quota_read_failure":
				f.writeRawQuota(0, 2)
			case "payer_resolution_failure":
				f.plans.errs[testsupport4datatug.OwnerUID] = errFundGuardInjected
			case "party_read_failure":
				faults.failGetKey = fundGuardSpaceKey(fundGuardSpace).String()
			}
			_, err = f.commit(testsupport4datatug.OwnerUID, preview, "pending_refusal_"+mode)
			if mode == "capacity_exceeded" {
				if code := fundGuardErrorCode(t, err); code != "capacity_exceeded" {
					t.Fatalf("capacity refusal code = %q", code)
				}
			} else if mode == "quota_read_failure" || mode == "party_read_failure" {
				var accessErr *facade4datatug.SpaceAccessError
				switch {
				case errors.As(err, &accessErr):
					if accessErr.Code != "entitlement_unavailable" {
						t.Fatalf("%s refusal code = %q", mode, accessErr.Code)
					}
				case errors.Is(err, errFundGuardInjected),
					err != nil && strings.Contains(err.Error(), "invalid protected project quota"):
				default:
					t.Fatalf("%s refusal = %T %v", mode, err, err)
				}
			} else if code := fundGuardErrorCode(t, err); code != "entitlement_unavailable" {
				t.Fatalf("%s refusal code = %q", mode, code)
			}
			if f.admission() != nil {
				t.Fatal("refused pending funding wrote an admission")
			}
			if mode == "capacity_exceeded" {
				if quota := f.quota(); quota == nil || quota.Allocated != 5 || quota.Revision != 2 {
					t.Fatalf("capacity refusal changed the quota: %+v", quota)
				}
			}
		})
	}
}

func TestSpaceAccessGuardCoverageFundingPendingSharingUnavailable(t *testing.T) {
	f := fundGuardNewFixture(t)
	preview, err := f.base.Service.PreviewSpaceAccess(context.Background(), testsupport4datatug.OwnerUID, m.SpaceAccessRequest{ProjectRef: f.ref(), GranteeSpaceID: fundGuardSpace, Intent: m.SpaceAccessSetRoles, Roles: []string{"viewer"}})
	if err == nil || preview.PreviewID != "" {
		t.Fatalf("sharing-less pending funding = %+v, %v", preview, err)
	}
	if code := fundGuardErrorCode(t, err); code != "entitlement_unavailable" {
		t.Fatalf("sharing-less pending funding code = %q", code)
	}
	if f.quota() != nil || f.admission() != nil {
		t.Fatal("sharing-less pending funding mutated funding")
	}
}

func TestSpaceAccessGuardCoverageFundingSlotClearedWithoutCharge(t *testing.T) {
	f := fundGuardNewFixture(t)
	f.seedPro(testsupport4datatug.OwnerUID, fundGuardAllocated(0))
	f.updateProject(func(project *m.SharedLinkedProject) {
		project.QuotaSlot = &m.CloudProjectQuotaSlot{InviteID: "held-invite", UserID: testsupport4datatug.OwnerUID, ReservedAt: f.now}
	})
	preview, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.commit(testsupport4datatug.OwnerUID, preview, "slot_clear"); err != nil {
		t.Fatal(err)
	}
	if _, project := f.project(); project.QuotaSlot != nil {
		t.Fatalf("confirmation did not release the held slot: %+v", project.QuotaSlot)
	}
	quota := f.quota()
	if quota == nil || quota.Allocated != 0 || quota.Revision != 1 {
		t.Fatalf("slot release charged the quota: %+v", quota)
	}
	admission := f.admission()
	if admission == nil || admission.ActorID != testsupport4datatug.OwnerUID || admission.PayerID != "acct-"+testsupport4datatug.OwnerUID {
		t.Fatalf("slot release admission = %+v", admission)
	}
}

func TestSpaceAccessGuardCoverageFundingReplayDoesNotRecharge(t *testing.T) {
	f := fundGuardNewFixture(t)
	f.seedPro(testsupport4datatug.OwnerUID, nil)
	first, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.commit(testsupport4datatug.OwnerUID, first, "replay_first"); err != nil {
		t.Fatal(err)
	}
	before := f.admission()
	if before == nil {
		t.Fatal("first confirmation wrote no admission")
	}
	second, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.commit(testsupport4datatug.OwnerUID, second, "replay_second"); err != nil {
		t.Fatal(err)
	}
	after := f.admission()
	if after == nil || !reflect.DeepEqual(*before, *after) {
		t.Fatalf("replay rewrote immutable admission: before=%+v after=%+v", before, after)
	}
	if quota := f.quota(); quota == nil || quota.Allocated != 1 || quota.Revision != 2 {
		t.Fatalf("replay charged the quota again: %+v", quota)
	}
}

func TestSpaceAccessGuardCoverageFundingApplyRollback(t *testing.T) {
	t.Run("write_fault", func(t *testing.T) {
		faults := &fundGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		f := fundGuardNewFixtureOnDB(t, faults)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		preview, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
		if err != nil {
			t.Fatal(err)
		}
		faults.failInsertCollection = "projectAdmissions"
		if _, err = f.commit(testsupport4datatug.OwnerUID, preview, "rollback_write"); !errors.Is(err, errFundGuardInjected) {
			t.Fatalf("write fault = %v", err)
		}
		if f.admission() != nil {
			t.Fatal("rolled-back confirmation left an admission")
		}
		if quota := f.quota(); quota == nil || quota.Allocated != 0 || quota.Revision != 1 {
			t.Fatalf("rolled-back confirmation changed quota: %+v", quota)
		}
		if _, project := f.project(); project.QuotaSlot != nil {
			t.Fatalf("rolled-back confirmation changed the project slot: %+v", project.QuotaSlot)
		}
		if f.stateExists() {
			t.Fatal("rolled-back confirmation left the grant authority")
		}
	})
	t.Run("read_fault", func(t *testing.T) {
		faults := &fundGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		f := fundGuardNewFixtureOnDB(t, faults)
		f.seedPro(testsupport4datatug.OwnerUID, nil)
		preview, err := f.preview(testsupport4datatug.OwnerUID, fundGuardSpace, []string{"viewer"})
		if err != nil {
			t.Fatal(err)
		}
		admissionKey, _ := m.NewProjectAdmissionRecord(fundGuardSpace, fundGuardProject)
		faults.failGetKey = admissionKey.Key().String()
		_, err = f.commit(testsupport4datatug.OwnerUID, preview, "rollback_read")
		if code := fundGuardErrorCode(t, err); code != "entitlement_unavailable" {
			t.Fatalf("read fault refusal code = %q", code)
		}
		if f.admission() != nil {
			t.Fatal("read-faulted confirmation left an admission")
		}
		if quota := f.quota(); quota == nil || quota.Allocated != 0 || quota.Revision != 1 {
			t.Fatalf("read-faulted confirmation changed quota: %+v", quota)
		}
	})
}
