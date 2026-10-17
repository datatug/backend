// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/sneat-co/paymentus/backend/paymentustest"
	"github.com/sneat-co/paymentus/backend/subscriptions"
)

const paymentusTestImport = "github.com/sneat-co/paymentus/backend/paymentustest"

// bothReaders returns the two ways a Business Space's subscription is read: the
// checkout host's reader and the read-only reader datatug-cloud builds from the
// Stripe secret key alone. Both are bound to the TEST profile of the helper
// environment.
func bothReaders(t *testing.T, db dal.DB) (host, readOnly *subscriptions.PurchaseSpaceReader) {
	t.Helper()
	clearReaderEnv(t)
	setBusinessTestHostEnvironment(t)
	options, err := BusinessProjectAccessOptions(db)
	if err != nil || options.ServiceReader == nil {
		t.Fatalf("checkout host reader=%v err=%v", options.ServiceReader, err)
	}
	var ok bool
	if host, ok = options.ServiceReader.(*subscriptions.PurchaseSpaceReader); !ok {
		t.Fatalf("checkout host reader is %T", options.ServiceReader)
	}
	cfg, armed, err := BusinessReaderConfigFromEnv()
	if err != nil || !armed || cfg.Mode != subscriptions.ModeTest {
		t.Fatalf("reader config: %+v armed=%v err=%v", cfg, armed, err)
	}
	if readOnly, err = NewBusinessCurrentSubscriptionReader(db, cfg); err != nil {
		t.Fatal(err)
	}
	return host, readOnly
}

func readAccess(t *testing.T, db dal.DB, r subscriptions.CurrentSpaceServiceReader, scope subscriptions.ServicePurchaseScope) (subscriptions.CurrentSpaceServiceAccess, error) {
	t.Helper()
	var access subscriptions.CurrentSpaceServiceAccess
	err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		access, err = r.ReadCurrentSpaceServiceAccess(ctx, tx, scope)
		return err
	})
	return access, err
}

func businessScope(spaceID string) subscriptions.ServicePurchaseScope {
	return subscriptions.ServicePurchaseScope{Mode: subscriptions.ModeTest, SpaceID: spaceID, ServiceID: "datatug"}
}

// TestPaidBusinessSubscriptionReadsTheSameThroughBothReaders seeds a paid
// Business subscription through Paymentus's own checkout, signed webhook and
// attach paths (paymentustest), then reads it with the checkout host reader and
// with the secret-key-only reader datatug-cloud uses. This is the comparison
// TestBusinessCurrentSubscriptionReaderReadsLikeTheCheckoutHostReader cannot
// make: that test runs on an empty database, so both readers fail closed.
//
// Scope: the fixture seeds the account-checkout chain (billing account, purchase
// slot, accepted effect), which PurchaseSpaceReader reads first. It does not seed
// the space-service chain that CurrentSpaceServiceAuthority reads as the
// fallback, so this test does not cover fallback-only configuration such as the
// coupon ID or the legacy plan IDs.
func TestPaidBusinessSubscriptionReadsTheSameThroughBothReaders(t *testing.T) {
	fixture := paymentustest.New()
	db := fixture.DB()
	paid, err := fixture.SeedPaidBusiness(context.Background(), "space-paid")
	if err != nil {
		t.Fatal(err)
	}
	host, readOnly := bothReaders(t, db)

	fromHost, err := readAccess(t, db, host, businessScope("space-paid"))
	if err != nil {
		t.Fatalf("checkout host reader refused a paid Business Space: %v", err)
	}
	fromReader, err := readAccess(t, db, readOnly, businessScope("space-paid"))
	if err != nil {
		t.Fatalf("secret-key-only reader refused a paid Business Space: %v", err)
	}
	if !reflect.DeepEqual(fromHost, fromReader) {
		t.Fatalf("readers disagree:\nhost   %+v\nreader %+v", fromHost, fromReader)
	}
	if fromReader.State != subscriptions.ServiceCurrentFinancialPaid || fromReader.PlanID != paid.PlanID ||
		fromReader.ProductID != "datatug-business-usage" || fromReader.OwnerFamily != "datatug" ||
		fromReader.BillingParties.BeneficiarySpaceID != "space-paid" || fromReader.BillingParties.BillingAccountID != paid.AccountID ||
		fromReader.BillingParties.PayingUserID != paymentustest.BuyerID || fromReader.OwnerSubscriptionID != paid.SubscriptionID ||
		!fromReader.PaidThroughUTC.Equal(paid.PaidThrough) || !fromReader.EvidenceValidUntilUTC.After(time.Now()) {
		t.Fatalf("paid result is wrong: %+v", fromReader)
	}
}

