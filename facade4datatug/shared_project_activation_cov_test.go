// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/facade"
)

func TestEnsureProtectedProjectQuotaForCreate_CoverageBranches(t *testing.T) {
	ctx := facade.NewContextWithUserID(context.Background(), "actor")

	// 1. s == nil (line 105)
	if err := (*SharedProjectService)(nil).EnsureProtectedProjectQuotaForCreate(ctx, SharedProjectCreateBinding{}); !errors.Is(err, ErrSharedProjectActivationUnavailable) {
		t.Fatalf("expected ErrSharedProjectActivationUnavailable for nil service, got %v", err)
	}

	db, service, userCtx := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
	cmd := sharedCommand()
	binding := paidBindingForCommand(cmd, *service.paid)

	// 2. Zero time (line 121)
	service.now = func() time.Time { return time.Time{} }
	if err := service.EnsureProtectedProjectQuotaForCreate(userCtx, binding); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for zero time, got %v", err)
	}
	service.now = func() time.Time { return sharedTestTime }

	// 3. Storage error reading quota in transaction (lines 143-144)
	origDB := service.db
	faultDB := sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &activationFaultTx{ReadwriteTransaction: tx}
		},
	}
	service.db = &faultDB
	if err := service.EnsureProtectedProjectQuotaForCreate(userCtx, binding); !errors.Is(err, ErrProtectedProjectQuota) {
		t.Fatalf("expected ErrProtectedProjectQuota for storage failure reading quota, got %v", err)
	}
	service.db = origDB

	// 4. Invalid / mismatched quota mode in DB (lines 147-148)
	qr, quota := models4datatug.NewProtectedProjectQuotaRecord(service.paid.Mode, service.paid.Product, "personal-1")
	quota.Version = 1
	quota.Mode = "test"
	quota.Product = service.paid.Product
	quota.PayerID = "personal-1"
	quota.Revision = 1
	quota.BasisDigest = "digest"
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, qr)
	}); err != nil {
		t.Fatalf("tx.Set failed: %v", err)
	}
	err := service.EnsureProtectedProjectQuotaForCreate(userCtx, binding)
	t.Logf("EnsureProtectedProjectQuotaForCreate returned: %v", err)
	if !errors.Is(err, ErrProtectedProjectQuota) {
		t.Fatalf("expected ErrProtectedProjectQuota for mismatched quota mode, got %v", err)
	}

	// 5. CompleteProtectedProjectBasis error (lines 159-160)
	// Delete the invalid quota so quota is missing again
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, qr.Key())
	})
	// Query executor failure on inventory
	service.activation.inventory = &DALProtectedProjectInventory{
		query: activationQueryErrorExecutor{err: errors.New("inventory query outage")},
	}
	if err := service.EnsureProtectedProjectQuotaForCreate(userCtx, binding); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("expected ErrProtectedProjectInventory on inventory failure, got %v", err)
	}

	// 6. verifyInitializedQuota failure (lines 174-175)
	basis := InitialProtectedProjectBasis{Digest: "valid-digest", Allocated: 0}
	if err := service.verifyInitializedQuota(ctx, "personal-1", basis); !errors.Is(err, ErrProtectedProjectQuota) {
		t.Fatalf("expected ErrProtectedProjectQuota on missing quota, got %v", err)
	}
}

