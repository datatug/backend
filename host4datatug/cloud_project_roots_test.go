// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/firestorepolicy"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

// The deletes a recorded transaction makes, next to keyRecordingTx's writes.
func (t keyRecordingTx) Delete(ctx context.Context, key *record.Key) error {
	t.db.keys, t.db.deletes = append(t.db.keys, key), append(t.db.deletes, key)
	return t.ReadwriteTransaction.Delete(ctx, key)
}
func (t keyRecordingTx) DeleteMulti(ctx context.Context, keys []*record.Key) error {
	t.db.keys, t.db.deletes = append(t.db.keys, keys...), append(t.db.deletes, keys...)
	return t.ReadwriteTransaction.DeleteMulti(ctx, keys)
}
func (t keyRecordingTx) SetMulti(ctx context.Context, records []record.Record) error {
	for _, r := range records {
		t.db.keys = append(t.db.keys, r.Key())
	}
	return t.ReadwriteTransaction.SetMulti(ctx, records)
}
func (t keyRecordingTx) UpdateMulti(ctx context.Context, keys []*record.Key, u []update.Update, p ...dal.Precondition) error {
	t.db.keys = append(t.db.keys, keys...)
	return t.ReadwriteTransaction.UpdateMulti(ctx, keys, u, p...)
}

// rootsPlans gives every user the personal account "acct_<user>"; only the
// project's owner holds Pro, so the friend joins on the owner's quota.
type rootsPlans struct{}

func (rootsPlans) PersonalAccount(_ context.Context, user string) (facade4datatug.PersonalAccount, error) {
	return facade4datatug.PersonalAccount{ID: "acct_" + user, Title: "Personal"}, nil
}
func (p rootsPlans) ReadPersonalAccount(ctx context.Context, _ dal.ReadTransaction, user string) (facade4datatug.PersonalAccount, error) {
	return p.PersonalAccount(ctx, user)
}
func (rootsPlans) VerifyPersonalOwner(_ context.Context, _ dal.ReadTransaction, actor, payer string) error {
	if payer != "acct_"+actor {
		return facade4datatug.ErrSharedProjectUnauthorized
	}
	return nil
}
func (rootsPlans) ReadOwner(_ context.Context, _ dal.ReadTransaction, mode, product, payer string) (facade4datatug.PlanOwnerFence, error) {
	fence := facade4datatug.PlanOwnerFence{Mode: mode, Family: product, AccountID: payer}
	if payer == "acct_"+projectActorTestID {
		fence.OwnerSubscriptionID, fence.OwnerGeneration, fence.SubscriptionRevision = "sub-owner", 1, 1
	}
	return fence, nil
}

type refusingCreateAuthority struct{}

func (refusingCreateAuthority) PrepareSharedProjectCreate(context.Context, facade4datatug.SharedProjectCreateBinding) (facade4datatug.PreparedSharedProjectCreate, error) {
	return facade4datatug.PreparedSharedProjectCreate{}, facade4datatug.ErrSharedProjectUnavailable
}

