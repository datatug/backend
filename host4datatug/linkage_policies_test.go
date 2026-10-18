// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type modeReader struct{ mode subscriptions.Mode }

func (r modeReader) Mode() subscriptions.Mode { return r.mode }

func (modeReader) ReadCurrentSpaceServiceAccess(context.Context, dal.ReadTransaction, contract4paymentus.ServicePurchaseScope) (contract4paymentus.CurrentSpaceServiceAccess, error) {
	return contract4paymentus.CurrentSpaceServiceAccess{}, errors.New("not read in this test")
}

type ownerSourceProbe struct {
	mode            subscriptions.Mode
	family, account string
	fence           subscriptions.AccountOwnerFence
	err             error
}

func (p *ownerSourceProbe) ReadAccountOwner(_ context.Context, _ dal.ReadTransaction, mode subscriptions.Mode, family, account string) (subscriptions.AccountOwnerFence, error) {
	p.mode, p.family, p.account = mode, family, account
	return p.fence, p.err
}

func TestProjectAccountOwnerPreservesPaymentusFenceAndErrors(t *testing.T) {
	probe := &ownerSourceProbe{fence: subscriptions.AccountOwnerFence{
		Mode: "live", Family: "datatug", AccountID: "payer",
		OwnerSubscriptionID: "sub", OwnerGeneration: 3, SubscriptionRevision: 9,
	}}
	port := projectAccountOwner{source: probe}
	got, err := port.ReadOwner(context.Background(), nil, "live", "datatug", "payer")
	if err != nil || got.Mode != "live" || got.Family != "datatug" || got.AccountID != "payer" || got.OwnerSubscriptionID != "sub" || got.OwnerGeneration != 3 || got.SubscriptionRevision != 9 {
		t.Fatalf("mapped fence = %+v, %v", got, err)
	}
	if probe.mode != "live" || probe.family != "datatug" || probe.account != "payer" {
		t.Fatalf("Paymentus call = %q %q %q", probe.mode, probe.family, probe.account)
	}
	probe.err = errors.New("provider unavailable")
	if got, err := port.ReadOwner(context.Background(), nil, "live", "datatug", "payer"); !errors.Is(err, probe.err) || got.OwnerSubscriptionID != "" {
		t.Fatalf("failed owner read = %+v, %v", got, err)
	}
	if _, err := (projectAccountOwner{}).ReadOwner(context.Background(), nil, "live", "datatug", "payer"); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
		t.Fatalf("owner without a source = %v", err)
	}
	if ProjectAccountOwner(sneatcoretesting.NewMemoryDB()).source == nil {
		t.Fatal("ProjectAccountOwner has no Paymentus source")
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