func TestPlanExplicitProjectCreateActivation_CoverageBranches(t *testing.T) {
	ctx := facade.NewContextWithUserID(context.Background(), "actor")

	// 1. s == nil (line 193)
	if _, err := (*SharedProjectService)(nil).PlanExplicitProjectCreateActivationInTransaction(ctx, nil, SharedProjectCreateBinding{}, sharedTestTime); !errors.Is(err, ErrSharedProjectActivationUnavailable) {
		t.Fatalf("expected ErrSharedProjectActivationUnavailable for nil service, got %v", err)
	}

	db, service, userCtx := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
	cmd := sharedCommand()
	binding := paidBindingForCommand(cmd, *service.paid)

	// 2. Paid mode: readCurrentPaidProjectAccess error (line 224)
	bindingBadPayer := binding
	bindingBadPayer.PayerID = "unregistered-payer"
	bindingBadPayer.RequestDigest = models4datatug.PaidSharedProjectCreateDigest(bindingBadPayer.ActorID, bindingBadPayer.SpaceID, bindingBadPayer.CommandID, cmd.Title, bindingBadPayer.PayerID, bindingBadPayer.Mode, bindingBadPayer.Product)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := service.PlanExplicitProjectCreateActivationInTransaction(userCtx, tx, bindingBadPayer, sharedTestTime)
		if err == nil {
			t.Fatal("expected error on unregistered payer")
		}
		return nil
	})

	// 3. Business mode branches (lines 207-248)
	access := validPaymentusBusinessAccess(sharedTestTime)
	access.Scope.SpaceID, access.PayerSpaceID = "space", "space"
	reader := &businessCurrentServiceReader{access: access}
	businessVerifier, err := NewBusinessProjectAccessVerifier(reader, BusinessProjectAccessPolicy{GrantVersion: "business-v1", Mode: contract4paymentus.ModeLive}, func() time.Time { return sharedTestTime })
	if err != nil {
		t.Fatal(err)
	}
	service.business = businessVerifier

	bizBinding := SharedProjectCreateBinding{
		ActorID:       "actor",
		SpaceID:       "space",
		CommandID:     "command",
		PayerID:       "space",
		Mode:          "live",
		Product:       BusinessProjectProductID,
		RequestDigest: models4datatug.PaidSharedProjectCreateDigest("actor", "space", "command", cmd.Title, "space", "live", BusinessProjectProductID),
	}

	// 3a. Success in business mode (lines 207-249)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		prep, err := service.PlanExplicitProjectCreateActivationInTransaction(userCtx, tx, bizBinding, sharedTestTime)
		if err != nil || prep == nil {
			t.Fatalf("expected business mode planning success, got err=%v", err)
		}
		return nil
	})

	// 3b. Business ReadCurrent error (line 210)
	reader.err = errors.New("business read failure")
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := service.PlanExplicitProjectCreateActivationInTransaction(userCtx, tx, bizBinding, sharedTestTime)
		if !errors.Is(err, reader.err) {
			t.Fatalf("expected reader.err, got %v", err)
		}
		return nil
	})
	reader.err = nil

	// 3d. verifyBusinessProjectAccessAfterRead error (line 216: observedAt after access.PaidThroughUTC)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		futureTime := access.PaidThroughUTC.Add(time.Hour)
		_, err := service.PlanExplicitProjectCreateActivationInTransaction(userCtx, tx, bizBinding, futureTime)
		if err == nil {
			t.Fatal("expected error on expired business access")
		}
		return nil
	})

	// 3e. readCurrentProjectOwnerContact error (line 213)
	bizBindingNoContact := bizBinding
	bizBindingNoContact.SpaceID = "unseeded-space"
	bizBindingNoContact.PayerID = "unseeded-space"
	bizBindingNoContact.RequestDigest = models4datatug.PaidSharedProjectCreateDigest("actor", "unseeded-space", "command", cmd.Title, "unseeded-space", "live", BusinessProjectProductID)
	accessOther := access
	accessOther.Scope.SpaceID, accessOther.PayerSpaceID = "unseeded-space", "unseeded-space"
	reader.access = accessOther
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := service.PlanExplicitProjectCreateActivationInTransaction(userCtx, tx, bizBindingNoContact, sharedTestTime)
		if err == nil {
			t.Fatal("expected error when owner contact not found in space")
		}
		return nil
	})
	reader.access = access

	// 3f. at.Before(observedAt) (lines 235-237)
	calls := 0
	service.now = func() time.Time {
		calls++
		if calls > 1 {
			return sharedTestTime.Add(-time.Hour)
		}
		return sharedTestTime
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := service.PlanExplicitProjectCreateActivationInTransaction(userCtx, tx, bizBinding, sharedTestTime)
		if !errors.Is(err, ErrBusinessServiceUnproved) {
			t.Fatalf("expected ErrBusinessServiceUnproved for time before observedAt, got %v", err)
		}
		return nil
	})
	service.now = func() time.Time { return sharedTestTime }

	// 3g. verifyBusinessProjectAccessAt error (lines 238-240: at after access.PaidUntilUTC)
	calls = 0
	service.now = func() time.Time {
		calls++
		if calls > 1 {
			return access.PaidThroughUTC.Add(time.Hour)
		}
		return sharedTestTime
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := service.PlanExplicitProjectCreateActivationInTransaction(userCtx, tx, bizBinding, sharedTestTime)
		if err == nil {
			t.Fatal("expected error when at is after access.PaidThroughUTC")
		}
		return nil
	})
	service.now = func() time.Time { return sharedTestTime }
}

