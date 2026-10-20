// Copyright 2026 Sneat.co
package facade4datatug

import (
	"errors"
	"testing"
	"time"

	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestBusinessProjectService_SharedOwnerLinks(t *testing.T) {
	linksA := paidFixtureOwnerLinks()
	linksB := paidFixtureOwnerLinks()
	linksB.Owner = nil

	// 1. Mismatched links
	if _, err := sharedProBusinessOwnerLinks(ProBusinessSharedProjectOptions{
		Pro:      PaidSharedProjectOptions{ContactLinks: linksA},
		Business: BusinessSharedProjectOptions{ContactLinks: linksB},
	}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on mismatched links, got %v", err)
	}

	// 2. Both nil
	if _, err := sharedProBusinessOwnerLinks(ProBusinessSharedProjectOptions{
		Pro:      PaidSharedProjectOptions{ContactLinks: nil},
		Business: BusinessSharedProjectOptions{ContactLinks: nil},
	}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on both nil links, got %v", err)
	}

	// 3. Pro nil, Business non-nil
	got, err := sharedProBusinessOwnerLinks(ProBusinessSharedProjectOptions{
		Pro:      PaidSharedProjectOptions{ContactLinks: nil},
		Business: BusinessSharedProjectOptions{ContactLinks: linksA},
	})
	if err != nil || got != linksA {
		t.Fatalf("expected business links when pro is nil, got %v, err=%v", got, err)
	}

	// 4. Pro non-nil, Business nil
	got, err = sharedProBusinessOwnerLinks(ProBusinessSharedProjectOptions{
		Pro:      PaidSharedProjectOptions{ContactLinks: linksA},
		Business: BusinessSharedProjectOptions{ContactLinks: nil},
	})
	if err != nil || got != linksA {
		t.Fatalf("expected pro links when business is nil, got %v, err=%v", got, err)
	}

	// 5. Equal links
	got, err = sharedProBusinessOwnerLinks(ProBusinessSharedProjectOptions{
		Pro:      PaidSharedProjectOptions{ContactLinks: linksA},
		Business: BusinessSharedProjectOptions{ContactLinks: linksA},
	})
	if err != nil || got != linksA {
		t.Fatalf("expected pro links when both are equal, got %v, err=%v", got, err)
	}
}

func TestNewProBusinessSharedProjectService_ValidationErrors(t *testing.T) {
	db, _, pro := paidCreateFixture(t)
	access := validPaymentusBusinessAccess(sharedTestTime)
	access.Scope.SpaceID, access.PayerSpaceID = "space", "space"
	reader := &businessCurrentServiceReader{access: access}
	validOpts := ProBusinessSharedProjectOptions{
		Pro: pro,
		Business: BusinessSharedProjectOptions{
			AccessPolicy:  BusinessProjectAccessPolicy{GrantVersion: "business-project-v1", Mode: contract4paymentus.ModeLive},
			ServiceReader: reader,
		},
	}
	authority := &sharedAuthority{}
	now := func() time.Time { return sharedTestTime }

	// 1. Pro.validate() != nil
	opts1 := validOpts
	opts1.Pro.Mode = ""
	if _, err := NewProBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, opts1); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on invalid pro mode, got %v", err)
	}

	// 2. Business.AccessPolicy.validate() != nil
	opts2 := validOpts
	opts2.Business.AccessPolicy.GrantVersion = ""
	if _, err := NewProBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, opts2); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on invalid access policy, got %v", err)
	}

	// 3. ServiceReader == nil
	opts3 := validOpts
	opts3.Business.ServiceReader = nil
	if _, err := NewProBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, opts3); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on nil service reader, got %v", err)
	}

	// 4. db == nil
	if _, err := NewProBusinessSharedProjectService(nil, &sharedCounterIDs{}, authority, now, validOpts); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on nil db, got %v", err)
	}

	// 5. ids == nil
	if _, err := NewProBusinessSharedProjectService(db, nil, authority, now, validOpts); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on nil ids, got %v", err)
	}

	// 6. now == nil
	if _, err := NewProBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, nil, validOpts); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on nil now, got %v", err)
	}

	// 7. authority == nil without activation
	if _, err := NewProBusinessSharedProjectService(db, &sharedCounterIDs{}, nil, now, validOpts); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on nil authority, got %v", err)
	}

	// 8. ownerOptions error: mismatched links
	opts8 := validOpts
	badLinks := paidFixtureOwnerLinks()
	badLinks.Owner = nil
	opts8.Business.ContactLinks = badLinks
	if _, err := NewProBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, opts8); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on mismatched owner links, got %v", err)
	}

	// 9. snapshotProjectOwnerLinks error: invalid catalog
	opts9 := validOpts
	brokenCatalogLinks := paidFixtureOwnerLinks()
	brokenCatalogLinks.Roles.Roles = nil
	opts9.Pro.ContactLinks = brokenCatalogLinks
	opts9.Business.ContactLinks = nil
	if _, err := NewProBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, opts9); err == nil {
		t.Fatal("expected error on broken catalog links")
	}

	// 10. NewBusinessProjectAccessVerifier error: reader mode != policy mode
	opts10 := validOpts
	opts10.Business.AccessPolicy.Mode = contract4paymentus.ModeTest
	if _, err := NewProBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, opts10); err == nil {
		t.Fatal("expected error on mode mismatch in access verifier")
	}

	// 11. Success
	s, err := NewProBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, validOpts)
	if err != nil || s == nil {
		t.Fatalf("expected success, got %v, err=%v", s, err)
	}
}

