// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// Users of the share-and-join fixtures. Each user's personal account is
// "acct-<user>"; a user is Pro only when seedCloudPro was called for them.
const (
	cloudOwner   = "owner"
	cloudFriend  = "friend"
	cloudFriend2 = "friend2"
	cloudSpace   = "space1"
	cloudProject = "proj1"
)

type cloudTestContact struct {
	contract4linkage.WithRelatedAndIDs
	UserID string `json:"userID,omitempty" firestore:"userID,omitempty"`
	Active bool   `json:"active" firestore:"active"`
	Title  string `json:"title,omitempty" firestore:"title,omitempty"`
}

// cloudTestSpace is the fixture's Space record: its users, as invitus' claim
// and contactus' remove_space_member keep them.
type cloudTestSpace struct {
	Title   string   `json:"title" firestore:"title"`
	UserIDs []string `json:"userIDs,omitempty" firestore:"userIDs,omitempty"`
}

func cloudTestSpaceKey(space string) *record.Key { return record.NewKeyWithID("spaces", space) }

// setCloudTestSpaceUser adds user to, or removes them from, the Space's users.
func setCloudTestSpaceUser(ctx context.Context, db dal.DB, space, user string, member bool) error {
	return db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		value := new(cloudTestSpace)
		if err := tx.Get(ctx, record.NewRecordWithData(cloudTestSpaceKey(space), value)); err != nil {
			return err
		}
		users := slices.DeleteFunc(value.UserIDs, func(id string) bool { return id == user })
		if member {
			users = append(users, user)
		}
		return tx.Update(ctx, cloudTestSpaceKey(space), []update.Update{update.ByFieldPath([]string{"userIDs"}, users)})
	})
}

type cloudTestContacts struct{}

func (cloudTestContacts) ReadCurrentProjectContact(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
	r, _ := models4datatug.NewProjectContactLinkageRecord(ref)
	value := new(cloudTestContact)
	err := tx.Get(ctx, record.NewRecordWithData(r.Key(), value))
	if record.IsNotFound(err) {
		return ProjectContactState{Ref: ref}, nil
	}
	return ProjectContactState{Ref: ref, Exists: err == nil, Active: value.Active, UserID: value.UserID, Title: value.Title}, err
}
func (cloudTestContacts) ResolveProjectOwnerContact(context.Context, dal.ReadTransaction, SharedProjectCreateBinding) (contract4linkage.RelationshipEntityRef, error) {
	return contract4linkage.RelationshipEntityRef{}, ErrSharedProjectUnauthorized
}

func cloudTestOwnerLinks() *PaidProjectOwnerLinksOptions {
	return &PaidProjectOwnerLinksOptions{Roles: ProjectRoleCatalog{Version: "1", Roles: []string{"viewer", "contributor", "owner"}, OwnerRole: "owner"}, Owner: cloudTestContacts{}, Contacts: cloudTestContacts{}}
}

type cloudTestOwnerRecord struct {
	Fence PlanOwnerFence `json:"fence"`
}

func cloudTestOwnerKey(payer string) *record.Key {
	return record.NewKeyWithID("cloudShareTestOwner", payer)
}

// cloudTestPlans resolves acct-<user> for every user and reads paid-owner rows
// per payer. A payer without a row is Free (the empty ownership tuple).
type cloudTestPlans struct{}

func (cloudTestPlans) PersonalAccount(_ context.Context, user string) (PersonalAccount, error) {
	if user == "" || user == "no-account" {
		return PersonalAccount{}, ErrPersonalAccountUnavailable
	}
	return PersonalAccount{ID: "acct-" + user, Title: "Personal"}, nil
}
func (p cloudTestPlans) ReadPersonalAccount(ctx context.Context, _ dal.ReadTransaction, user string) (PersonalAccount, error) {
	return p.PersonalAccount(ctx, user)
}
func (cloudTestPlans) VerifyPersonalOwner(_ context.Context, _ dal.ReadTransaction, actor, payer string) error {
	if payer != "acct-"+actor {
		return ErrSharedProjectUnauthorized
	}
	return nil
}
func (cloudTestPlans) ReadOwner(ctx context.Context, tx dal.ReadTransaction, mode, product, payer string) (PlanOwnerFence, error) {
	var v cloudTestOwnerRecord
	err := tx.Get(ctx, record.NewRecordWithData(cloudTestOwnerKey(payer), &v))
	if record.IsNotFound(err) {
		return PlanOwnerFence{Mode: mode, Family: product, AccountID: payer}, nil
	}
	return v.Fence, err
}

