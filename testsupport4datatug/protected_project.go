// Copyright 2026 Sneat.co

// Package testsupport4datatug builds the stored state a host test needs to
// exercise DataTug's protected-project role guard end to end. Hosts import it
// from tests only: it takes a testing.TB, it opens no network client, and it
// creates the project through the same shared-project service a host serves, so
// a host does not have to import the DataTug domain packages to seed it.
package testsupport4datatug

import (
	"context"
	"encoding/json/v2"
	"strconv"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/briefs4contactus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/strongo/strongoapp/person"
	"github.com/strongo/strongoapp/with"
)

// Identifiers of the stored fixture.
const (
	SpaceID         = "protected_project_space"
	OwnerUID        = "protected_project_owner"
	MemberUID       = "protected_project_member"
	TargetUID       = "protected_project_target"
	OwnerContactID  = "owner_contact"
	MemberContactID = "member_contact"
	TargetContactID = "target_contact"
)

// ProtectedProject is a Business-admitted protected DataTug project stored in
// a caller-owned DAL database (in memory by default). The Space has three members, each with an active
// contact: the project owner (who holds the project's owner role, the only one
// that may manage assignments), a second member and a third member. Only the
// owner is linked to the project.
type ProtectedProject struct {
	DB        dal.DB
	ProjectID string
	Service   *facade4datatug.SharedProjectService
	// Business is the trusted native Business reader to hand to
	// host4datatug.ProjectRelationshipMutationPolicies.
	Business facade4datatug.BusinessSharedProjectOptions
}

// ProjectItemRef is the stored project's linkage item.
func (p *ProtectedProject) ProjectItemRef() coretypes.ItemRef {
	return coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: p.ProjectID}
}

// ContactItemRef is the linkage item of a fixture contact.
func ContactItemRef(contactID string) coretypes.ItemRef {
	return coretypes.ItemRef{ExtID: const4contactus.ExtensionID, Collection: "contacts", ItemID: contactID}
}

// must stops the test on a setup failure.
func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fixedIDs struct{}

func (fixedIDs) NewID(context.Context) (string, error) { return "protected_project", nil }

type businessReader struct {
	access contract4paymentus.CurrentSpaceServiceAccess
}

func (businessReader) Mode() subscriptions.Mode { return subscriptions.ModeLive }

func (r businessReader) ReadCurrentSpaceServiceAccess(_ context.Context, _ dal.ReadTransaction, scope contract4paymentus.ServicePurchaseScope) (contract4paymentus.CurrentSpaceServiceAccess, error) {
	if scope != r.access.Scope {
		return contract4paymentus.CurrentSpaceServiceAccess{}, facade4datatug.ErrSharedProjectUnauthorized
	}
	return r.access, nil
}

// planSettings is the reviewed personal-plan configuration the policy reads
// from its environment variable.
func planSettings() host4datatug.PlanSettings {
	five, zero := int64(5), int64(0)
	free := models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 2, ProtectedProjects: &zero, ProtectedProjectUsers: &zero, AIQuestions: 7, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"}
	pro := models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 3, ProjectContributors: &five, ProtectedProjects: &five, ProtectedProjectUsers: &five, AIQuestions: 11, AIModelClasses: []string{"fast", "standard"}, AIPaysFor: "owner"}
	settings := host4datatug.PlanSettings{Version: "test-v1", ProjectGuestsKnown: true}
	settings.Config.FreeFirstMonthLimits = free
	settings.Config.FreeLaterMonthLimits = free
	settings.Config.ProLimits = pro
	settings.Config.FreeModels = []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}}
	settings.Config.ProModels = []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}, {ID: "standard", Class: "standard", Weight: 3}}
	settings.Config.DailyLimit = 17
	settings.Config.ActiveGrace = time.Hour
	settings.Config.PastDueGrace = 72 * time.Hour
	settings.Config.Enforced = true
	settings.Config.UpgradeURL = "https://datatug.app/pricing"
	settings.Config.ManageURL = "https://datatug.app/account"
	return settings
}