func TestNewActivatingProBusinessSharedProjectService_Errors(t *testing.T) {
	db, _, pro := paidCreateFixture(t)
	access := validPaymentusBusinessAccess(sharedTestTime)
	access.Scope.SpaceID, access.PayerSpaceID = "space", "space"
	reader := &businessCurrentServiceReader{access: access}
	validOpts := ProBusinessSharedProjectOptions{
		Pro: pro,
		Business: BusinessSharedProjectOptions{
			AccessPolicy:  BusinessProjectAccessPolicy{GrantVersion: "business-project-v1", Mode: contract4paymentus.ModeLive},
			ServiceReader: reader,
		},
	}
	now := func() time.Time { return sharedTestTime }

	// snapshotSharedProjectActivation error: empty RequiredRoles
	badActivation := SharedProjectActivationOptions{
		Activator:      &transactionalActivatorProbe{plan: &activationProbe{}},
		RequiredRoles:  nil,
		InventoryQuery: db,
	}
	if _, err := NewActivatingProBusinessSharedProjectService(db, &sharedCounterIDs{}, now, validOpts, badActivation); err == nil {
		t.Fatal("expected error on invalid activation options")
	}
}

func TestNewBusinessSharedProjectService_Errors(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	access := validPaymentusBusinessAccess(sharedTestTime)
	access.Scope.SpaceID, access.PayerSpaceID = "space", "space"
	reader := &businessCurrentServiceReader{access: access}
	authority := &sharedAuthority{}
	now := func() time.Time { return sharedTestTime }

	validOpts := BusinessSharedProjectOptions{
		AccessPolicy:  BusinessProjectAccessPolicy{GrantVersion: "business-project-v1", Mode: contract4paymentus.ModeLive},
		ServiceReader: reader,
		ContactLinks:  paidFixtureOwnerLinks(),
	}

	// 1. AccessPolicy invalid or reader nil
	badOpts1 := validOpts
	badOpts1.AccessPolicy.GrantVersion = ""
	if _, err := NewBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, badOpts1); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on invalid policy, got %v", err)
	}
	badOpts1b := validOpts
	badOpts1b.ServiceReader = nil
	if _, err := NewBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, badOpts1b); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on nil reader, got %v", err)
	}

	// 2. NewSharedProjectService fails: db == nil
	if _, err := NewBusinessSharedProjectService(nil, &sharedCounterIDs{}, authority, now, validOpts); err == nil {
		t.Fatal("expected error on nil db")
	}

	// 3. snapshotProjectOwnerLinks fails: broken catalog
	badOpts3 := validOpts
	brokenCatalog := paidFixtureOwnerLinks()
	brokenCatalog.Roles.Roles = nil
	badOpts3.ContactLinks = brokenCatalog
	if _, err := NewBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, badOpts3); err == nil {
		t.Fatal("expected error on broken catalog links")
	}

	// 4. NewBusinessProjectAccessVerifier fails: mode mismatch
	badOpts4 := validOpts
	badOpts4.AccessPolicy.Mode = contract4paymentus.ModeTest
	if _, err := NewBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, now, badOpts4); err == nil {
		t.Fatal("expected error on mode mismatch")
	}
}

