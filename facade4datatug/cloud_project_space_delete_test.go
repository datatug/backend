// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

func (f *cloudFixture) projectKey() *record.Key {
	r, _ := models4datatug.NewSharedLinkedProjectRecord(cloudSpace, cloudProject)
	return r.Key()
}

func (f *cloudFixture) basis(user string) InitialProtectedProjectBasis {
	f.t.Helper()
	basis, err := f.service.sharing.inventory.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "acct-"+user)
	if err != nil {
		f.t.Fatalf("CompleteProtectedProjectBasis: %v", err)
	}
	return basis
}

// testLifecycle is the default lifecycle with the given changes.
func testLifecycle(change func(*cloudProjectLifecycle)) *cloudProjectLifecycle {
	lifecycle := defaultCloudProjectLifecycle()
	change(lifecycle)
	return lifecycle
}

func doc(key *record.Key) record.Record {
	return record.NewRecordWithData(key, &map[string]any{"v": 1})
}

// The core removes the project, both sides of every edge, every brief and the
// owner admission, and returns the consumed slot to the owner's quota.
func TestCloudProjectDeleteReleasesAdmissionQuotaEdgesAndBriefs(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	if _, err := f.join(cloudFriend, f.invite(cloudOwner, "contributor")); err != nil {
		t.Fatal(err)
	}
	pending := f.invite(cloudOwner, "viewer")
	// An edge to a contact that no longer exists and to an inactive contact
	// whose own graph lacks the project are dropped without a write.
	insertCloudTestContact(context.Background(), f.db, cloudSpace, "sleepy", "", "Sleepy", emptyProjectLinkage())
	graph := cloneProjectLinkage(f.project(cloudSpace, cloudProject).WithRelatedAndIDs)
	for _, id := range []string{"ghost", "sleepy"} {
		_, _ = graph.ApplyDirectedRelationshipAndID(f.now, cloudOwner, cloudSpace, contract4linkage.RelationshipItemRolesCommand{ItemRef: cloudContactRef(cloudSpace, id).ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{"viewer"}}})
	}
	f.update(f.projectKey(), update.ByFieldPath([]string{"related"}, graph.Related), update.ByFieldPath([]string{"relatedIDs"}, graph.RelatedIDs))
	sleepy, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(cloudSpace, "sleepy"))
	f.update(sleepy.Key(), update.ByFieldPath([]string{"active"}, false))
	if f.ownerAdmission() == nil || f.quota(cloudOwner).Allocated != 1 || f.basis(cloudOwner).Allocated != 1 || f.brief(cloudFriend) == nil {
		t.Fatalf("setup: admission=%+v quota=%+v", f.ownerAdmission(), f.quota(cloudOwner))
	}
	friendContact := f.contact(1)

	result := f.mustDelete(cloudOwner)
	if result != (CloudProjectDeleteResult{InvitesRevokePending: true, MembersRemovePending: true, SpaceDeletePending: true}) {
		t.Fatalf("result = %+v", result)
	}
	if f.exists(f.projectKey()) || f.ownerAdmission() != nil || f.brief(cloudOwner) != nil || f.brief(cloudFriend) != nil {
		t.Fatal("project, admission or a brief survived")
	}
	if f.contactEdge("owner-contact") != nil || f.contactEdge(friendContact) != nil {
		t.Fatal("a contact still points at the project")
	}
	quota := f.quota(cloudOwner)
	if quota.Allocated != 0 || quota.Revision != 3 || f.basis(cloudOwner).Allocated != quota.Allocated {
		t.Fatalf("quota = %+v, basis = %+v", quota, f.basis(cloudOwner))
	}
	deleted := f.receipt("cmd-" + cloudProject).Deleted
	if deleted == nil || deleted.ActorID != cloudOwner || !deleted.DedicatedSpace || !deleted.PurgeDone || deleted.InvitesRevoked || deleted.SpaceDeleted || len(deleted.Users) != 2 || len(deleted.MemberContacts) != 1 || deleted.MemberContacts[0] != friendContact {
		t.Fatalf("deletion mark = %+v", deleted)
	}
	if _, err := f.join(cloudFriend2, pending); !errors.Is(err, ErrCloudProjectUnavailable) {
		t.Fatalf("join of deleted project = %v", err)
	}
	// Deleting again finds the deleted project and has nothing left to do.
	if again := f.mustDelete(cloudOwner); again != result {
		t.Fatalf("repeat = %+v", again)
	}
}