// TestBothReadersRefuseWhatIsNotAPaidBusinessSubscriptionForTheSpace pairs the
// positive test with refusals. Each case asks both readers the same question and
// requires the same refusal from both, with no access granted.
func TestBothReadersRefuseWhatIsNotAPaidBusinessSubscriptionForTheSpace(t *testing.T) {
	fixture := paymentustest.New()
	db := fixture.DB()
	now := time.Now()
	for space, opts := range map[string][]paymentustest.Option{
		"space-paid":    nil,
		"space-expired": {paymentustest.At(now.Add(-45 * 24 * time.Hour))}, // the paid month ended 15 days ago
		"space-stale":   {paymentustest.At(now.Add(-2 * time.Hour))},       // paid, but not re-observed within 30 minutes
	} {
		if _, err := fixture.SeedPaidBusiness(context.Background(), space, opts...); err != nil {
			t.Fatalf("seed %s: %v", space, err)
		}
	}
	host, readOnly := bothReaders(t, db)

	wrongMode := businessScope("space-paid")
	wrongMode.Mode = subscriptions.ModeLive
	for name, tc := range map[string]struct {
		scope subscriptions.ServicePurchaseScope
		want  error
	}{
		"another Space with no subscription": {businessScope("space-other"), subscriptions.ErrCurrentSpaceServiceUnavailable},
		"paid term over":                     {businessScope("space-expired"), subscriptions.ErrNoPaidService},
		"stale evidence":                     {businessScope("space-stale"), subscriptions.ErrReconcileStale},
		// Shows the reader-mode guard (scope mode != reader mode). That a
		// LIVE-bound reader cannot see a TEST fact is covered by paymentustest's
		// TestSeededSubscriptionIsInvisibleToLive.
		"LIVE scope of a TEST subscription": {wrongMode, subscriptions.ErrUntrustedFact},
	} {
		t.Run(name, func(t *testing.T) {
			messages := map[string]string{}
			for reader, r := range map[string]subscriptions.CurrentSpaceServiceReader{"checkout host": host, "secret-key-only": readOnly} {
				access, err := readAccess(t, db, r, tc.scope)
				if !errors.Is(err, tc.want) || access != (subscriptions.CurrentSpaceServiceAccess{}) {
					t.Fatalf("%s reader: access=%+v err=%v, want refusal %v", reader, access, err, tc.want)
				}
				messages[reader] = err.Error()
			}
			if messages["checkout host"] != messages["secret-key-only"] {
				t.Fatalf("readers refuse differently: %v", messages)
			}
		})
	}
	// The control: the same database still grants the paid Space, so the
	// refusals above are not an artefact of a broken fixture.
	for reader, r := range map[string]subscriptions.CurrentSpaceServiceReader{"checkout host": host, "secret-key-only": readOnly} {
		if _, err := readAccess(t, db, r, businessScope("space-paid")); err != nil {
			t.Fatalf("%s reader refused the paid Space: %v", reader, err)
		}
	}
}

// TestPaymentusFixtureIsImportedByTestsOnly keeps the seeding fixture out of
// production code in this module.
func TestPaymentusFixtureIsImportedByTestsOnly(t *testing.T) {
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			if strings.Trim(spec.Path.Value, "\"`") == paymentusTestImport {
				t.Errorf("production file %s imports %s", path, paymentusTestImport)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