func TestPrepareCreateAuthority_CoverageBranches(t *testing.T) {
	ctx := facade.NewContextWithUserID(context.Background(), "actor")
	cmd := sharedCommand()

	// 1. s == nil (line 258)
	if _, _, _, err := (*SharedProjectService)(nil).prepareCreateAuthority(ctx, SharedProjectCreateBinding{}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable for nil service, got %v", err)
	}

	_, service, _ := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
	binding := paidBindingForCommand(cmd, *service.paid)

	// 2. userCtx.User().GetUserID() != binding.ActorID (line 263)
	wrongUserCtx := facade.NewContextWithUserID(context.Background(), "other-user")
	if _, _, _, err := service.prepareCreateAuthority(wrongUserCtx, binding); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for wrong user, got %v", err)
	}

	// 3. observedAt.IsZero() (line 267)
	service.now = func() time.Time { return time.Time{} }
	if _, _, _, err := service.prepareCreateAuthority(ctx, binding); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for zero time, got %v", err)
	}
	service.now = func() time.Time { return sharedTestTime }

	// 4. s.activation == nil && sharedProjectPortAbsent(s.authority) (line 272)
	serviceNoAct := *service
	serviceNoAct.activation = nil
	serviceNoAct.authority = nil
	if _, _, _, err := serviceNoAct.prepareCreateAuthority(ctx, binding); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable when authority absent, got %v", err)
	}
}

func TestValidatePreparedCreateInTransaction_CoverageBranches(t *testing.T) {
	ctx := context.Background()
	cmd := sharedCommand()
	_, service, _ := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
	binding := paidBindingForCommand(cmd, *service.paid)

	// Non-activating service with validation mismatch (line 296)
	serviceNoAct := *service
	serviceNoAct.activation = nil
	prepared := PreparedSharedProjectCreate{
		Binding:   binding,
		IssuedAt:  sharedTestTime,
		Validator: &sharedAuthority{},
	}

	// Mismatched binding
	preparedMismatch := prepared
	preparedMismatch.Binding.ActorID = "other-actor"
	if err := serviceNoAct.validatePreparedCreateInTransaction(ctx, nil, binding, preparedMismatch, sharedTestTime); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on mismatched binding, got %v", err)
	}
}

func TestApplyExplicitCreateActivation_CoverageBranches(t *testing.T) {
	_, service, userCtx := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
	cmd := sharedCommand()
	binding := paidBindingForCommand(cmd, *service.paid)

	// PlanExplicitProjectCreateActivationInTransaction error in apply (line 316)
	bindingUnauthorized := binding
	bindingUnauthorized.ActorID = "other-actor"
	_ = service.db.RunReadwriteTransaction(context.Background(), func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		err := service.applyExplicitCreateActivation(userCtx, txCtx, tx, bindingUnauthorized, sharedTestTime)
		if !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on unauthorized actor, got %v", err)
		}
		return nil
	})
}

func TestVerifyInitialProtectedProjectBasisInTransaction_CoverageBranches(t *testing.T) {
	ctx := context.Background()
	_, service, userCtx := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
	cmd := sharedCommand()
	binding := paidBindingForCommand(cmd, *service.paid)

	basis := InitialProtectedProjectBasis{Digest: "digest", Allocated: 1}
	authority := activationProtectedProjectBasisAuthority{
		service: service,
		user:    userCtx,
		binding: binding,
		at:      sharedTestTime,
	}

	_ = service.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		// 1. Validation error (line 336: actor mismatch with binding)
		if err := authority.VerifyInitialProtectedProjectBasisInTransaction(txCtx, tx, "mismatched-actor", binding.Mode, binding.Product, binding.PayerID, basis); !errors.Is(err, ErrProtectedProjectQuota) {
			t.Fatalf("expected ErrProtectedProjectQuota on actor mismatch, got %v", err)
		}

		// 2. User ID mismatch (line 339)
		otherUserCtx := facade.NewContextWithUserID(context.Background(), "other-user")
		authOtherUser := authority
		authOtherUser.user = otherUserCtx
		if err := authOtherUser.VerifyInitialProtectedProjectBasisInTransaction(txCtx, tx, binding.ActorID, binding.Mode, binding.Product, binding.PayerID, basis); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on user mismatch, got %v", err)
		}

		// 3. readCurrentPaidProjectAccess error (line 342)
		authBadPayer := authority
		authBadPayer.binding.PayerID = "unregistered-payer"
		if err := authBadPayer.VerifyInitialProtectedProjectBasisInTransaction(txCtx, tx, binding.ActorID, binding.Mode, binding.Product, "unregistered-payer", basis); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on unregistered payer, got %v", err)
		}
		return nil
	})
}

type activationFaultTx struct {
	dal.ReadwriteTransaction
}

func (tx *activationFaultTx) Get(ctx context.Context, r record.Record) error {
	if r != nil && r.Key() != nil && r.Key().Collection() == models4datatug.ProtectedProjectQuotaCollection {
		return errors.New("simulated quota storage outage")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

type activationQueryErrorExecutor struct {
	dal.QueryExecutor
	err error
}

func (q activationQueryErrorExecutor) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return nil, q.err
}