// rootsSharingService is the paid share-and-join service datatug-cloud
// composes, on the real contactus, invitus and Space ports. The owner's plan
// is seeded through seed, so the recording sees only the endpoints' writes.
func rootsSharingService(t *testing.T, db, seed dal.DB, now time.Time) *facade4datatug.SharedProjectService {
	t.Helper()
	testPlanSettings(t)
	settings, err := ReadPlanSettings()
	if err != nil {
		t.Fatal(err)
	}
	contacts := ProjectContacts()
	s, err := facade4datatug.NewPaidSharedProjectService(db, cloudIDs{}, refusingCreateAuthority{}, func() time.Time { return now }, facade4datatug.PaidSharedProjectOptions{
		Version: settings.Version, Mode: "live", Product: "datatug", Config: settings.Config,
		Directory: rootsPlans{}, Personal: rootsPlans{}, Owner: rootsPlans{},
		ContactLinks: &facade4datatug.PaidProjectOwnerLinksOptions{
			Roles: facade4datatug.ProjectRoleCatalog{Version: "1", Roles: []string{"viewer", "contributor", "owner"}, OwnerRole: "owner"},
			Owner: contacts, Contacts: contacts,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableCloudProjectSharing(facade4datatug.CloudProjectSharingOptions{Invites: ProjectInvites(db), AppOrigin: "https://datatug.app", InventoryQuery: db}); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureCloudProjectLifecycle(CloudProjectLifecycle()); err != nil {
		t.Fatal(err)
	}
	// The owner's current Pro, as Paymentus leaves it.
	payer := "acct_" + projectActorTestID
	limits := settings.Config.ProLimits
	paidUntil := now.Add(24 * time.Hour)
	plan := models4datatug.PlanRecord{V: 1, Plan: "pro", Status: "active", Period: "month", PaidUntil: &paidUntil, Limits: &limits}
	app := models4datatug.PlanApplication{V: 1, Mode: "live", Family: "datatug", AccountID: payer, OwnerSubscriptionID: "sub-owner", OwnerGeneration: 1, SubscriptionRevision: 1, EffectDigest: "effect", LimitsVersion: "grant-1", LastProSubscriptionID: "sub-owner", LastProOwnerGeneration: 1, LastProQuoteKey: "quote", LastProPlanID: "datatug-pro-monthly", LastProPaidServiceProofID: "paid", LastProProtectedProjects: *limits.ProtectedProjects, LastProProtectedProjectUsers: *limits.ProtectedProjectUsers}
	if err := seed.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Set(ctx, record.NewRecordWithData(models4datatug.NewCurrentPlanKey(payer), &plan)); err != nil {
			return err
		}
		return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewPlanApplicationKey("live", "datatug", payer), &app))
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

// AC no-new-roots: a full run of these endpoints against the in-memory
// database (create_cloud_project, save_connection, create_invite,
// join_project on the owner's quota, project_access, archive and restore,
// delete_project, whose purge reaches the global watch rows, quick-search
// state and favorites) writes and deletes only keys whose root collection the
// approved-roots registry lists, and every DataTug-owned key sits under the
// global ext/datatug, a Space's ext/datatug or a user's ext/datatug. The Sneat
// facades (contactus, invitus, Space) run for real on the same recorded
// database.
//
// Known pre-existing exception: the purge deletes projectQuickSearch/{scope},
// a root the registry neither approves nor lists as legacy (its legacyRoots
// has datatugProjectQuickSearch, not projectQuickSearch). It is listed below, not
// hidden; moving quick-search state under an approved root is the follow-up
// reported on datatug/backend#130 ("projectQuickSearch root").
func TestCloudProjectWritesOnlyApprovedRoots(t *testing.T) {
	db, ctx := projectContactFixture(t)
	recording := &keyRecordingDB{DB: db}
	client := dbmodels.RemoteClientInfo{HostOrApp: "datatug.app", RemoteAddr: "127.0.0.1"}
	userContext := func(user string) facade.ContextWithUser {
		return facade.NewContextWithUserID(context.WithValue(facade.WithSneatDB(context.Background(), recording), remoteClientKey{}, client), user)
	}
	ownerCtx := userContext(projectActorTestID)
	s := cloudProjectService(t, recording)
	ref, err := s.CreateCloudProject(ownerCtx, facade4datatug.CloudProjectCreateCommand{ActorID: projectActorTestID, CommandID: "roots", Title: "Roots"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveProjectConnection(ctx, facade4datatug.ProjectConnectionSaveCommand{ActorID: projectActorTestID, SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, OperationID: "add", IfMatch: "1", DemoDB: "chinook"}); err != nil {
		t.Fatal(err)
	}

	sharing := rootsSharingService(t, recording, db, time.Now().UTC())
	invite, err := sharing.CreateCloudProjectInvite(ownerCtx, facade4datatug.CloudProjectInviteCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, OperationID: "roots-invite", Role: "viewer"})
	if err != nil {
		t.Fatalf("create_invite: %v", err)
	}
	const friendID = "roots_friend"
	seedSignedInUser(t, db, friendID, client)
	joined, err := sharing.JoinCloudProject(userContext(friendID), facade4datatug.CloudProjectJoinCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, InviteID: invite.InviteID, Pin: invite.Pin})
	if err != nil || joined.Role != "viewer" {
		t.Fatalf("join_project = %+v, %v", joined, err)
	}
	access, err := sharing.ReadCloudProjectAccess(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID)
	if err != nil || !slices.ContainsFunc(access.Members, func(m facade4datatug.CloudProjectAccessMember) bool {
		return m.Basis == models4datatug.CloudJoinBasisOwnerQuota
	}) {
		t.Fatalf("project_access = %+v, %v", access, err)
	}
	for _, archived := range []bool{true, false} {
		if err := sharing.SetCloudProjectArchived(ctx, projectActorTestID, facade4datatug.CloudProjectArchiveCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Archived: archived}); err != nil {
			t.Fatalf("archive %v: %v", archived, err)
		}
	}
	// State the purge removes outside the project's own roots, seeded the way
	// watch, quick search and favorites leave it.
	purged := []*record.Key{
		record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "datatug"), "watchChanges", "roots-change"),
		record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "datatug"), "watchScopes", rootsWatchHash(ref.SpaceID, ref.ProjectID)),
		record.NewKeyWithID("projectQuickSearch", qs.Scope{Storage: models4datatug.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}.Key()),
	}
	favorites, _ := models4datatug.NewFavoritesRecord(projectActorTestID, models4datatug.FavoriteProject{StoreID: models4datatug.FirestoreStoreID, ProjectID: ref.ProjectID, SpaceID: ref.SpaceID})
	purged = append(purged, favorites.Key())
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for _, key := range purged {
			if err := tx.Set(ctx, record.NewRecordWithData(key, &map[string]any{"spaceID": ref.SpaceID, "projectID": ref.ProjectID})); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	writes := len(recording.keys)
	if _, err := sharing.DeleteCloudProject(ownerCtx, facade4datatug.CloudProjectDeleteCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, ConfirmTitle: "Roots"}); err != nil {
		t.Fatalf("delete_project: %v", err)
	}
	if len(recording.keys) == writes {
		t.Fatal("delete_project recorded no deletes")
	}
	for _, key := range purged {
		if !slices.ContainsFunc(recording.deletes, func(k *record.Key) bool { return k.String() == key.String() }) {
			t.Errorf("the purge did not delete %s", key)
		}
	}

	registry, _, err := firestorepolicy.DefaultRootRegistry()
	if err != nil {
		t.Fatal(err)
	}
	datatugOwned := regexp.MustCompile(`(^|/)ext/datatug(/|$)`)
	datatugKey := regexp.MustCompile(`^(ext/datatug/.+|spaces/[^/]+/ext/datatug/.+|users/[^/]+/ext/datatug(/.+)?)$`)
	seen := map[string]bool{}
	var exceptions []string
	for _, key := range recording.keys {
		path := key.String()
		root := strings.SplitN(path, "/", 2)[0]
		seen[root] = true
		if root == "projectQuickSearch" && slices.Contains(recording.deletes, key) {
			exceptions = append(exceptions, path) // The known exception above.
			continue
		}
		if !slices.Contains(registry.ApprovedRoots, root) {
			t.Errorf("unapproved root collection in %s", path)
		}
		if datatugOwned.MatchString(path) && !datatugKey.MatchString(path) {
			t.Errorf("DataTug key outside a Space's or user's ext/datatug: %s", path)
		}
	}
	if len(exceptions) != 1 {
		t.Errorf("projectQuickSearch exception = %v, want the one purged scope", exceptions)
	}
	// The run reached Sneat's own records, not only DataTug's.
	for _, root := range []string{"spaces", "users", "ext"} {
		if !seen[root] {
			t.Errorf("no write recorded under %s/: %v", root, seen)
		}
	}
}

// rootsWatchHash is the watch scope id of a project: the SHA-256 of its JSON
// [spaceID, projectID], as facade4datatug's watch enrollment derives it.
func rootsWatchHash(spaceID, projectID string) string {
	b, _ := json.Marshal([]string{spaceID, projectID})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