func TestCloudProjectDeleteReturnsAnUnadmittedSlot(t *testing.T) {
	slot := &models4datatug.CloudProjectQuotaSlot{InviteID: "inv9", UserID: cloudFriend, ReservedAt: sharedTestTime}
	for name, tc := range map[string]struct {
		allocated *int64
		consumed  bool
		paid      bool
		want      int64
	}{
		"held slot is returned":        {count(1), false, true, 0},
		"consumed slot stays":          {count(1), true, false, 1},
		"nothing to return":            {count(0), false, true, 0},
		"owner without a quota record": {nil, false, true, -1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCloudFixture(t)
			f.seedCloudLifecycle()
			f.seedPro(cloudOwner, f.now.Add(24*time.Hour), tc.allocated)
			if tc.paid {
				// The held slot is refunded only from immutable paid-create
				// provenance, matching the quota namespace seedPro allocated.
				receipt, _ := models4datatug.NewSharedProjectCreateReceiptRecord(cloudSpace, "cmd-"+cloudProject)
				f.update(receipt.Key(),
					update.ByFieldPath([]string{"payerID"}, "acct-"+cloudOwner),
					update.ByFieldPath([]string{"mode"}, "live"),
					update.ByFieldPath([]string{"product"}, "datatug"))
			}
			updates := []update.Update{update.ByFieldPath([]string{"quotaSlot"}, slot), update.ByFieldPath([]string{"quotaReservations", "inv9"}, &models4datatug.CloudProjectQuotaReservation{UserID: cloudFriend, ReservedAt: sharedTestTime})}
			if tc.consumed {
				updates = append(updates, update.ByFieldPath([]string{"members", "c9"}, &models4datatug.CloudProjectMember{UserID: cloudFriend2, Role: "viewer", Basis: models4datatug.CloudJoinBasisOwnerQuota}))
			}
			f.update(f.projectKey(), updates...)
			f.mustDelete(cloudOwner)
			quota := f.quota(cloudOwner)
			if tc.want < 0 {
				if quota != nil {
					t.Fatalf("quota written: %+v", quota)
				}
				return
			}
			if quota.Allocated != tc.want {
				t.Fatalf("allocated = %d, want %d", quota.Allocated, tc.want)
			}
			if !tc.consumed && f.basis(cloudOwner).Allocated != quota.Allocated {
				t.Fatalf("basis = %+v, quota = %+v", f.basis(cloudOwner), quota)
			}
		})
	}
}

// seedPurgeRows writes one record into each kind of purge target, plus rows
// that must survive: another project's watch change and Business evidence.
func (f *cloudFixture) seedPurgeRows() (purged, kept []*record.Key) {
	f.t.Helper()
	project := f.projectKey()
	detective := models4datatug.NewDetectiveDocumentKey(cloudSpace, cloudProject, "checks", "x").Parent()
	session := record.NewKeyWithParentAndID(models4datatug.SharedProjectExtensionKey(cloudSpace), "sessionProjects", sessionProjectHash(cloudProject))
	favorites, _ := models4datatug.NewFavoritesRecord(cloudOwner, models4datatug.FavoriteProject{StoreID: "firestore", ProjectID: cloudProject, SpaceID: cloudSpace, ProjectAPI: "cloud"})
	purged = []*record.Key{
		record.NewKeyWithParentAndID(project, "queries", "q1"),
		record.NewKeyWithParentAndID(project, models4datatug.ProjectConnectionSavesCollection, "c1"),
		detective,
		record.NewKeyWithParentAndID(detective, models4datatug.DetectiveChecksCollection, "k1"),
		record.NewKeyWithParentAndID(detective, models4datatug.DetectiveChecksCollection, "k2"),
		record.NewKeyWithParentAndID(detective, projectLifecycleCollection, "l1"),
		session,
		record.NewKeyWithParentAndID(session, sessioncontext.Sessions, "s1"),
		record.NewKeyWithParentAndID(watchGlobalRoot(), watchScopesCollection, watchHash([]string{cloudSpace, cloudProject})),
		qs.StateKey(qs.Scope{Audience: "private", Storage: "firestore", SpaceID: cloudSpace, Project: cloudProject}.Key()),
		favorites.Key(),
		// Nested families, and an orphan whose parent document never existed.
		record.NewKeyWithParentAndID(project, "shippingSources", models4datatug.ShippingSourceID),
		shippingKey(cloudSpace, cloudProject, "shippingGenerations", "g1"),
		shippingRevisionKey(cloudSpace, cloudProject, "g1", "shippingRevisions", 1),
		shippingRevisionKey(cloudSpace, cloudProject, "g1", models4datatug.ShippingBlobCollection, 1),
		record.NewKeyWithParentAndID(workActivityParent(cloudSpace, cloudProject, "orphan-item"), models4datatug.WorkActivityCollection, "a1"),
		record.NewKeyWithParentAndID(detective, "watchRunnerCapacity", "dev"),
		record.NewKeyWithParentAndID(detective, models4datatug.DetectiveDemoCollection, "admission"),
		record.NewKeyWithParentAndID(detective, models4datatug.CloudInviteAttemptsCollection, "a1"),
	}
	var records []record.Record
	for _, key := range purged {
		records = append(records, doc(key))
	}
	change := record.NewKeyWithParentAndID(watchGlobalRoot(), watchChangesCollection, "w1")
	other := record.NewKeyWithParentAndID(watchGlobalRoot(), watchChangesCollection, "w2")
	records = append(records,
		record.NewRecordWithData(change, &WatchChange{ID: "w1", SpaceID: cloudSpace, ProjectID: cloudProject, State: "pending"}),
		record.NewRecordWithData(other, &WatchChange{ID: "w2", SpaceID: cloudSpace, ProjectID: "other", State: "pending"}))
	purged = append(purged, change)
	// Sibling projects whose ids extend ours sort before our subtree when paths
	// compare as strings ("-" < "/") and after it when they compare by segment.
	dash, _ := models4datatug.NewSharedProjectRecord(cloudSpace, cloudProject+"-a")
	neighbour, _ := models4datatug.NewSharedProjectRecord(cloudSpace, cloudProject+"-x")
	kept = []*record.Key{other, record.NewKeyWithParentAndID(models4datatug.SharedProjectExtensionKey(cloudSpace), models4datatug.QueryActivityReceiptsCollection, "r1"),
		record.NewKeyWithParentAndID(dash.Key(), "queries", "qa"), record.NewKeyWithParentAndID(neighbour.Key(), "queries", "q1")}
	records = append(records, doc(kept[1]), doc(kept[2]), doc(kept[3]))
	f.set(records...)
	return purged, kept
}