func paidBusinessAccess(now time.Time) contract4paymentus.CurrentSpaceServiceAccess {
	return contract4paymentus.CurrentSpaceServiceAccess{
		Scope:        contract4paymentus.ServicePurchaseScope{Mode: subscriptions.ModeLive, SpaceID: SpaceID, ServiceID: facade4datatug.BusinessProjectServiceID},
		PayerSpaceID: SpaceID, OwnerFamily: facade4datatug.BusinessProjectOwnerFamily,
		AccountKind: facade4datatug.BusinessProjectAccountKind, ProductID: facade4datatug.BusinessProjectProductID,
		PlanID: facade4datatug.BusinessMonthlyPlanID, OwnerSubscriptionID: "business-subscription",
		OwnerGeneration: 1, OwnerRevision: 1, PaidServiceProofID: "current-proof",
		State: contract4paymentus.ServiceCurrentFinancialPaid, PaidFromUTC: now.Add(-time.Hour),
		PaidThroughUTC: now.Add(30 * 24 * time.Hour), EffectiveEndUTC: now.Add(30 * 24 * time.Hour),
		ObservedAtUTC: now, EvidenceValidUntilUTC: now.Add(time.Hour),
	}
}

func spaceMemberRecords(now time.Time) []record.Record {
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(SpaceID))
	space.Data.Type = coretypes.SpaceTypeGroup
	space.Data.Status = dbmodels.StatusActive
	space.Data.Title = "Protected project space"
	space.Data.UserIDs = []string{OwnerUID, MemberUID, TargetUID}
	space.Data.Version = 1
	space.Data.CreatedBy, space.Data.UpdatedBy = OwnerUID, OwnerUID
	space.Data.CreatedAt, space.Data.UpdatedAt = now, now

	owner := dbo4userus.NewUserEntry(OwnerUID)
	owner.Data.Type = briefs4contactus.ContactTypePerson
	owner.Data.Status = dbmodels.StatusActive
	owner.Data.Names = &person.NameFields{FirstName: "Project", LastName: "Owner"}
	owner.Data.Gender = "unknown"
	owner.Data.AgeGroup = "unknown"
	owner.Data.CountryID = with.UnknownCountryID
	owner.Data.CreatedBy, owner.Data.CreatedAt = OwnerUID, now
	owner.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "unit-test", RemoteAddr: "127.0.0.1"}}
	owner.Data.SetSpaceBrief(space.ID, &dbo4userus.UserSpaceBrief{SpaceBrief: space.Data.SpaceBrief, UserContactID: OwnerContactID, Roles: []string{const4contactus.SpaceMemberRoleOwner}})

	spaceContacts := dal4contactus.NewContactusSpaceEntry(coretypes.SpaceID(SpaceID))
	spaceContacts.Data.UserIDs = []string{OwnerUID, MemberUID, TargetUID}
	records := []record.Record{space.Record, owner.Record, spaceContacts.Record}
	for _, member := range []struct{ contactID, userID, first string }{
		{OwnerContactID, OwnerUID, "Owner"}, {MemberContactID, MemberUID, "Member"}, {TargetContactID, TargetUID, "Target"},
	} {
		if member.userID != OwnerUID {
			user := dbo4userus.NewUserEntry(member.userID)
			user.Data.ContactBrief = owner.Data.ContactBrief
			user.Data.UserID = member.userID
			user.Data.Roles = nil
			user.Data.Status = dbmodels.StatusActive
			user.Data.Names = &person.NameFields{FirstName: member.first}
			user.Data.CreatedBy, user.Data.CreatedAt = member.userID, now
			user.Data.Created = owner.Data.Created
			user.Data.SetSpaceBrief(space.ID, &dbo4userus.UserSpaceBrief{SpaceBrief: space.Data.SpaceBrief, UserContactID: member.contactID, Roles: []string{const4contactus.SpaceMemberRoleMember}})
			records = append(records, user.Record)
		}
		brief := owner.Data.ContactBrief
		brief.UserID = member.userID
		brief.Names = &person.NameFields{FirstName: member.first}
		brief.Roles = []string{const4contactus.SpaceMemberRoleMember}
		if member.userID == OwnerUID {
			brief.Roles = append(brief.Roles, const4contactus.SpaceMemberRoleOwner)
		}
		spaceContacts.Data.AddContact(member.contactID, &brief)
		contact := dal4contactus.NewContactEntry(coretypes.SpaceID(SpaceID), member.contactID)
		contact.Data.ContactBrief = brief
		contact.Data.Status = dbmodels.StatusActive
		contact.Data.RelatedIDs = []string{contract4linkage.NoRelatedID}
		contact.Data.CreatedAt = now
		contact.Data.CreatedBy = OwnerUID
		records = append(records, contact.Record)
	}
	return records
}

