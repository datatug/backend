// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/invitus/contract4invitus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// invitus' published revoker satisfies the domain port.
var _ CloudProjectSpaceInviteRevoker = contract4invitus.SpaceInviteRevoker(nil)

const cloudTitle = "My first project"

// seedCloudLifecycle adds what create_cloud_project leaves beyond seedProject:
// the create receipt and the owner's brief.
func (f *cloudFixture) seedCloudLifecycle() {
	f.t.Helper()
	f.seedReceipt(cloudSpace, cloudProject, "cmd-"+cloudProject)
	f.seedBrief(cloudOwner, cloudSpace, cloudProject, "owner")
}

func (f *cloudFixture) seedReceipt(space, project, command string) *record.Key {
	f.t.Helper()
	r, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(space, command)
	*receipt = models4datatug.SharedProjectCreateReceipt{Version: 1, ActorID: cloudOwner, SpaceID: space, CommandID: command, Title: cloudTitle, ProjectID: project, CreatedAt: f.now,
		RequestDigest: models4datatug.SharedProjectCreateDigest(cloudOwner, space, command, cloudTitle)}
	f.set(r)
	return r.Key()
}

func (f *cloudFixture) seedBrief(user, space, project, role string) {
	f.t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		userExtRecord, userExt, exists, err := readProjectIndex(ctx, tx, user)
		if err != nil {
			return err
		}
		return writeProjectBrief(ctx, tx, userExtRecord, userExt, exists, storeIndex{ID: "firestore", Type: "firestore", Title: "DataTug cloud"},
			models4datatug.SpaceProjectBriefKey(space, project), &models4datatug.ProjectBrief{SpaceID: space, ProjectID: project, Role: role, Title: cloudTitle})
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *cloudFixture) set(records ...record.Record) {
	f.t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for _, r := range records {
			if err := tx.Set(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *cloudFixture) update(key *record.Key, updates ...update.Update) {
	f.t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, key, updates)
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *cloudFixture) exists(key *record.Key) bool {
	f.t.Helper()
	return recordExists(f.t, f.db, key)
}

func (f *cloudFixture) brief(user string) *models4datatug.ProjectBrief {
	f.t.Helper()
	r, ext := models4datatug.NewUserExtRecord(user, "datatug")
	if err := f.db.Get(context.Background(), r); err != nil {
		if record.IsNotFound(err) {
			return nil
		}
		f.t.Fatal(err)
	}
	if store := ext.Stores["firestore"]; store != nil {
		return store.Projects[models4datatug.SpaceProjectBriefKey(cloudSpace, cloudProject)]
	}
	return nil
}

func (f *cloudFixture) receipt(command string) *models4datatug.SharedProjectCreateReceipt {
	f.t.Helper()
	r, value := models4datatug.NewSharedProjectCreateReceiptRecord(cloudSpace, command)
	if err := f.db.Get(context.Background(), r); err != nil {
		f.t.Fatal(err)
	}
	return value
}

func (f *cloudFixture) archive(user string, archived bool) error {
	return f.service.SetCloudProjectArchived(context.Background(), user, CloudProjectArchiveCommand{SpaceID: cloudSpace, ProjectID: cloudProject, Archived: archived})
}

func (f *cloudFixture) delete(user, title string) (CloudProjectDeleteResult, error) {
	return f.service.DeleteCloudProject(userCtx(user), CloudProjectDeleteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, ConfirmTitle: title})
}