type fakeCloudInvites struct {
	db                           dal.DB
	mu                           sync.Mutex
	seq                          int
	invites                      map[string]*CloudProjectInviteState
	spaces                       map[string]string
	createErr, readErr, claimErr error
	leaveErr                     error
	badTicket, acceptThenFail    bool
	claims, leaves               int
	// afterClaim runs once a claim has written, as a change that races the join.
	afterClaim  func()
	lastRequest CloudProjectInviteRequest
	contacts    []string          // contact IDs in creation order
	byContact   map[string]string // contact ID -> invite ID
}

func (f *fakeCloudInvites) CreateMemberInvite(ctx facade.ContextWithUser, request CloudProjectInviteRequest) (CloudProjectInviteTicket, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return CloudProjectInviteTicket{}, f.createErr
	}
	f.lastRequest = request
	contactID := request.ContactID
	if inviteID, adopted := f.byContact[contactID]; adopted {
		// The real adapter adopts the operation's contact and reuses its invite.
		return CloudProjectInviteTicket{InviteID: inviteID, Pin: f.invites[inviteID].Pin, ContactID: contactID}, nil
	}
	f.seq++
	inviteID := fmt.Sprintf("inv%d", f.seq)
	if f.byContact == nil {
		f.byContact = map[string]string{}
	}
	f.byContact[contactID], f.contacts = inviteID, append(f.contacts, contactID)
	insertCloudTestContact(ctx, f.db, request.SpaceID, contactID, "", "Invited friend", emptyProjectLinkage())
	f.invites[inviteID] = &CloudProjectInviteState{ContactID: contactID, Pin: "4321", Status: "pending", FromUserID: ctx.User().GetUserID()}
	f.spaces[inviteID] = request.SpaceID
	if f.badTicket {
		return CloudProjectInviteTicket{InviteID: "bad/id", Pin: "4321", ContactID: contactID}, nil
	}
	return CloudProjectInviteTicket{InviteID: inviteID, Pin: "4321", ContactID: contactID}, nil
}
func (f *fakeCloudInvites) ReadInvite(_ context.Context, spaceID, inviteID string) (CloudProjectInviteState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return CloudProjectInviteState{}, f.readErr
	}
	state := f.invites[inviteID]
	if state == nil || f.spaces[inviteID] != spaceID {
		return CloudProjectInviteState{}, ErrCloudProjectInviteInvalid
	}
	return *state, nil
}
func (f *fakeCloudInvites) ClaimInvite(ctx facade.ContextWithUser, spaceID, inviteID, pin string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims++
	if f.claimErr != nil {
		return f.claimErr
	}
	state := f.invites[inviteID]
	if state == nil || state.Pin != pin {
		return ErrCloudProjectInviteInvalid
	}
	user := ctx.User().GetUserID()
	if state.Status == "accepted" && state.ToUserID == user {
		return nil // As invitus: claiming an accepted invite again writes nothing.
	}
	state.Status, state.ToUserID = "accepted", user
	r, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(spaceID, state.ContactID))
	err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, r.Key(), []update.Update{update.ByFieldPath([]string{"userID"}, user), update.ByFieldPath([]string{"title"}, "Friend "+user)})
	})
	if err == nil {
		err = setCloudTestSpaceUser(ctx, f.db, spaceID, user, true)
	}
	if err == nil && f.acceptThenFail {
		return errInjected
	}
	if err == nil && f.afterClaim != nil {
		f.afterClaim()
	}
	return err
}