// NewProtectedProject stores the Space, its three contacts and a Business
// project created by the owner. It sets the reviewed plan settings through
// t.Setenv, so the test must not be parallel.
func NewProtectedProject(t testing.TB) *ProtectedProject {
	return NewProtectedProjectWithDatabase(t, sneatcoretesting.NewMemoryDB())
}

var durationMarshaler = json.WithMarshalers(json.MarshalFunc(func(d time.Duration) ([]byte, error) {
	return strconv.AppendInt(nil, int64(d), 10), nil
}))

// NewProtectedProjectWithDatabase reuses the same fixture in a caller-owned
// emulator. It opens no client and never chooses a production database itself.
func NewProtectedProjectWithDatabase(t testing.TB, db dal.DB) *ProtectedProject {
	t.Helper()
	if db == nil {
		t.Fatal("fixture database is required")
		return nil
	}
	settings := planSettings()
	value, err := json.Marshal(settings, durationMarshaler)
	must(t, err)
	t.Setenv(host4datatug.PlanSettingsEnv, string(value))

	now := time.Now().UTC()
	must(t, db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.InsertMulti(ctx, spaceMemberRecords(now))
	}))

	business := facade4datatug.BusinessSharedProjectOptions{
		AccessPolicy:  facade4datatug.BusinessProjectAccessPolicy{GrantVersion: "business-project-v1", Mode: subscriptions.ModeLive},
		ServiceReader: businessReader{access: paidBusinessAccess(now)},
	}
	catalog := models4datatug.ProjectRoleCatalog()
	roles := make([]string, len(catalog.Roles))
	for i, role := range catalog.Roles {
		roles[i] = string(role.ID)
	}
	contacts := host4datatug.ProjectContacts()
	links := &facade4datatug.PaidProjectOwnerLinksOptions{
		Roles: facade4datatug.ProjectRoleCatalog{Version: strconv.FormatUint(uint64(catalog.Version), 10), Roles: roles, OwnerRole: string(models4datatug.ProjectRoleOwner)},
		Owner: contacts, Contacts: contacts,
	}
	business.ContactLinks = links
	pro := facade4datatug.PaidSharedProjectOptions{
		Version: settings.Version, Mode: "live", Product: "datatug", Config: settings.Config,
		Directory: host4datatug.PersonalDirectory(db), Personal: host4datatug.PersonalOwner(), Owner: host4datatug.ProjectAccountOwner(db),
		ContactLinks: links,
	}
	service, err := facade4datatug.NewActivatingProBusinessSharedProjectService(db, fixedIDs{}, time.Now,
		facade4datatug.ProBusinessSharedProjectOptions{Pro: pro, Business: business, RootLifecycle: host4datatug.RootSpaceLifecycle()},
		facade4datatug.SharedProjectActivationOptions{
			Activator:      facade4spaceus.NewCapabilityAuthority(),
			RequiredRoles:  []string{const4contactus.SpaceMemberRoleOwner},
			InventoryQuery: db,
		})
	must(t, err)
	ctx := facade.NewContextWithUserID(facade.WithSneatDB(context.Background(), db), OwnerUID)
	ref, err := service.Create(ctx, facade4datatug.SharedProjectCreateCommand{
		ActorID: OwnerUID, SpaceID: SpaceID, CommandID: "protected-project-command", Title: "Protected project",
		BillingIntent: facade4datatug.BillingIntentSpaceBusiness,
	})
	must(t, err)
	return &ProtectedProject{DB: db, ProjectID: ref.ProjectID, Service: service, Business: business}
}