func TestCloudProjectDeletePurgeResumesInBoundedBatches(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	purged, kept := f.seedPurgeRows()
	f.service.lifecycle = testLifecycle(func(l *cloudProjectLifecycle) { l.batch, l.budget = 1, 10 })
	result := f.mustDelete(cloudOwner)
	if !result.PurgePending || f.exists(f.projectKey()) {
		t.Fatalf("first call = %+v", result)
	}
	cursors := map[string]bool{}
	calls := 1
	for ; result.PurgePending; calls++ {
		cursors[f.receipt("cmd-"+cloudProject).Deleted.PurgeCursor] = true
		if calls > 500 {
			t.Fatal("purge does not progress")
		}
		// A partial purge is resumed only by the owner who deleted it, with the title.
		if _, err := f.delete(cloudFriend, cloudTitle); !errors.Is(err, ErrProjectNotFound) {
			t.Fatalf("resume by another user = %v", err)
		}
		if _, err := f.delete(cloudOwner, "wrong"); !errors.Is(err, ErrCloudProjectConfirmTitleMismatch) {
			t.Fatalf("resume with another title = %v", err)
		}
		result = f.mustDelete(cloudOwner)
	}
	if len(cursors) < 3 || calls < 10 {
		t.Fatalf("purge finished in %d calls over cursors %v", calls, cursors)
	}
	for _, key := range purged {
		if f.exists(key) {
			t.Errorf("not purged: %s", key)
		}
	}
	for _, key := range kept {
		if !f.exists(key) {
			t.Errorf("purged: %s", key)
		}
	}
	if !f.receipt("cmd-" + cloudProject).Deleted.PurgeDone {
		t.Fatal("purgeDone not recorded")
	}
	// A resume that cannot read the receipt fails.
	raw, seen, triggered := f.service.db, 0, false
	f.service.db = spaceLifecycleFaultDB{DB: raw, kind: "DBQuery", seen: &seen, triggered: &triggered}
	if _, err := f.delete(cloudOwner, cloudTitle); err == nil || !triggered {
		t.Fatalf("resume without the receipt = %v", err)
	}
}

type fakeInviteRevoker struct {
	err   error
	calls int
}

func (r *fakeInviteRevoker) RevokePendingSpaceInvites(ctx facade.ContextWithUser, spaceID coretypes.SpaceID) (int, error) {
	r.calls++
	if ctx.User().GetUserID() != cloudOwner || spaceID != cloudSpace {
		return 0, fmt.Errorf("unexpected revoke %s %s", ctx.User().GetUserID(), spaceID)
	}
	return 2, r.err
}

type fakeSpaceDeleter struct {
	err   error
	calls int
}

func (d *fakeSpaceDeleter) DeleteCloudProjectSpace(ctx facade.ContextWithUser, spaceID string) error {
	d.calls++
	if ctx.User().GetUserID() != cloudOwner || spaceID != cloudSpace {
		return fmt.Errorf("unexpected Space delete %s %s", ctx.User().GetUserID(), spaceID)
	}
	return d.err
}

