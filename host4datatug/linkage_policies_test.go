// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type modeReader struct{ mode subscriptions.Mode }

func (r modeReader) Mode() subscriptions.Mode { return r.mode }

func (modeReader) ReadCurrentSpaceServiceAccess(context.Context, dal.ReadTransaction, contract4paymentus.ServicePurchaseScope) (contract4paymentus.CurrentSpaceServiceAccess, error) {
	return contract4paymentus.CurrentSpaceServiceAccess{}, errors.New("not read in this test")
}

type failingReadTx struct {
	dal.ReadTransaction
	err error
}

func (f failingReadTx) Get(context.Context, record.Record) error { return f.err }

func TestProjectAccountOwnerReadsProSubscriptionAndPropagatesErrors(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	port := ProjectAccountOwner(db)
	// Absent record yields the empty ownership tuple for that account.
	err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		got, err := port.ReadOwner(ctx, tx, "live", "datatug", "payer")
		if err != nil || got.Mode != "live" || got.Family != "datatug" || got.AccountID != "payer" || got.OwnerSubscriptionID != "" || got.OwnerGeneration != 0 || got.SubscriptionRevision != 0 {
			t.Fatalf("absent fence = %+v, %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Present ProSubscription maps to PlanOwnerFence.
	sub := models4datatug.ProSubscription{V: 1, SpaceID: "payer", Live: true, SubscriptionID: "sub_1", Generation: 3, Revision: 9}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProSubscriptionKey("payer", true), &sub))
	}); err != nil {
		t.Fatal(err)
	}
	err = db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		got, err := port.ReadOwner(ctx, tx, "live", "datatug", "payer")
		if err != nil || got.Mode != "live" || got.Family != "datatug" || got.AccountID != "payer" || got.OwnerSubscriptionID != "sub_1" || got.OwnerGeneration != 3 || got.SubscriptionRevision != 9 {
			t.Fatalf("mapped fence = %+v, %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("storage unavailable")
	if got, err := port.ReadOwner(context.Background(), failingReadTx{err: boom}, "live", "datatug", "payer"); !errors.Is(err, boom) || got.OwnerSubscriptionID != "" {
		t.Fatalf("failed owner read = %+v, %v", got, err)
	}
	if _, err := (projectAccountOwner{}).ReadOwner(context.Background(), nil, "live", "datatug", "payer"); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
		t.Fatalf("owner without db/tx = %v", err)
	}
}

func TestPersonalDirectoryRefusesAnUnknownUser(t *testing.T) {
	if _, err := PersonalDirectory(sneatcoretesting.NewMemoryDB()).PersonalAccount(context.Background(), "nobody"); err == nil {
		t.Fatal("a user with no personal space was resolved")
	}
	if _, err := PersonalDirectory(nil).PersonalAccount(context.Background(), "nobody"); !errors.Is(err, facade4datatug.ErrPersonalAccountUnavailable) {
		t.Fatalf("nil database = %v", err)
	}
}

func TestProjectRelationshipMutationPoliciesPropagateEveryRefusal(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	t.Setenv(PlanSettingsEnv, `{"version":"test-v1","projectGuestsKnown":true}`)
	none := facade4datatug.BusinessSharedProjectOptions{}
	live := facade4datatug.BusinessSharedProjectOptions{ServiceReader: modeReader{mode: subscriptions.ModeLive}}
	boom := errors.New("refused")

	restore := func() func() {
		register, roles, targets, verifier, policy := registerProtectedProjectRelationshipsFunc, newNativeProjectRoleManager, newNativeProjectContactRoleTarget, newBusinessProjectAccessVerifier, newPaidProjectLinkagePolicy
		return func() {
			registerProtectedProjectRelationshipsFunc, newNativeProjectRoleManager, newNativeProjectContactRoleTarget, newBusinessProjectAccessVerifier, newPaidProjectLinkagePolicy = register, roles, targets, verifier, policy
		}
	}

	t.Run("registration", func(t *testing.T) {
		defer restore()()
		registerProtectedProjectRelationshipsFunc = func() error { return boom }
		if _, err := ProjectRelationshipMutationPolicies(db, none); !errors.Is(err, boom) {
			t.Fatalf("registration refusal = %v", err)
		}
	})
	t.Run("plan settings", func(t *testing.T) {
		t.Setenv(PlanSettingsEnv, "")
		if _, err := ProjectRelationshipMutationPolicies(db, none); err == nil {
			t.Fatal("missing plan settings were accepted")
		}
	})
	t.Run("role manager", func(t *testing.T) {
		defer restore()()
		newNativeProjectRoleManager = func(facade4datatug.BusinessActivityActorVerifier) (*facade4datatug.NativeProjectRoleManager, error) {
			return nil, boom
		}
		if _, err := ProjectRelationshipMutationPolicies(db, none); !errors.Is(err, boom) {
			t.Fatalf("role manager refusal = %v", err)
		}
	})
	t.Run("contact role target", func(t *testing.T) {
		defer restore()()
		newNativeProjectContactRoleTarget = func(facade4datatug.CurrentProjectContactPort, facade4datatug.BusinessActivityActorVerifier) (*facade4datatug.NativeProjectContactRoleTarget, error) {
			return nil, boom
		}
		if _, err := ProjectRelationshipMutationPolicies(db, none); !errors.Is(err, boom) {
			t.Fatalf("contact role target refusal = %v", err)
		}
	})
	t.Run("unknown Business mode", func(t *testing.T) {
		unknown := facade4datatug.BusinessSharedProjectOptions{ServiceReader: modeReader{mode: "sandbox"}}
		if _, err := ProjectRelationshipMutationPolicies(db, unknown); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("unknown mode = %v", err)
		}
	})
	t.Run("Business verifier", func(t *testing.T) {
		defer restore()()
		newBusinessProjectAccessVerifier = func(contract4paymentus.CurrentSpaceServiceReader, facade4datatug.BusinessProjectAccessPolicy, func() time.Time) (*facade4datatug.BusinessProjectAccessVerifier, error) {
			return nil, boom
		}
		if _, err := ProjectRelationshipMutationPolicies(db, live); !errors.Is(err, boom) {
			t.Fatalf("Business verifier refusal = %v", err)
		}
	})
	t.Run("a valid Business reader composes the registry", func(t *testing.T) {
		policies, err := ProjectRelationshipMutationPolicies(db, live)
		if err != nil || policies == nil {
			t.Fatalf("Business registry = %v, %v", policies, err)
		}
	})
	t.Run("an unconfigured Pro plan has no policy", func(t *testing.T) {
		if _, err := ProjectRelationshipMutationPolicies(db, none); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("zero Pro configuration = %v", err)
		}
	})
	t.Run("linkage policy", func(t *testing.T) {
		defer restore()()
		newPaidProjectLinkagePolicy = func(facade4datatug.PaidProjectLinkageOptions) (*facade4datatug.PaidProjectLinkagePolicy, error) {
			return nil, boom
		}
		if _, err := ProjectRelationshipMutationPolicies(db, none); !errors.Is(err, boom) {
			t.Fatalf("linkage policy refusal = %v", err)
		}
	})
}
