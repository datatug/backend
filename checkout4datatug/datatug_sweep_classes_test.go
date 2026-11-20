package checkout4datatug

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sneat-co/paymentus/backend/subscriptions"
)

func TestAccountSweepClassesNameEachKindOfStuckWork(t *testing.T) {
	var c accountSweepClasses
	for _, err := range []error{
		subscriptions.ErrCheckoutResolving,
		fmt.Errorf("wrapped: %w", subscriptions.ErrUntrustedFact),
		subscriptions.ErrReconcileBusy,
		subscriptions.ErrReconcileStale,
		errors.New("private provider text"),
	} {
		c.add(err)
	}
	if c != (accountSweepClasses{resolving: 1, untrusted: 1, busy: 2, other: 1}) {
		t.Fatalf("classes: %+v", c)
	}
}