func TestCloudProjectDeleteRevokesInvitesAndDeletesTheDedicatedSpace(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	invites, spaces := &fakeInviteRevoker{err: errInjected}, &fakeSpaceDeleter{err: errInjected}
	if err := f.service.ConfigureCloudProjectLifecycle(CloudProjectLifecycleOptions{Invites: invites, Spaces: spaces, Resume: &fakeResumeQueue{}}); err != nil {
		t.Fatal(err)
	}
	// A failed revoke stops the Space steps; they stay pending.
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{InvitesRevokePending: true, SpaceDeletePending: true, ResumeQueued: true}) || invites.calls != 1 || spaces.calls != 0 {
		t.Fatalf("failing revoke = %+v %d %d", result, invites.calls, spaces.calls)
	}
	// A refused delete_space is reported pending.
	invites.err = nil
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{SpaceDeletePending: true, ResumeQueued: true}) || invites.calls != 2 || spaces.calls != 1 {
		t.Fatalf("refused delete_space = %+v %d %d", result, invites.calls, spaces.calls)
	}
	spaces.err = nil
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{SpaceDeleted: true}) || invites.calls != 2 || spaces.calls != 2 {
		t.Fatalf("retry = %+v %d %d", result, invites.calls, spaces.calls)
	}
	deleted := f.receipt("cmd-" + cloudProject).Deleted
	if !deleted.InvitesRevoked || !deleted.SpaceDeleted {
		t.Fatalf("deletion mark = %+v", deleted)
	}
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{SpaceDeleted: true}) || invites.calls != 2 || spaces.calls != 2 {
		t.Fatalf("finished delete repeated a step: %+v %d %d", result, invites.calls, spaces.calls)
	}
}

func TestCloudProjectDeleteKeepsANonDedicatedSpace(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.update(f.projectKey(), update.ByFieldPath([]string{"dedicatedSpace"}, false))
	f.joinedFriend()
	invites, members, spaces := &fakeInviteRevoker{}, &fakeMemberRemover{}, &fakeSpaceDeleter{}
	if err := f.service.ConfigureCloudProjectLifecycle(CloudProjectLifecycleOptions{Invites: invites, Members: members, Spaces: spaces}); err != nil {
		t.Fatal(err)
	}
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{}) || invites.calls != 0 || len(members.removed) != 0 || spaces.calls != 0 {
		t.Fatalf("non-dedicated = %+v %d %v %d", result, invites.calls, members.removed, spaces.calls)
	}
	var nilRevoker *fakeInviteRevoker
	if err := f.service.ConfigureCloudProjectLifecycle(CloudProjectLifecycleOptions{Invites: nilRevoker}); err != nil || f.service.lifecycle.invites != nil || f.service.lifecycle.members != nil || f.service.lifecycle.spaces != nil {
		t.Fatalf("typed-nil ports were bound: %v", err)
	}
}

type fakeMemberRemover struct {
	failOn  string
	removed []string
}

func (m *fakeMemberRemover) RemoveSpaceMember(ctx facade.ContextWithUser, spaceID, contactID string) error {
	if ctx.User().GetUserID() != cloudOwner || spaceID != cloudSpace || contactID == m.failOn {
		return errInjected
	}
	m.removed = append(m.removed, contactID)
	return nil
}

// A dedicated Space's other members are removed through contactus before
// delete_space; an unwired or failing removal keeps the Space and resumes.
func TestCloudProjectDeleteRemovesOtherSpaceMembersFirst(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.joinedFriend()
	f.seedPro(cloudFriend2, f.now.Add(24*time.Hour), nil)
	if _, err := f.join(cloudFriend2, f.invite(cloudOwner, "viewer")); err != nil {
		t.Fatal(err)
	}
	first, second := f.contact(1), f.contact(2)
	if second < first {
		first, second = second, first // Members are removed in contact order.
	}
	spaces := &fakeSpaceDeleter{}
	f.service.lifecycle = testLifecycle(func(l *cloudProjectLifecycle) { l.invites, l.spaces = &fakeInviteRevoker{}, spaces })
	// Unwired: nobody is removed and the Space is not attempted.
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{MembersRemovePending: true, SpaceDeletePending: true}) || spaces.calls != 0 {
		t.Fatalf("unwired = %+v, %d", result, spaces.calls)
	}
	// Failing on the second member: the first stays removed, the rest pending.
	members := &fakeMemberRemover{failOn: second}
	f.service.lifecycle.members = members
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{MembersRemovePending: true, SpaceDeletePending: true}) || spaces.calls != 0 {
		t.Fatalf("failing = %+v, %d", result, spaces.calls)
	}
	if got := f.receipt("cmd-" + cloudProject).Deleted.MemberContacts; len(got) != 1 || got[0] != second {
		t.Fatalf("remaining = %v", got)
	}
	// Resume: only the remaining member is removed, then the Space goes.
	members.failOn = ""
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{SpaceDeleted: true}) || spaces.calls != 1 {
		t.Fatalf("resume = %+v, %d", result, spaces.calls)
	}
	if len(members.removed) != 2 || members.removed[0] != first || members.removed[1] != second {
		t.Fatalf("removed = %v", members.removed)
	}
}