func (f *cloudFixture) mustDelete(user string) CloudProjectDeleteResult {
	f.t.Helper()
	result, err := f.delete(user, cloudTitle)
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

// joinedFriend admits cloudFriend with their own Pro: no owner quota.
func (f *cloudFixture) joinedFriend() {
	f.t.Helper()
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	if _, err := f.join(cloudFriend, f.invite(cloudOwner, "viewer")); err != nil {
		f.t.Fatal(err)
	}
}

func (f *cloudFixture) contactEdge(contactID string) *contract4linkage.RelatedItem {
	f.t.Helper()
	r, graph := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(cloudSpace, contactID))
	if err := f.db.Get(context.Background(), r); err != nil {
		f.t.Fatal(err)
	}
	item, err := graphItem(*graph, cloudSpace, cloudProjectRef(cloudSpace, cloudProject))
	if err == nil {
		err = graph.Validate()
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return item
}

func TestCloudProjectArchiveAndRestoreFlagsEveryBrief(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.joinedFriend()
	pending := f.invite(cloudOwner, "viewer")
	if err := f.archive(cloudOwner, true); err != nil {
		t.Fatal(err)
	}
	project := f.project(cloudSpace, cloudProject)
	if project.Archived == nil || !project.Archived.At.Equal(dal.NormalizeTime(f.now)) || !f.brief(cloudOwner).Archived || !f.brief(cloudFriend).Archived {
		t.Fatalf("archived = %+v owner=%+v friend=%+v", project.Archived, f.brief(cloudOwner), f.brief(cloudFriend))
	}
	// An actual archive transition advances the opaque project incarnation.
	firstEpoch := project.ProjectLifecycleEpoch
	if firstEpoch == "" {
		t.Fatal("archive did not bind a project lifecycle epoch")
	}
	if len(project.Members) != 1 || project.Invites[pending.InviteID] == nil || f.contactEdge(f.contact(1)) == nil || f.quota(cloudOwner) != nil {
		t.Fatalf("archive changed members, invites, edges or quota: %+v", project.CloudProjectSharing)
	}
	if _, err := f.service.ListSharedProjectQueries(context.Background(), cloudFriend, cloudSpace, cloudProject); err != nil {
		t.Fatalf("member read of archived project = %v", err)
	}
	// Archiving again keeps the first stamp; a join is refused meanwhile.
	f.now = f.now.Add(time.Hour)
	if err := f.archive(cloudOwner, true); err != nil || !f.project(cloudSpace, cloudProject).Archived.At.Equal(dal.NormalizeTime(sharedTestTime)) {
		t.Fatalf("re-archive = %v", err)
	}
	if got := f.project(cloudSpace, cloudProject).ProjectLifecycleEpoch; got != firstEpoch {
		t.Fatalf("repeated archive advanced the lifecycle epoch: %q != %q", got, firstEpoch)
	}
	if _, err := f.join(cloudFriend2, pending); !errors.Is(err, ErrCloudProjectUnavailable) {
		t.Fatalf("join of archived = %v", err)
	}
	if err := f.archive(cloudOwner, false); err != nil {
		t.Fatal(err)
	}
	project = f.project(cloudSpace, cloudProject)
	if project.Archived != nil || f.brief(cloudOwner).Archived || f.brief(cloudFriend).Archived {
		t.Fatal("restore left the project archived")
	}
	restoredEpoch := project.ProjectLifecycleEpoch
	if restoredEpoch == "" || restoredEpoch == firstEpoch {
		t.Fatalf("restore did not advance the lifecycle epoch: %q -> %q", firstEpoch, restoredEpoch)
	}
	// Repeated restore is a no-op and must not advance the incarnation.
	if err := f.archive(cloudOwner, false); err != nil {
		t.Fatal(err)
	}
	if got := f.project(cloudSpace, cloudProject).ProjectLifecycleEpoch; got != restoredEpoch {
		t.Fatalf("repeated restore advanced the lifecycle epoch: %q != %q", got, restoredEpoch)
	}
}

func TestCloudProjectLifecycleRefusals(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	f.joinedFriend()
	before := f.snapshot(f.contact(1))
	for name, err := range map[string]error{
		"archive by member":   f.archive(cloudFriend, true),
		"archive by stranger": f.archive("stranger", true),
		"archive empty actor": f.archive("", true),
		"archive bad ids":     f.service.SetCloudProjectArchived(context.Background(), cloudOwner, CloudProjectArchiveCommand{SpaceID: "bad/id", ProjectID: cloudProject}),
		"archive missing":     f.service.SetCloudProjectArchived(context.Background(), cloudOwner, CloudProjectArchiveCommand{SpaceID: cloudSpace, ProjectID: "missing"}),
	} {
		want := map[string]error{"archive by member": ErrCloudProjectNotOwner, "archive empty actor": ErrSharedProjectUnavailable, "archive bad ids": ErrSharedProjectInvalid}[name]
		if want == nil {
			want = ErrProjectNotFound
		}
		if !errors.Is(err, want) {
			t.Errorf("%s = %v, want %v", name, err, want)
		}
	}
	for name, tc := range map[string]struct {
		user, title string
		want        error
	}{
		"member":         {cloudFriend, cloudTitle, ErrCloudProjectNotOwner},
		"stranger":       {"stranger", cloudTitle, ErrProjectNotFound},
		"title mismatch": {cloudOwner, "My first project?", ErrCloudProjectConfirmTitleMismatch},
		"empty title":    {cloudOwner, "", ErrCloudProjectConfirmTitleMismatch},
	} {
		if _, err := f.delete(tc.user, tc.title); !errors.Is(err, tc.want) {
			t.Errorf("delete %s = %v, want %v", name, err, tc.want)
		}
	}
	if _, err := f.service.DeleteCloudProject(userCtx(cloudOwner), CloudProjectDeleteCommand{SpaceID: cloudSpace, ProjectID: "bad/id"}); !errors.Is(err, ErrSharedProjectInvalid) {
		t.Errorf("delete bad id = %v", err)
	}
	if _, err := f.service.DeleteCloudProject(nil, CloudProjectDeleteCommand{}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Errorf("delete without context = %v", err)
	}
	if _, err := f.service.DeleteCloudProject(facade.NewContextWithUser(context.Background(), nil), CloudProjectDeleteCommand{}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Errorf("delete without user = %v", err)
	}
	var none *SharedProjectService
	if err := none.SetCloudProjectArchived(context.Background(), cloudOwner, CloudProjectArchiveCommand{}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Errorf("nil service = %v", err)
	}
	if err := none.ConfigureCloudProjectLifecycle(CloudProjectLifecycleOptions{}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Errorf("configure nil service = %v", err)
	}
	if after := f.snapshot(f.contact(1)); after != before {
		t.Fatalf("a refusal wrote:\n%s\n%s", before, after)
	}

	// A project not created by create_cloud_project is not served.
	legacy, value := models4datatug.NewSharedLinkedProjectRecord(cloudSpace, "legacy")
	value.Title, value.Access, value.WithRelatedAndIDs = cloudTitle, models4datatug.AccessPrivate, emptyProjectLinkage()
	f.set(legacy)
	if err := f.service.SetCloudProjectArchived(context.Background(), cloudOwner, CloudProjectArchiveCommand{SpaceID: cloudSpace, ProjectID: "legacy"}); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("legacy project = %v", err)
	}
	// Without its owner's contact the project has no owner: nobody may act.
	ownerContact, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(cloudSpace, "owner-contact"))
	f.update(ownerContact.Key(), update.ByFieldPath([]string{"active"}, false))
	if err := f.archive(cloudOwner, true); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("ownerless project = %v", err)
	}
}

