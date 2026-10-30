// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"strconv"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/const4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/linkage/facade4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

// Seams for the constructors whose refusals the host policy must propagate.
var (
	registerProtectedProjectRelationshipsFunc = registerProtectedProjectRelationships
	newNativeProjectRoleManager               = facade4datatug.NewNativeProjectRoleManager
	newNativeProjectContactRoleTarget         = facade4datatug.NewNativeProjectContactRoleTarget
	newBusinessProjectAccessVerifier          = facade4datatug.NewBusinessProjectAccessVerifier
	newPaidProjectLinkagePolicy               = facade4datatug.NewPaidProjectLinkagePolicy
)

// PersonalDirectory binds the released personal-space authority to DataTug's
// account port. A missing user is deliberately refused until the host has a
// verified auth-account and request-client bootstrap seam.
func PersonalDirectory(db dal.DB) facade4datatug.PersonalAccountDirectory {
	return personalDirectory{db: db}
}

type personalDirectory struct{ db dal.DB }

// The host directory satisfies the whole port, including the in-transaction
// read that cloud project sharing and a joined member's gates require.
var _ facade4datatug.PersonalAccountDirectory = personalDirectory{}

func (d personalDirectory) PersonalAccount(ctx context.Context, userID string) (facade4datatug.PersonalAccount, error) {
	return PersonalAccountForCheckout(ctx, d.db, userID, nil)
}

// ReadPersonalAccount is the directory's read inside a caller's transaction,
// which gates already in one use instead of PersonalAccount's own.
func (personalDirectory) ReadPersonalAccount(ctx context.Context, tx dal.ReadTransaction, userID string) (facade4datatug.PersonalAccount, error) {
	return ReadPersonalAccountInTransaction(ctx, tx, userID)
}

type projectAccountOwnerSource interface {
	ReadAccountOwner(context.Context, dal.ReadTransaction, subscriptions.Mode, string, string) (subscriptions.AccountOwnerFence, error)
}

type projectAccountOwner struct{ source projectAccountOwnerSource }

// ProjectAccountOwner keeps Paymentus's current owner fence in the same DataTug
// admission transaction. Checkout's wider writer adapter stays checkout-owned.
func ProjectAccountOwner(db dal.DB) projectAccountOwner {
	return projectAccountOwner{source: subscriptions.NewDalgoAccountReconciliationStore(db)}
}

func (p projectAccountOwner) ReadOwner(ctx context.Context, tx dal.ReadTransaction, mode, family, account string) (facade4datatug.PlanOwnerFence, error) {
	if p.source == nil {
		return facade4datatug.PlanOwnerFence{}, facade4datatug.ErrSharedProjectUnavailable
	}
	fence, err := p.source.ReadAccountOwner(ctx, tx, subscriptions.Mode(mode), family, account)
	if err != nil {
		return facade4datatug.PlanOwnerFence{}, err
	}
	return facade4datatug.PlanOwnerFence{
		Mode: string(fence.Mode), Family: fence.Family, AccountID: fence.AccountID,
		OwnerSubscriptionID: fence.OwnerSubscriptionID, OwnerGeneration: fence.OwnerGeneration,
		SubscriptionRevision: fence.SubscriptionRevision,
	}, nil
}

// ProjectRelationshipMutationPolicies builds the trusted server registry for
// both directions of Core Linkage's reciprocal project/contact mutations.
// Protection is declared before configuration is read, so any later startup
// failure leaves generic mutations fail-closed.
//
// Any host that serves Core's /linkage/update_item_relationships endpoint MUST
// bind this registry to it (see WithLinkageMutationPolicies). Without it a
// DataTug project's roles fall back to Core's unprotected path.
func ProjectRelationshipMutationPolicies(db dal.DB, businessReader facade4datatug.BusinessSharedProjectOptions) (*facade4linkage.RelationshipMutationPolicies, error) {
	if err := registerProtectedProjectRelationshipsFunc(); err != nil {
		return nil, err
	}
	settings, err := ReadPlanSettings()
	if err != nil {
		return nil, err
	}
	catalog := models4datatug.ProjectRoleCatalog()
	roles := make([]string, len(catalog.Roles))
	for i, role := range catalog.Roles {
		roles[i] = string(role.ID)
	}
	roleCatalog := facade4datatug.ProjectRoleCatalog{
		Version: strconv.FormatUint(uint64(catalog.Version), 10), Roles: roles,
		OwnerRole: string(models4datatug.ProjectRoleOwner),
	}
	pro := facade4datatug.PaidSharedProjectOptions{
		Version: settings.Version, Mode: "live", Product: "datatug", Config: settings.Config,
		Directory: PersonalDirectory(db), Personal: PersonalOwner(), Owner: ProjectAccountOwner(db),
		ContactLinks: &facade4datatug.PaidProjectOwnerLinksOptions{Roles: roleCatalog},
	}
	actors := BusinessUsageActors()
	manager, err := newNativeProjectRoleManager(actors)
	if err != nil {
		return nil, err
	}
	targets, err := newNativeProjectContactRoleTarget(ProjectContacts(), actors)
	if err != nil {
		return nil, err
	}
	var business *facade4datatug.BusinessProjectAccessVerifier
	if businessReader.ServiceReader != nil {
		mode := businessReader.ServiceReader.Mode()
		if mode != contract4paymentus.ModeLive && mode != contract4paymentus.ModeTest {
			return nil, facade4datatug.ErrSharedProjectUnavailable
		}
		businessReader.AccessPolicy = facade4datatug.BusinessProjectAccessPolicy{GrantVersion: "business-project-v1", Mode: mode}
		business, err = newBusinessProjectAccessVerifier(businessReader.ServiceReader, businessReader.AccessPolicy, time.Now)
		if err != nil {
			return nil, err
		}
	}
	policy, err := newPaidProjectLinkagePolicy(facade4datatug.PaidProjectLinkageOptions{
		Paid: pro, Business: business, Roles: roleCatalog,
		Contacts: ProjectContacts(), Manager: manager, Targets: targets, Now: time.Now,
	})
	if err != nil {
		return nil, err
	}
	collection := coretypes.ModuleCollectionRef{ModuleID: const4datatug.ExtensionID, Collection: "projects"}
	return facade4linkage.NewRelationshipMutationPolicies([]contract4linkage.RelationshipPolicyBinding{{Collection: collection, Policy: policy}})
}

func registerProtectedProjectRelationships() error {
	return facade4linkage.RegisterProtectedRelationshipCollection(coretypes.ModuleCollectionRef{
		ModuleID: const4datatug.ExtensionID, Collection: "projects",
	})
}