func TestCloudProjectCreateReplayAfterDeleteReportsDeleted(t *testing.T) {
	db, s, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, s)
	result, err := s.DeleteCloudProject(userCtx("actor"), CloudProjectDeleteCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, ConfirmTitle: cloudCommand().Title})
	if err != nil || result != (CloudProjectDeleteResult{InvitesRevokePending: true, SpaceDeletePending: true}) {
		t.Fatalf("delete = %+v, %v", result, err)
	}
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	if recordExists(t, db, projectRecord.Key()) || !recordExists(t, db, cloudSpaceKey(ref.SpaceID)) {
		t.Fatal("delete left the project, or deleted the Space without its port")
	}
	if recordExists(t, db, record.NewKeyWithParentAndID(projectRecord.Key(), "environments", CloudProjectEnvironmentID)) {
		t.Fatal("the purge left the dev environment")
	}
	if _, err := s.CreateCloudProject(context.Background(), cloudCommand()); !errors.Is(err, ErrCloudProjectDeleted) {
		t.Fatalf("replayed create = %v", err)
	}
	if recordExists(t, db, projectRecord.Key()) {
		t.Fatal("replay re-created the project")
	}
}

// spaceLifecycleFaultDB fails the (skip+1)-th call of one kind: Get, Update,
// Delete or Query inside a transaction, or DBGet / DBQuery outside one.
type spaceLifecycleFaultDB struct {
	dal.DB
	kind      string
	skip      int
	seen      *int
	triggered *bool
}

func (db spaceLifecycleFaultDB) fail(kind string) bool {
	if kind != db.kind {
		return false
	}
	*db.seen++
	if *db.seen == db.skip+1 {
		*db.triggered = true
		return true
	}
	return false
}

func (db spaceLifecycleFaultDB) Get(ctx context.Context, r record.Record) error {
	if db.fail("DBGet") {
		return errInjected
	}
	return db.DB.Get(ctx, r)
}

func (db spaceLifecycleFaultDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if db.fail("DBQuery") {
		return nil, errInjected
	}
	return db.DB.ExecuteQueryToRecordsReader(ctx, q)
}

func (db spaceLifecycleFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, spaceLifecycleFaultTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}

type spaceLifecycleFaultTx struct {
	dal.ReadwriteTransaction
	db spaceLifecycleFaultDB
}