func (f *fakeCloudInvites) LeaveSpace(ctx facade.ContextWithUser, spaceID, contactID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.leaves++
	if f.leaveErr != nil {
		return f.leaveErr
	}
	return removeCloudTestMember(ctx, f.db, spaceID, contactID)
}

// removeCloudTestMember does what Sneat's remove_space_member does to the
// Space: the contact's user leaves its userIDs. The contact keeps its status,
// user link and role edge.
func removeCloudTestMember(ctx context.Context, db dal.DB, spaceID, contactID string) error {
	r, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(spaceID, contactID))
	contact := new(cloudTestContact)
	if err := db.Get(ctx, record.NewRecordWithData(r.Key(), contact)); err != nil {
		return err
	}
	return setCloudTestSpaceUser(ctx, db, spaceID, contact.UserID, false)
}

// member reports whether user is one of the Space's users.
func (f *fakeCloudInvites) member(space, user string) bool {
	value := new(cloudTestSpace)
	if err := f.db.Get(context.Background(), record.NewRecordWithData(cloudTestSpaceKey(space), value)); err != nil {
		panic(err)
	}
	return slices.Contains(value.UserIDs, user)
}

func insertCloudTestContact(ctx context.Context, db dal.DB, space, contactID, user, title string, graph contract4linkage.WithRelatedAndIDs) {
	r, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(space, contactID))
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(ctx, record.NewRecordWithData(r.Key(), &cloudTestContact{WithRelatedAndIDs: graph, UserID: user, Active: true, Title: title}))
	}); err != nil {
		panic(err)
	}
}

type cloudFixture struct {
	t       *testing.T
	db      dal.DB
	service *SharedProjectService
	invites *fakeCloudInvites
	now     time.Time
}

func newCloudFixture(t *testing.T) *cloudFixture {
	t.Helper()
	return newCloudFixtureWith(t, sneatcoretesting.NewMemoryDB(), cloudTestPlans{})
}

// newCloudFixtureWith runs the share-and-join fixture on db, resolving
// personal accounts through directory.
func newCloudFixtureWith(t *testing.T, db dal.DB, directory PersonalAccountDirectory) *cloudFixture {
	t.Helper()
	base, _, _, _, _, _ := validPlanTestService()
	config := base.Config.(testConfigReader).config
	options := PaidSharedProjectOptions{Version: "reviewed-1", Mode: "live", Product: "datatug", Config: config, Directory: directory, Personal: cloudTestPlans{}, Owner: cloudTestPlans{}, ContactLinks: cloudTestOwnerLinks()}
	f := &cloudFixture{t: t, db: db, now: sharedTestTime}
	service, err := NewPaidSharedProjectService(db, &sharedCounterIDs{}, &sharedAuthority{}, func() time.Time { return f.now }, options)
	if err != nil {
		t.Fatal(err)
	}
	f.invites = &fakeCloudInvites{db: db, invites: map[string]*CloudProjectInviteState{}, spaces: map[string]string{}}
	if err := service.EnableCloudProjectSharing(CloudProjectSharingOptions{Invites: f.invites, AppOrigin: "https://datatug.app/", InventoryQuery: db}); err != nil {
		t.Fatal(err)
	}
	f.service = service
	f.seedProject(cloudSpace, cloudProject)
	return f
}

// contact is the Space contact of the n-th invite created.
func (f *cloudFixture) contact(n int) string {
	f.t.Helper()
	f.invites.mu.Lock()
	defer f.invites.mu.Unlock()
	return f.invites.contacts[n-1]
}

func userCtx(user string) facade.ContextWithUser {
	return facade.NewContextWithUserID(context.Background(), user)
}

