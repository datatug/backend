package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestBusinessProjectAdmission(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	spaceID := "test-space"
	projectID := "test-project"

	binding := SharedProjectCreateBinding{
		Mode:          "live",
		Product:       BusinessProjectProductID,
		PayerID:       spaceID,
		SpaceID:       spaceID,
		ActorID:       "actor-1",
		CommandID:     "cmd-1",
		RequestDigest: "digest-1",
	}

	ownerContact := models4datatug.ProjectOwnerContactProof{
		Version:        1,
		Contact:        contactFixtureRef(spaceID, "contact-1"),
		Role:           "owner",
		CatalogVersion: "v1",
	}

	access := SpaceServiceAccess{
		Mode:                "live",
		ServiceID:           BusinessProjectServiceID,
		PayerSpaceID:        spaceID,
		ProductID:           BusinessProjectProductID,
		PlanID:              BusinessMonthlyPlanID,
		State:               "active",
		GrantVersion:        "grant-v1",
		UnlimitedProjects:   true,
		UnlimitedContacts:   true,
		PaidUntilUTC:        now.Add(24 * time.Hour),
		OwnerSubscriptionID: "sub-1",
		OwnerGeneration:     1,
		OwnerRevision:       1,
		PaidServiceProofID:  "proof-1",
	}

	t.Run("readNewBusinessProjectAllocation", func(t *testing.T) {
		db := sneatcoretesting.NewMemoryDB()

		// Non-business binding
		err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			badBinding := binding
			badBinding.Product = "other-product"
			return readNewBusinessProjectAllocation(txCtx, tx, badBinding, projectID)
		})
		if !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized, got %v", err)
		}

		// Clean DB -> returns nil
		err = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return readNewBusinessProjectAllocation(txCtx, tx, binding, projectID)
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		// Existing admission record -> conflict
		if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return writeBusinessProjectAdmission(txCtx, tx, binding, projectID, now, ownerContact, access)
		}); err != nil {
			t.Fatal(err)
		}

		err = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return readNewBusinessProjectAllocation(txCtx, tx, binding, projectID)
		})
		if !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("expected ErrSharedProjectConflict, got %v", err)
		}

		// DB error on Get
		want := errors.New("simulated read error")
		err = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			mock := mockRWTx{ReadwriteTransaction: tx, getErr: want}
			return readNewBusinessProjectAllocation(txCtx, mock, binding, projectID)
		})
		if !errors.Is(err, want) {
			t.Fatalf("expected error %v, got %v", want, err)
		}
	})

	t.Run("writeBusinessProjectAdmission", func(t *testing.T) {
		db := sneatcoretesting.NewMemoryDB()

		// Unauthorized when access mismatch
		err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			badAccess := access
			badAccess.State = "suspended"
			return writeBusinessProjectAdmission(txCtx, tx, binding, projectID, now, ownerContact, badAccess)
		})
		if !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized, got %v", err)
		}

		// Invalid admission data -> conflict
		err = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			badOwner := ownerContact
			badOwner.Version = 0
			return writeBusinessProjectAdmission(txCtx, tx, binding, projectID, now, badOwner, access)
		})
		if !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("expected ErrSharedProjectConflict, got %v", err)
		}

		// Successful write
		err = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return writeBusinessProjectAdmission(txCtx, tx, binding, projectID, now, ownerContact, access)
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("verifyBusinessProjectAdmissionReplay", func(t *testing.T) {
		db := sneatcoretesting.NewMemoryDB()

		// Record not found
		err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return verifyBusinessProjectAdmissionReplay(txCtx, tx, binding, projectID)
		})
		if !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("expected ErrSharedProjectConflict, got %v", err)
		}

		// Write valid admission
		if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return writeBusinessProjectAdmission(txCtx, tx, binding, projectID, now, ownerContact, access)
		}); err != nil {
			t.Fatal(err)
		}

		// Valid replay
		err = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return verifyBusinessProjectAdmissionReplay(txCtx, tx, binding, projectID)
		})
		if err != nil {
			t.Fatalf("unexpected replay error: %v", err)
		}

		// Replay mismatch
		err = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			mismatched := binding
			mismatched.ActorID = "other-actor"
			return verifyBusinessProjectAdmissionReplay(txCtx, tx, mismatched, projectID)
		})
		if !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("expected ErrSharedProjectConflict, got %v", err)
		}
	})
}