func (tx spaceLifecycleFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.db.fail("Get") {
		return errInjected
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx spaceLifecycleFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	if tx.db.fail("Update") {
		return errInjected
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

func (tx spaceLifecycleFaultTx) Delete(ctx context.Context, key *record.Key) error {
	if tx.db.fail("Delete") {
		return errInjected
	}
	return tx.ReadwriteTransaction.Delete(ctx, key)
}

func (tx spaceLifecycleFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if tx.db.fail("Query") {
		return nil, errInjected
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

// Every injected fault either fails the delete with nothing deleted, or, once
// the core has committed, leaves a pending step that a fault-free retry finishes.
func TestCloudProjectLifecycleFaults(t *testing.T) {
	setup := func(t *testing.T) *cloudFixture {
		f := newCloudFixture(t)
		f.seedCloudLifecycle()
		f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
		if _, err := f.join(cloudFriend, f.invite(cloudOwner, "contributor")); err != nil {
			t.Fatal(err)
		}
		f.seedPurgeRows()
		f.service.lifecycle = testLifecycle(func(l *cloudProjectLifecycle) {
			l.batch, l.invites, l.members, l.spaces = 1, &fakeInviteRevoker{}, &fakeMemberRemover{}, &fakeSpaceDeleter{}
		})
		return f
	}
	for _, kind := range []string{"Get", "Update", "Delete", "Query", "DBGet", "DBQuery"} {
		for skip := 0; ; skip++ {
			f := setup(t)
			raw := f.service.db
			seen, triggered := 0, false
			f.service.db = spaceLifecycleFaultDB{DB: raw, kind: kind, skip: skip, seen: &seen, triggered: &triggered}
			result, err := f.delete(cloudOwner, cloudTitle)
			f.service.db = raw
			if !triggered {
				if err != nil || result != (CloudProjectDeleteResult{SpaceDeleted: true}) {
					t.Fatalf("%s: fault-free delete = %+v, %v", kind, result, err)
				}
				break
			}
			if err != nil {
				if !f.exists(f.projectKey()) || f.quota(cloudOwner).Allocated != 1 {
					t.Fatalf("%s #%d: failed delete was not atomic: %v", kind, skip+1, err)
				}
			} else if f.exists(f.projectKey()) {
				t.Fatalf("%s #%d: delete succeeded but the project remains", kind, skip+1)
			}
			if retry := f.mustDelete(cloudOwner); retry != (CloudProjectDeleteResult{SpaceDeleted: true}) {
				t.Fatalf("%s #%d: retry = %+v", kind, skip+1, retry)
			}
			if skip > 1000 {
				t.Fatalf("%s: runaway faults", kind)
			}
		}
	}
	// Archive fails closed on every transactional fault.
	for _, kind := range []string{"Get", "Update"} {
		for skip := 0; ; skip++ {
			f := setup(t)
			raw := f.service.db
			seen, triggered := 0, false
			f.service.db = spaceLifecycleFaultDB{DB: raw, kind: kind, skip: skip, seen: &seen, triggered: &triggered}
			err := f.archive(cloudOwner, true)
			if !triggered {
				break
			}
			if err == nil {
				t.Fatalf("archive %s fault #%d was swallowed", kind, skip+1)
			}
		}
	}
}

// Another project in the dedicated Space keeps it: nothing irreversible runs.
func TestCloudProjectDeleteKeepsASpaceThatServesAnotherProject(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.joinedFriend()
	other, _ := models4datatug.NewSharedProjectRecord(cloudSpace, "other-project")
	f.set(doc(other.Key()))
	invites, members, spaces := &fakeInviteRevoker{}, &fakeMemberRemover{}, &fakeSpaceDeleter{}
	f.service.lifecycle = testLifecycle(func(l *cloudProjectLifecycle) { l.invites, l.members, l.spaces = invites, members, spaces })
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{SpaceKept: true}) || invites.calls != 0 || len(members.removed) != 0 || spaces.calls != 0 {
		t.Fatalf("kept = %+v %d %v %d", result, invites.calls, members.removed, spaces.calls)
	}
}

type fakeResumeQueue struct {
	calls int
	err   error
}

func (q *fakeResumeQueue) EnqueueCloudProjectDeleteResume(_ context.Context, spaceID, projectID string, delay time.Duration) error {
	q.calls++
	if spaceID != cloudSpace || projectID != cloudProject || delay != cloudDeleteResumeDelay {
		return fmt.Errorf("unexpected resume %s %s %v", spaceID, projectID, delay)
	}
	return q.err
}

// A delete runs until its deadline, hands the rest to the resume queue, and
// the queued task finishes it acting as the owner who deleted the project.
func TestCloudProjectDeleteDeadlineEnqueuesAResume(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.seedPurgeRows()
	queue, spaces := &fakeResumeQueue{}, &fakeSpaceDeleter{}
	now := sharedTestTime
	f.service.lifecycle = testLifecycle(func(l *cloudProjectLifecycle) {
		l.batch, l.deadline, l.resume, l.spaces, l.invites = 1, 3*time.Second, queue, spaces, &fakeInviteRevoker{}
		l.clock = func() time.Time { now = now.Add(time.Second); return now }
	})
	result := f.mustDelete(cloudOwner)
	if !result.PurgePending || !result.Pending() || result.InvitesRevokePending || !result.ResumeQueued || queue.calls != 1 || f.receipt("cmd-"+cloudProject).Deleted.Resumes != 1 {
		t.Fatalf("deadline = %+v, resumes = %d", result, queue.calls)
	}
	f.service.lifecycle.deadline = time.Hour
	result, err := f.service.ResumeCloudProjectDelete(context.Background(), cloudSpace, cloudProject)
	if err != nil || result != (CloudProjectDeleteResult{SpaceDeleted: true}) || result.Pending() || queue.calls != 1 {
		t.Fatalf("resume = %+v, %v, %d", result, err, queue.calls)
	}
}

func TestCloudProjectDeleteResumeIsBounded(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	queue := &fakeResumeQueue{}
	spaces := &fakeSpaceDeleter{err: errInjected}
	f.service.lifecycle = testLifecycle(func(l *cloudProjectLifecycle) { l.resume, l.spaces = queue, spaces })
	// An unwired step is not worth a task; a refusing port is, up to the bound.
	f.service.lifecycle.spaces = nil
	if result := f.mustDelete(cloudOwner); !result.SpaceDeletePending || queue.calls != 0 {
		t.Fatalf("unwired = %+v, %d", result, queue.calls)
	}
	f.service.lifecycle.spaces = spaces
	for i := 0; i < cloudDeleteResumes+3; i++ {
		if _, err := f.service.ResumeCloudProjectDelete(context.Background(), cloudSpace, cloudProject); err != nil {
			t.Fatal(err)
		}
	}
	if queue.calls != cloudDeleteResumes {
		t.Fatalf("enqueued %d times, want %d", queue.calls, cloudDeleteResumes)
	}
}

func TestCloudProjectDeleteResumeRefusals(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	for name, tc := range map[string]struct {
		space, project string
		want           error
	}{
		"bad id":       {"bad/id", cloudProject, ErrSharedProjectInvalid},
		"no receipt":   {cloudSpace, "missing", ErrProjectNotFound},
		"live project": {cloudSpace, cloudProject, ErrProjectNotFound},
	} {
		if _, err := f.service.ResumeCloudProjectDelete(context.Background(), tc.space, tc.project); !errors.Is(err, tc.want) {
			t.Errorf("%s = %v", name, err)
		}
	}
	var none *SharedProjectService
	if _, err := none.ResumeCloudProjectDelete(context.Background(), cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Errorf("nil service = %v", err)
	}
	raw, seen, triggered := f.service.db, 0, false
	f.service.db = spaceLifecycleFaultDB{DB: raw, kind: "DBQuery", seen: &seen, triggered: &triggered}
	if _, err := f.service.ResumeCloudProjectDelete(context.Background(), cloudSpace, cloudProject); err == nil {
		t.Error("a resume that cannot read the receipt succeeded")
	}
}

type failingDirectory struct{}

func (failingDirectory) PersonalAccount(context.Context, string) (PersonalAccount, error) {
	return PersonalAccount{}, errInjected
}

func (failingDirectory) ReadPersonalAccount(context.Context, dal.ReadTransaction, string) (PersonalAccount, error) {
	return PersonalAccount{}, errInjected
}

// A held slot needs the owner's payer: an unresolved one fails retryably.
func TestCloudProjectDeleteWithHeldSlotNeedsThePayer(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(1))
	f.update(f.projectKey(), update.ByFieldPath([]string{"quotaSlot"}, &models4datatug.CloudProjectQuotaSlot{InviteID: "inv9", UserID: cloudFriend, ReservedAt: sharedTestTime}))
	f.service.paid.Directory = failingDirectory{}
	if _, err := f.delete(cloudOwner, cloudTitle); !errors.Is(err, ErrSharedProjectUnavailable) || !f.exists(f.projectKey()) || f.quota(cloudOwner).Allocated != 1 {
		t.Fatalf("unresolved payer = %v", err)
	}
}

// The subtree read skips siblings on either side of the subtree, pages past
// them, and leaves the target pending past its skip bound.
func TestCloudSubtreeKeysIsOrderIndependent(t *testing.T) {
	f := newCloudFixture(t)
	root := f.projectKey()
	sibling := func(id string) *record.Key {
		r, _ := models4datatug.NewSharedProjectRecord(cloudSpace, id)
		return record.NewKeyWithParentAndID(r.Key(), "queries", "q")
	}
	ours := record.NewKeyWithParentAndID(root, "queries", "q1")
	records := []record.Record{doc(ours), doc(sibling(cloudProject + "x")), doc(sibling("proj2"))}
	for i := 0; i < cloudSubtreePage+5; i++ {
		records = append(records, doc(sibling(fmt.Sprintf("%s-%03d", cloudProject, i))))
	}
	f.set(records...)
	keys, err := cloudSubtreeKeys(context.Background(), f.db, "queries", root, 10)
	if err != nil || len(keys) != 1 || keys[0].String() != ours.String() {
		t.Fatalf("subtree = %v, %v", keys, err)
	}
	// Past the skip bound the read fails, so the purge keeps the target pending.
	var many []record.Record
	for i := 0; i <= cloudSubtreeMaxSkips; i++ {
		many = append(many, doc(sibling(fmt.Sprintf("%s-b%04d", cloudProject, i))))
	}
	f.set(many...)
	if _, err := cloudSubtreeKeys(context.Background(), f.db, "queries", root, 10); !errors.Is(err, errCloudSubtreeSkips) {
		t.Fatalf("past the skip bound = %v", err)
	}
	f.seedCloudLifecycle()
	if result := f.mustDelete(cloudOwner); !result.PurgePending || !f.exists(ours) {
		t.Fatalf("delete past the skip bound = %+v", result)
	}
}

// A failed enqueue is not counted against the resume bound.
func TestCloudProjectDeleteFailedEnqueueIsNotCounted(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	queue := &fakeResumeQueue{err: errInjected}
	f.service.lifecycle = testLifecycle(func(l *cloudProjectLifecycle) { l.resume, l.spaces = queue, &fakeSpaceDeleter{err: errInjected} })
	if result := f.mustDelete(cloudOwner); !result.SpaceDeletePending || result.ResumeQueued || queue.calls != 1 || f.receipt("cmd-"+cloudProject).Deleted.Resumes != 0 {
		t.Fatalf("failed enqueue = %+v, resumes = %d", result, f.receipt("cmd-"+cloudProject).Deleted.Resumes)
	}
}

// A project added to the Space while the purge ran keeps it too.
type addingRevoker struct{ f *cloudFixture }

func (r addingRevoker) RevokePendingSpaceInvites(facade.ContextWithUser, coretypes.SpaceID) (int, error) {
	other, _ := models4datatug.NewSharedProjectRecord(cloudSpace, "late-project")
	r.f.set(doc(other.Key()))
	return 0, nil
}

func TestCloudProjectDeleteRechecksTheSpaceAfterThePurge(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	spaces := &fakeSpaceDeleter{}
	f.service.lifecycle = testLifecycle(func(l *cloudProjectLifecycle) { l.invites, l.spaces = addingRevoker{f}, spaces })
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{SpaceKept: true}) || spaces.calls != 0 {
		t.Fatalf("late project = %+v, %d", result, spaces.calls)
	}
}

type fixedDirectory struct {
	account PersonalAccount
	err     error
}

func (d fixedDirectory) PersonalAccount(context.Context, string) (PersonalAccount, error) {
	return d.account, d.err
}

func (d fixedDirectory) ReadPersonalAccount(context.Context, dal.ReadTransaction, string) (PersonalAccount, error) {
	return d.account, d.err
}

// An owner without an account has no quota to refund; the delete goes on.
func TestCloudProjectDeleteWithHeldSlotAndNoOwnerAccount(t *testing.T) {
	for name, directory := range map[string]PersonalAccountDirectory{
		"no account":   fixedDirectory{err: ErrPersonalAccountUnavailable},
		"invalid id":   fixedDirectory{account: PersonalAccount{ID: "bad/id", Title: "P"}},
		"no directory": nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newCloudFixture(t)
			f.seedCloudLifecycle()
			f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(1))
			f.update(f.projectKey(), update.ByFieldPath([]string{"quotaSlot"}, &models4datatug.CloudProjectQuotaSlot{InviteID: "inv9", UserID: cloudFriend, ReservedAt: sharedTestTime}))
			f.service.paid.Directory = directory
			f.mustDelete(cloudOwner)
			if f.exists(f.projectKey()) || f.quota(cloudOwner).Allocated != 1 {
				t.Fatal("the delete did not complete, or refunded without a payer")
			}
		})
	}
}

