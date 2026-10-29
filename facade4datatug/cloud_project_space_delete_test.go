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
	if result != (CloudProjectDeleteResult{PurgePending: false, InvitesRevokePending: true, MembersRemovePending: true}) {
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
		want      int64
	}{
		"held slot is returned":        {count(1), false, 0},
		"consumed slot stays":          {count(1), true, 1},
		"nothing to return":            {count(0), false, 0},
		"owner without a quota record": {nil, false, -1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCloudFixture(t)
			f.seedCloudLifecycle()
			f.seedPro(cloudOwner, f.now.Add(24*time.Hour), tc.allocated)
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
		record.NewKeyWithID("projectQuickSearch", qs.Scope{Audience: "private", Storage: "firestore", SpaceID: cloudSpace, Project: cloudProject}.Key()),
		favorites.Key(),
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
	kept = []*record.Key{other, record.NewKeyWithParentAndID(models4datatug.SharedProjectExtensionKey(cloudSpace), models4datatug.QueryActivityReceiptsCollection, "r1")}
	records = append(records, doc(kept[1]))
	f.set(records...)
	return purged, kept
}

func TestCloudProjectDeletePurgeResumesInBoundedBatches(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	purged, kept := f.seedPurgeRows()
	f.service.lifecycle = &cloudProjectLifecycle{batch: 1, budget: 25}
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
	if err := f.service.ConfigureCloudProjectLifecycle(CloudProjectLifecycleOptions{Invites: invites, Spaces: spaces}); err != nil {
		t.Fatal(err)
	}
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{InvitesRevokePending: true}) || invites.calls != 1 || spaces.calls != 1 {
		t.Fatalf("failing ports = %+v %d %d", result, invites.calls, spaces.calls)
	}
	invites.err, spaces.err = nil, nil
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
	f.service.lifecycle = &cloudProjectLifecycle{batch: cloudPurgeBatch, budget: cloudPurgeBudget, invites: &fakeInviteRevoker{}, spaces: spaces}
	// Unwired: nobody is removed and the Space is not attempted.
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{MembersRemovePending: true}) || spaces.calls != 0 {
		t.Fatalf("unwired = %+v, %d", result, spaces.calls)
	}
	// Failing on the second member: the first stays removed, the rest pending.
	members := &fakeMemberRemover{failOn: second}
	f.service.lifecycle.members = members
	if result := f.mustDelete(cloudOwner); result != (CloudProjectDeleteResult{MembersRemovePending: true}) || spaces.calls != 0 {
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
	if err != nil || result != (CloudProjectDeleteResult{InvitesRevokePending: true}) {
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
		f.service.lifecycle = &cloudProjectLifecycle{batch: 1, budget: cloudPurgeBudget, invites: &fakeInviteRevoker{}, members: &fakeMemberRemover{}, spaces: &fakeSpaceDeleter{}}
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
