//go:build integration || firestoreemulator

// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-host/firebasehost"
)

func proEmulatorDB(t *testing.T, suffix string) dal.DB {
	t.Helper()
	address := os.Getenv("FIRESTORE_EMULATOR_HOST")
	if address == "" {
		t.Skip("FIRESTORE_EMULATOR_HOST is not set")
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || (host != "127.0.0.1" && host != "localhost") {
		t.Fatalf("emulator must be on loopback: %q", address)
	}
	project := os.Getenv("GCLOUD_PROJECT")
	if !strings.HasPrefix(project, "demo-") {
		project = "demo-datatug-pro"
	}
	project += "-" + suffix
	firebasehost.InitFirebaseForSneat(project, "(default)")
	db, err := facade.GetSneatDB(context.Background())
	if err != nil {
		t.Fatalf("GetSneatDB(%s): %v", project, err)
	}
	return db
}

// TestDataTugProFirestoreEmulator re-runs the full DataTug Pro G7 + G2
// lifecycle and stripeObservedAt concurrency tests against a real Firestore
// emulator (loopback only, isolated demo project per subtest).
func TestDataTugProFirestoreEmulator(t *testing.T) {
	proEmulatorDB(t, "probe")
	orig := newProTestDB
	var seq atomic.Int32
	newProTestDB = func(t *testing.T) dal.DB {
		return proEmulatorDB(t, fmt.Sprintf("pro%d-%d", time.Now().UnixNano(), seq.Add(1)))
	}
	t.Cleanup(func() { newProTestDB = orig })
	for name, fn := range map[string]func(*testing.T){
		"delayed-renewal-after-refund":       TestProDelayedRenewalCannotUndoCurrentRefund,
		"competing-completed-setups":         TestProCompetingCompletedSetups,
		"full-lifecycle-and-g2-policy":       TestDataTugProFullLifecycleAndG2Policy,
		"stale-observed-at-and-concurrency":  TestStaleStripeObservedAtSkippedAndConcurrentFactsConverge,
		"own-record-missing-and-refusal":     TestOwnRecordMissingAndRefusalAndErrors,
		"superseded-sub-cannot-overwrite":    TestSupersededSubscriptionCannotOverwriteReplacement,
		"per-invoice-reversal-and-month2":    TestPerInvoiceReversalIsolationAndMonth2Renewal,
		"open-dispute-preserves-full-refund": TestOpenDisputeDoesNotUndoFullRefund,
		"e2e-protected-project-readiness":    TestProBuyerAccessesProtectedProjectAndPurchaseReadiness,
		"provider-evidence-and-redelivery":   TestProProviderEvidenceDefersUntilCorrectedRedelivery,
		"switch-refuses-before-any-write":    TestProSwitchRefusesBeforeAnyWrite,
		"switch-change-after-start-stored":   TestProSwitchChangeAfterStartIsStored,
		"servicing-ignores-switch":           TestProServicingIgnoresSwitch,
		"management-ignores-switch":          TestProManagementIgnoresSwitch,
	} {
		t.Run(name, fn)
	}
}