// A held slot refunds the immutable paid-create receipt payer, not the current
// binding of the owner contact or the acting user's current payer. The failing
// directory proves no current-account lookup is attempted.
func TestCloudProjectDeleteUsesImmutableReceiptPayer(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(1))
	f.update(f.projectKey(), update.ByFieldPath([]string{"quotaSlot"}, &models4datatug.CloudProjectQuotaSlot{InviteID: "inv9", UserID: cloudFriend, ReservedAt: sharedTestTime}))
	receipt, _ := models4datatug.NewSharedProjectCreateReceiptRecord(cloudSpace, "cmd-"+cloudProject)
	f.update(receipt.Key(),
		update.ByFieldPath([]string{"payerID"}, "acct-"+cloudOwner),
		update.ByFieldPath([]string{"mode"}, "live"),
		update.ByFieldPath([]string{"product"}, "datatug"))
	f.service.paid.Directory = failingDirectory{}
	f.mustDelete(cloudOwner)
	if f.exists(f.projectKey()) || f.quota(cloudOwner).Allocated != 0 {
		t.Fatal("the immutable receipt payer was not the refund identity")
	}
}

// An immutable owner-contact proof names a contact, never its payer. Without
// an admission or receipt payer the held slot is unprovable and must fail
// closed instead of refunding the contact's CURRENT payer.
func TestCloudProjectDeleteFailsClosedWithoutImmutablePayer(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(1))
	f.update(f.projectKey(), update.ByFieldPath([]string{"quotaSlot"}, &models4datatug.CloudProjectQuotaSlot{InviteID: "inv9", UserID: cloudFriend, ReservedAt: sharedTestTime}))
	receipt, _ := models4datatug.NewSharedProjectCreateReceiptRecord(cloudSpace, "cmd-"+cloudProject)
	f.update(receipt.Key(), update.ByFieldPath([]string{"ownerContact"}, models4datatug.ProjectOwnerContactProof{
		Version: 1, Contact: cloudContactRef(cloudSpace, "owner-contact"), Role: "owner", CatalogVersion: "v1",
	}))
	if _, err := f.delete(cloudOwner, cloudTitle); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("unprovable owner-contact refund = %v", err)
	}
	if !f.exists(f.projectKey()) || f.quota(cloudOwner).Allocated != 1 {
		t.Fatal("a failed-closed refund must not delete the project or release the slot")
	}
}

// A current actor payer is not proof of the original allocation either.
func TestCloudProjectDeleteDoesNotRefundTheActingPayer(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(1))
	f.update(f.projectKey(), update.ByFieldPath([]string{"quotaSlot"}, &models4datatug.CloudProjectQuotaSlot{InviteID: "inv9", UserID: cloudFriend, ReservedAt: sharedTestTime}))
	f.service.paid.Directory = fixedDirectory{account: PersonalAccount{ID: "acct-other"}}
	if _, err := f.delete(cloudOwner, cloudTitle); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("acting-payer refund = %v", err)
	}
	if !f.exists(f.projectKey()) || f.quota(cloudOwner).Allocated != 1 {
		t.Fatal("an unproved refund must not release another account's slot")
	}
}