// seedProject writes what create_cloud_project leaves: a private project with
// dedicatedSpace and an owner role edge from the owner's Space contact.
func (f *cloudFixture) seedProject(space, project string) {
	f.t.Helper()
	ownerContact := cloudContactRef(space, "owner-contact")
	projectRef := cloudProjectRef(space, project)
	projectGraph := emptyProjectLinkage()
	_, _ = projectGraph.ApplyDirectedRelationshipAndID(f.now, cloudOwner, coretypes.SpaceID(space), contract4linkage.RelationshipItemRolesCommand{ItemRef: ownerContact.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{"owner"}}})
	ctx := context.Background()
	contactRecord, _ := models4datatug.NewProjectContactLinkageRecord(ownerContact)
	existing := new(cloudTestContact)
	contactGraph := emptyProjectLinkage()
	err := f.db.Get(ctx, record.NewRecordWithData(contactRecord.Key(), existing))
	if err == nil {
		contactGraph = existing.WithRelatedAndIDs
	}
	_, _ = contactGraph.ApplyDirectedRelationshipAndID(f.now, cloudOwner, coretypes.SpaceID(space), contract4linkage.RelationshipItemRolesCommand{ItemRef: projectRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesToItem: []string{"owner"}}})
	if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		projectRecord, value := models4datatug.NewSharedLinkedProjectRecord(space, project)
		value.Title, value.Access, value.DedicatedSpace, value.ConnectionCatalog = "My first project", models4datatug.AccessPrivate, true, models4datatug.ConnectionCatalogOwn
		value.Created = &models4datatug.Created{At: f.now}
		value.WithRelatedAndIDs = projectGraph
		if err := tx.Set(ctx, record.NewRecordWithData(contactRecord.Key(), &cloudTestContact{WithRelatedAndIDs: contactGraph, UserID: cloudOwner, Active: true, Title: "Olga Owner"})); err != nil {
			return err
		}
		if err := tx.Set(ctx, record.NewRecordWithData(cloudTestSpaceKey(space), &cloudTestSpace{Title: "My first project", UserIDs: []string{cloudOwner}})); err != nil {
			return err
		}
		return tx.Insert(ctx, projectRecord)
	}); err != nil {
		f.t.Fatal(err)
	}
}