func TestCloudProjectDeleteWithoutReceiptIsAConflict(t *testing.T) {
	f := newCloudFixture(t)
	if _, err := f.delete(cloudOwner, cloudTitle); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("delete without receipt = %v", err)
	}
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord(cloudSpace, cloudProject)
	if !f.exists(projectRecord.Key()) {
		t.Fatal("the project was deleted without its receipt")
	}
}

type archiveFaultDB struct {
	dal.DB
	failBrief  bool
	projectKey *record.Key
}

type archiveFaultTx struct {
	dal.ReadwriteTransaction
	db *archiveFaultDB
}

func (db *archiveFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, archiveFaultTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}

func (tx archiveFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	if tx.db.failBrief && tx.db.projectKey != nil && key.String() != tx.db.projectKey.String() {
		return errors.New("injected brief write fault")
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

func TestCloudProjectArchiveEpochRotationIsAtomic(t *testing.T) {
	db := &archiveFaultDB{DB: sneatcoretesting.NewMemoryDB()}
	f := newCloudFixtureWith(t, db, cloudTestPlans{})
	f.seedCloudLifecycle()
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord(cloudSpace, cloudProject)
	db.projectKey = projectRecord.Key()
	before := f.project(cloudSpace, cloudProject).ProjectLifecycleEpoch
	db.failBrief = true
	if err := f.archive(cloudOwner, true); err == nil {
		t.Fatal("injected brief write fault was ignored")
	}
	project := f.project(cloudSpace, cloudProject)
	if project.Archived != nil || project.ProjectLifecycleEpoch != before {
		t.Fatalf("failed archive left a partial stamp/epoch: archived=%+v epoch=%q", project.Archived, project.ProjectLifecycleEpoch)
	}
	if f.brief(cloudOwner).Archived {
		t.Fatal("failed archive left a brief flag")
	}
	db.failBrief = false
	if err := f.archive(cloudOwner, true); err != nil {
		t.Fatal(err)
	}
	first := f.project(cloudSpace, cloudProject).ProjectLifecycleEpoch
	if first == "" || first == before || models4datatug.ValidateProjectLifecycleEpoch(first) != nil {
		t.Fatalf("actual archive did not mint a fresh opaque epoch: before=%q after=%q", before, first)
	}
	if err := f.archive(cloudOwner, false); err != nil {
		t.Fatal(err)
	}
	restored := f.project(cloudSpace, cloudProject).ProjectLifecycleEpoch
	if restored == "" || restored == first || models4datatug.ValidateProjectLifecycleEpoch(restored) != nil {
		t.Fatalf("actual restore did not mint a fresh opaque epoch: archive=%q restore=%q", first, restored)
	}
	if err := f.archive(cloudOwner, false); err != nil {
		t.Fatal(err)
	}
	if got := f.project(cloudSpace, cloudProject).ProjectLifecycleEpoch; got != restored {
		t.Fatalf("repeated restore advanced the epoch: %q != %q", got, restored)
	}
}

func TestCloudProjectArchiveRefusesMalformedExistingEpoch(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord(cloudSpace, cloudProject)
	f.update(projectRecord.Key(), update.ByFieldName("projectLifecycleEpoch", "not-a-canonical-epoch"))
	if err := f.archive(cloudOwner, true); err == nil {
		t.Fatal("malformed nonempty project epoch was silently repaired")
	}
	project := f.project(cloudSpace, cloudProject)
	if project.Archived != nil || project.ProjectLifecycleEpoch != "not-a-canonical-epoch" {
		t.Fatalf("refusal wrote archived=%+v epoch=%q", project.Archived, project.ProjectLifecycleEpoch)
	}
}