func TestNewActivatingBusinessSharedProjectService_Errors(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	access := validPaymentusBusinessAccess(sharedTestTime)
	access.Scope.SpaceID, access.PayerSpaceID = "space", "space"
	reader := &businessCurrentServiceReader{access: access}
	now := func() time.Time { return sharedTestTime }

	validOpts := BusinessSharedProjectOptions{
		AccessPolicy:  BusinessProjectAccessPolicy{GrantVersion: "business-project-v1", Mode: contract4paymentus.ModeLive},
		ServiceReader: reader,
		ContactLinks:  paidFixtureOwnerLinks(),
	}
	validActivation := SharedProjectActivationOptions{
		Activator:      &transactionalActivatorProbe{plan: &activationProbe{}},
		RequiredRoles:  []string{"content-admin"},
		InventoryQuery: db,
	}

	// 1. Ports / validation failure (line 128)
	if _, err := NewActivatingBusinessSharedProjectService(nil, &sharedCounterIDs{}, now, validOpts, validActivation); !errors.Is(err, ErrSharedProjectActivationUnavailable) {
		t.Fatalf("expected ErrSharedProjectActivationUnavailable on nil db, got %v", err)
	}
	if _, err := NewActivatingBusinessSharedProjectService(db, nil, now, validOpts, validActivation); !errors.Is(err, ErrSharedProjectActivationUnavailable) {
		t.Fatalf("expected ErrSharedProjectActivationUnavailable on nil ids, got %v", err)
	}
	if _, err := NewActivatingBusinessSharedProjectService(db, &sharedCounterIDs{}, nil, validOpts, validActivation); !errors.Is(err, ErrSharedProjectActivationUnavailable) {
		t.Fatalf("expected ErrSharedProjectActivationUnavailable on nil now, got %v", err)
	}
	badOpts := validOpts
	badOpts.AccessPolicy.GrantVersion = ""
	if _, err := NewActivatingBusinessSharedProjectService(db, &sharedCounterIDs{}, now, badOpts, validActivation); !errors.Is(err, ErrSharedProjectActivationUnavailable) {
		t.Fatalf("expected ErrSharedProjectActivationUnavailable on invalid policy, got %v", err)
	}
	badOptsReader := validOpts
	badOptsReader.ServiceReader = nil
	if _, err := NewActivatingBusinessSharedProjectService(db, &sharedCounterIDs{}, now, badOptsReader, validActivation); !errors.Is(err, ErrSharedProjectActivationUnavailable) {
		t.Fatalf("expected ErrSharedProjectActivationUnavailable on nil reader, got %v", err)
	}

	// 2. snapshotSharedProjectActivation error: empty roles (line 133)
	badAct := validActivation
	badAct.RequiredRoles = nil
	if _, err := NewActivatingBusinessSharedProjectService(db, &sharedCounterIDs{}, now, validOpts, badAct); err == nil {
		t.Fatal("expected error on invalid activation")
	}

	// 3. snapshotProjectOwnerLinks error: broken catalog (line 137)
	badOptsLinks := validOpts
	brokenCatalog := paidFixtureOwnerLinks()
	brokenCatalog.Roles.Roles = nil
	badOptsLinks.ContactLinks = brokenCatalog
	if _, err := NewActivatingBusinessSharedProjectService(db, &sharedCounterIDs{}, now, badOptsLinks, validActivation); !errors.Is(err, ErrSharedProjectActivationUnavailable) {
		t.Fatalf("expected ErrSharedProjectActivationUnavailable on broken catalog, got %v", err)
	}

	// 4. NewBusinessProjectAccessVerifier error: mode mismatch (line 141)
	badOptsMode := validOpts
	badOptsMode.AccessPolicy.Mode = contract4paymentus.ModeTest
	if _, err := NewActivatingBusinessSharedProjectService(db, &sharedCounterIDs{}, now, badOptsMode, validActivation); !errors.Is(err, ErrSharedProjectActivationUnavailable) {
		t.Fatalf("expected ErrSharedProjectActivationUnavailable on access verifier error, got %v", err)
	}
}