// seedPro makes user a current Pro until paidUntil. A non-nil allocated also
// seeds the user's protected-project quota with that count.
func (f *cloudFixture) seedPro(user string, paidUntil time.Time, allocated *int64) {
	f.t.Helper()
	payer := "acct-" + user
	limits := f.service.paid.Config.ProLimits
	fence := PlanOwnerFence{Mode: "live", Family: "datatug", AccountID: payer, OwnerSubscriptionID: "sub-" + user, OwnerGeneration: 1, SubscriptionRevision: 1}
	plan := models4datatug.PlanRecord{V: 1, Plan: "pro", Status: "active", Period: "month", PaidUntil: &paidUntil, Limits: &limits}
	app := models4datatug.PlanApplication{V: 1, Mode: fence.Mode, Family: fence.Family, AccountID: payer, OwnerSubscriptionID: fence.OwnerSubscriptionID, OwnerGeneration: 1, SubscriptionRevision: 1, EffectDigest: "effect", LimitsVersion: "grant-1", LastProSubscriptionID: fence.OwnerSubscriptionID, LastProOwnerGeneration: 1, LastProQuoteKey: "quote", LastProPlanID: "datatug-pro-monthly", LastProPaidServiceProofID: "paid", LastProProtectedProjects: *limits.ProtectedProjects, LastProProtectedProjectUsers: *limits.ProtectedProjectUsers}
	records := []record.Record{
		record.NewRecordWithData(cloudTestOwnerKey(payer), &cloudTestOwnerRecord{Fence: fence}),
		record.NewRecordWithData(models4datatug.NewCurrentPlanKey(payer), &plan),
		record.NewRecordWithData(models4datatug.NewPlanApplicationKey(fence.Mode, fence.Family, payer), &app),
	}
	if allocated != nil {
		qr, _ := models4datatug.NewProtectedProjectQuotaRecord("live", "datatug", payer)
		records = append(records, record.NewRecordWithData(qr.Key(), &models4datatug.ProtectedProjectQuota{Version: 1, Mode: "live", Product: "datatug", PayerID: payer, BasisDigest: "seeded", Allocated: *allocated, Revision: 1}))
	}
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

func count(n int64) *int64 { return &n }

func (f *cloudFixture) project(space, project string) *models4datatug.SharedLinkedProject {
	f.t.Helper()
	r, value := models4datatug.NewSharedLinkedProjectRecord(space, project)
	if err := f.db.Get(context.Background(), r); err != nil {
		f.t.Fatal(err)
	}
	return value
}

// ownerAdmission returns the project's owner admission, or nil before one.
func (f *cloudFixture) ownerAdmission() *models4datatug.ProjectAdmission {
	f.t.Helper()
	var out *models4datatug.ProjectAdmission
	if err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) (err error) {
		out, err = readCloudOwnerAdmission(ctx, tx, cloudProjectRef(cloudSpace, cloudProject))
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *cloudFixture) quota(user string) *models4datatug.ProtectedProjectQuota {
	f.t.Helper()
	r, value := models4datatug.NewProtectedProjectQuotaRecord("live", "datatug", "acct-"+user)
	if err := f.db.Get(context.Background(), r); err != nil {
		if record.IsNotFound(err) {
			return nil
		}
		f.t.Fatal(err)
	}
	return value
}

func (f *cloudFixture) invite(owner, role string) CloudProjectInviteResult {
	f.t.Helper()
	return f.inviteTo(owner, cloudSpace, cloudProject, role)
}

func (f *cloudFixture) inviteTo(owner, space, project, role string) CloudProjectInviteResult {
	f.t.Helper()
	f.invites.mu.Lock()
	op := fmt.Sprintf("op-%d", f.invites.seq+1)
	f.invites.mu.Unlock()
	result, err := f.service.CreateCloudProjectInvite(userCtx(owner), CloudProjectInviteCommand{SpaceID: space, ProjectID: project, OperationID: op, Role: role})
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

func (f *cloudFixture) join(user string, invite CloudProjectInviteResult) (CloudProjectJoinResult, error) {
	return f.joinTo(user, cloudSpace, cloudProject, invite)
}

func (f *cloudFixture) joinTo(user, space, project string, invite CloudProjectInviteResult) (CloudProjectJoinResult, error) {
	return f.service.JoinCloudProject(userCtx(user), CloudProjectJoinCommand{SpaceID: space, ProjectID: project, InviteID: invite.InviteID, Pin: invite.Pin})
}

func (f *cloudFixture) eligibility(user string, invite CloudProjectInviteResult, pin string) CloudProjectJoinEligibility {
	f.t.Helper()
	result, err := f.service.CloudProjectJoinEligibility(context.Background(), user, CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: pin})
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

func (f *cloudFixture) access(user string) CloudProjectAccess {
	f.t.Helper()
	result, err := f.service.ReadCloudProjectAccess(context.Background(), user, cloudSpace, cloudProject)
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

// snapshot captures every key the share-and-join facades touch.
func (f *cloudFixture) snapshot(contactIDs ...string) string {
	f.t.Helper()
	ctx := context.Background()
	var b strings.Builder
	read := func(key *record.Key) {
		value := map[string]any{}
		err := f.db.Get(ctx, record.NewRecordWithData(key, &value))
		if err != nil && !record.IsNotFound(err) {
			f.t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s=%v;", key, value)
	}
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord(cloudSpace, cloudProject)
	read(projectRecord.Key())
	admission, _ := models4datatug.NewProjectAdmissionRecord(cloudSpace, cloudProject)
	read(admission.Key())
	for _, user := range []string{cloudOwner, cloudFriend, cloudFriend2} {
		qr, _ := models4datatug.NewProtectedProjectQuotaRecord("live", "datatug", "acct-"+user)
		read(qr.Key())
		read(models4datatug.NewUserExtKey(user, "datatug"))
	}
	for _, id := range append([]string{"owner-contact"}, contactIDs...) {
		r, _ := models4datatug.NewProjectContactLinkageRecord(cloudContactRef(cloudSpace, id))
		read(r.Key())
	}
	return b.String()
}

var errInjected = errors.New("injected failure")
