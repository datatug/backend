// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/briefs4contactus"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/strongo/strongoapp/person"
)

// mountPrefix is where a host mounts the subscriptions handler.
const mountPrefix = "/v0/checkout"

// getSneatDB stands in for the host's database provider in sweep tests.
var getSneatDB = func(context.Context) (dal.DB, error) { return nil, errors.New("test database provider is unset") }

// checkoutConfigForTest composes the host-independent checkout configuration
// the way a host does, returning its error instead of panicking.
func checkoutConfigForTest(db dal.DB) (subscriptions.Config, error) {
	cfg := subscriptions.ConfigFromEnv()
	cfg.Store = subscriptions.NewDalgoEntitlementStore(db)
	if err := ConfigureAccountCheckout(db, &cfg); err != nil {
		return cfg, err
	}
	err := ConfigureSignedEvents(db, &cfg)
	return cfg, err
}

// sweepForTest is what a host's cron wrapper does: it resolves the database,
// builds the checkout configuration and sweeps with both.
func sweepForTest(ctx context.Context, now time.Time) (any, error) {
	db, err := getSneatDB(ctx)
	if err != nil {
		return nil, err
	}
	cfg, err := checkoutConfigForTest(db)
	if err != nil {
		return nil, err
	}
	return Sweep(ctx, now, db, cfg)
}

// validAdmissionConfigFromEnv is the admission exercise a host parses from a
// complete, valid receipt, bound to the TEST account and buyer in the env.
func validAdmissionConfigFromEnv() subscriptions.TestServiceAdmissionIssuerConfig {
	return subscriptions.TestServiceAdmissionIssuerConfig{
		Enabled: true, Scope: subscriptions.ServicePurchaseScope{Mode: subscriptions.ModeTest, SpaceID: "space-one", ServiceID: "datatug"},
		ProviderAccountID: os.Getenv(BusinessTestAccountEnv), OwnerFamily: "datatug", BuyerID: TestPreviewBuyerUID(), ExerciseID: "exercise-one",
		InventoryReceiptSHA256:    strings.Repeat("a", 64),
		InventoryObservedAtUTC:    time.Date(2026, time.October, 9, 10, 0, 0, 0, time.UTC),
		IssueByUTC:                time.Date(2026, time.October, 9, 10, 10, 0, 0, time.UTC),
		ProviderInventoryComplete: true, NoLegacyProviderSubscriptions: true, NoLegacyProviderSessions: true,
		NoLegacyEntitlements: true, LegacyRoutesClosed: true,
	}
}

// configuredCheckout builds the host-independent part of the checkout
// configuration the way a host does: the shared entitlement store, then the
// DataTug account ports, then the signed-event rails.
func configuredCheckout(db dal.DB) subscriptions.Config {
	cfg, err := checkoutConfigForTest(db)
	if err != nil {
		panic(err)
	}
	return cfg
}

func setBusinessTestHostEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(BusinessTestArmEnv, "1")
	t.Setenv(TestBuyerEnv, "test-buyer")
	t.Setenv(BusinessTestAccountEnv, "acct_test_reviewed")
	t.Setenv(BusinessTestCouponEnv, "datatug-business-launch-30")
	t.Setenv(subscriptions.EnvSecretKeyTest, "sk_test_fake")
	t.Setenv(subscriptions.EnvWebhookSecretTest, "whsec_fake")
	t.Setenv(subscriptions.EnvPublishableKeyTest, "pk_test_fake")
	t.Setenv(subscriptions.EnvSecretKeyLive, "")
	t.Setenv(subscriptions.EnvWebhookSecretLive, "")
	t.Setenv(subscriptions.EnvPublishableKeyLive, "")
	t.Setenv(AccountCheckoutArmEnv, "1")
	t.Setenv(AccountPlansEnv, "datatug-pro-monthly,datatug-pro-annual")
	t.Setenv("CHECKOUT_PROVISION_TEST_MODE", "")
}

func newMoneyTestBuyer(userID string, accounts []string) dbo4userus.UserEntry {
	return dbo4userus.NewUserEntryWithDbo(userID, &dbo4userus.UserDbo{
		ContactBase: briefs4contactus.ContactBase{
			ContactBrief: briefs4contactus.ContactBrief{
				Type: briefs4contactus.ContactTypePerson, Gender: dbmodels.GenderUnknown, AgeGroup: dbmodels.AgeGroupAdult,
				Names: &person.NameFields{FirstName: "Trusted", LastName: "Buyer"},
			},
			Status: dbmodels.StatusActive,
		},
		Accounts: accounts,
		Created:  dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "test", RemoteAddr: "local"}},
	})
}

func testProHostSettings(t *testing.T) {
	t.Helper()
	five := int64(5)
	zero := int64(0)
	free := models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 1, ProtectedProjects: &zero, ProtectedProjectUsers: &zero, AIQuestions: 7, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"}
	pro := models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 5, ProjectContributors: &five, ProtectedProjects: &five, ProtectedProjectUsers: &five, AIQuestions: 500, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"}
	settings := host4datatug.PlanSettings{Version: "fake-reviewed-v1", ProjectGuestsKnown: true, Config: facade4datatug.PlanConfig{FreeFirstMonthLimits: free, FreeLaterMonthLimits: free, ProLimits: pro, FreeModels: []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}}, ProModels: []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}}, DailyLimit: 100, ActiveGrace: time.Hour, PastDueGrace: 72 * time.Hour, Enforced: true, UpgradeURL: "https://datatug.app/pricing", ManageURL: "https://datatug.app/account"}}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(host4datatug.PlanSettingsEnv, string(raw))
}
