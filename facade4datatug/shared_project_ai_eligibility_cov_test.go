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
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

func TestKnownPlanEndReason(t *testing.T) {
	for _, reason := range []string{"unpaid", "paused", "canceled", "refunded"} {
		if !knownPlanEndReason(reason) {
			t.Fatalf("expected knownPlanEndReason(%q) = true", reason)
		}
	}
	for _, reason := range []string{"", "unknown", "other"} {
		if knownPlanEndReason(reason) {
			t.Fatalf("expected knownPlanEndReason(%q) = false", reason)
		}
	}
}

func TestReadGitHubProjectAIEligibility_ValidationAndErrors(t *testing.T) {
	ctx := context.Background()

	// 1. Nil service / missing fields (line 43)
	if _, err := (*SharedProjectService)(nil).ReadGitHubProjectAIEligibility(ctx, "actor", 123, "owner", "name", "folder"); !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("expected ErrProjectAIEligibilityUnavailable for nil service, got %v", err)
	}

	f, _ := paidSharedProjectWithReader(t)

	// 2. Zero time (line 47)
	f.service.now = func() time.Time { return time.Time{} }
	if _, err := f.service.ReadGitHubProjectAIEligibility(ctx, "actor", 123, "owner", "name", "folder"); !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("expected ErrProjectAIEligibilityUnavailable for zero time, got %v", err)
	}
	f.service.now = func() time.Time { return sharedTestTime }

	// 3. Locator not ready (line 56)
	locatorRecord, locator := models4datatug.NewGitHubProjectLocatorRecord(123, "folder")
	locator.Version = 1
	locator.RepositoryID = 123
	locator.Status = models4datatug.GitHubProjectPendingMerge
	locator.SpaceID = "space"
	locator.ProjectID = "project-1"
	locator.Folder = "folder"
	locator.CreatedAt = time.Now().UTC()
	if err := f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, locatorRecord)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ReadGitHubProjectAIEligibility(ctx, "actor", 123, "owner", "name", "folder"); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("expected ErrSharedProjectConflict for pending locator, got %v", err)
	}

	// 4. Project record Get error (line 60)
	locator.Status = models4datatug.GitHubProjectReady
	locator.ProjectID = "non-existent-project"
	if err := f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, locatorRecord)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ReadGitHubProjectAIEligibility(ctx, "actor", 123, "owner", "name", "folder"); err == nil {
		t.Fatalf("expected error for non-existent project")
	}

	// 5. Binding mismatch (line 64)
	locator.ProjectID = f.project.ItemRef.ItemID
	_ = f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, locatorRecord)
	})
	// f.project in paidSharedProjectWithReader is not GitHub storage
	if _, err := f.service.ReadGitHubProjectAIEligibility(ctx, "actor", 123, "owner", "name", "folder"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for storage mismatch, got %v", err)
	}

	// 6. verifyGitHubAdmissionSource nil admission (line 195)
	if err := verifyGitHubAdmissionSource(ctx, nil, nil, nil); !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("expected ErrProjectAIEligibilityUnavailable for nil admission, got %v", err)
	}
}

func TestReadProjectAIEligibility_UncoveredBranches(t *testing.T) {
	ctx := context.Background()
	f, _ := paidSharedProjectWithReader(t)

	// 1. Zero time (line 100)
	f.service.now = func() time.Time { return time.Time{} }
	if _, err := f.service.readProjectAIEligibility(ctx, "reader", string(f.project.SpaceID), f.project.ItemRef.ItemID); !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("expected ErrProjectAIEligibilityUnavailable for zero time, got %v", err)
	}
	f.service.now = func() time.Time { return sharedTestTime }

	// 2. Storage is GitHub (line 109)
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(string(f.project.SpaceID), f.project.ItemRef.ItemID)
	if err := f.db.Get(ctx, projectRecord); err != nil {
		t.Fatal(err)
	}
	origStorage := project.Storage
	project.Storage = models4datatug.GithubStoreID
	_ = f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, projectRecord)
	})
	if _, err := f.service.readProjectAIEligibility(ctx, "reader", string(f.project.SpaceID), f.project.ItemRef.ItemID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for github storage, got %v", err)
	}

	// 3. Access not protected (line 112)
	project.Storage = origStorage
	project.Access = "public"
	_ = f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, projectRecord)
	})
	if _, err := f.service.readProjectAIEligibility(ctx, "reader", string(f.project.SpaceID), f.project.ItemRef.ItemID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for public access, got %v", err)
	}
}

func TestReadCurrentProjectMemberForBusinessMode_UncoveredBranches(t *testing.T) {
	ctx := context.Background()
	f, _ := paidSharedProjectWithReader(t)

	ref := contract4linkage.RelationshipEntityRef{
		SpaceID: f.project.SpaceID,
		ItemRef: contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: f.project.ItemRef.ItemID},
	}
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(string(f.project.SpaceID), f.project.ItemRef.ItemID)
	if err := f.db.Get(ctx, projectRecord); err != nil {
		t.Fatal(err)
	}

	// 1. actorID == "" (line 159)
	err := f.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := readCurrentProjectMemberForBusinessMode(txCtx, tx, *f.service.ownerLinks, nil, ref, project, "", "live")
		return err
	})
	if !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for empty actorID, got %v", err)
	}

	// 2. contact from different SpaceID (line 171)
	project.Related["contactus"]["contacts"]["c1@other-space"] = &contract4linkage.RelatedItem{
		RolesOfItem: map[string]*contract4linkage.RelationshipRole{"role-b": {}},
	}
	err = f.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		adm, err := readCurrentProjectMemberForBusinessMode(txCtx, tx, *f.service.ownerLinks, nil, ref, project, "reader", "live")
		if err != nil || adm == nil {
			t.Fatalf("unexpected error with other space contact: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 3. ReadCurrentProjectContact error (line 175)
	origContacts := f.service.ownerLinks.contacts
	f.service.ownerLinks.contacts = faultContactsPort{err: errors.New("simulated contact error")}
	err = f.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := readCurrentProjectMemberForBusinessMode(txCtx, tx, *f.service.ownerLinks, nil, ref, project, "reader", "live")
		return err
	})
	if !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("expected ErrProjectAIEligibilityUnavailable on contact error, got %v", err)
	}
	f.service.ownerLinks.contacts = origContacts
}

func TestReadGitHubProjectAIEligibility_FullCoverage(t *testing.T) {
	ctx := context.Background()
	db, service, _ := querySaveFixture(t)
	created, err := service.CreateGitHubProject(ctx, githubCommand(), githubRepo())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Success on GitHub project with Pro plan
	elig, err := service.ReadGitHubProjectAIEligibility(ctx, "actor", 123, "owner", "repo", "datatug")
	if err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	if !elig.AIAllowed {
		t.Fatalf("expected AIAllowed=true, got %+v", elig)
	}

	// 2. readCurrentGitHubProjectMember error (line 69: actor unauthorized)
	if _, err := service.ReadGitHubProjectAIEligibility(ctx, "unknown-actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for unknown actor, got %v", err)
	}

	// 3. verifyGitHubAdmissionSource error (line 72: mismatched branch between receipt and project)
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord("space", created.SharedProjectID)
	if err := db.Get(ctx, projectRecord); err != nil {
		t.Fatal(err)
	}
	origBranch := project.GitHub.Branch
	project.GitHub.Branch = "other-branch"
	paidUpdate(t, db, projectRecord.Key(), "github", project.GitHub)
	if _, err := service.ReadGitHubProjectAIEligibility(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("expected ErrProjectAIEligibilityUnavailable for mismatched branch, got %v", err)
	}
	project.GitHub.Branch = origBranch
	paidUpdate(t, db, projectRecord.Key(), "github", project.GitHub)

	// 5. Business project admission produces empty eligibility and nil error
	dbBiz, _, pro := paidCreateFixture(t)
	seedPaidOwnerContact(t, dbBiz, "personal-1")
	access := validPaymentusBusinessAccess(sharedTestTime)
	access.Scope.SpaceID, access.PayerSpaceID = "personal-1", "personal-1"
	reader := &businessCurrentServiceReader{access: access}
	bizService, err := NewProBusinessSharedProjectService(dbBiz, &sharedCounterIDs{}, &sharedAuthority{}, func() time.Time { return sharedTestTime }, ProBusinessSharedProjectOptions{
		Pro: pro, Business: BusinessSharedProjectOptions{AccessPolicy: BusinessProjectAccessPolicy{GrantVersion: "business-v1", Mode: contract4paymentus.ModeLive}, ServiceReader: reader},
	})
	if err != nil {
		t.Fatal(err)
	}
	bizCmd := githubCommand()
	bizCmd.SpaceID = "personal-1"
	bizCmd.BillingIntent = BillingIntentSpaceBusiness
	_, err = bizService.CreateGitHubProject(ctx, bizCmd, githubRepo())
	if err != nil {
		t.Fatalf("create Business GitHub project: %v", err)
	}

	eligBiz, err := bizService.ReadGitHubProjectAIEligibility(ctx, "actor", 123, "owner", "repo", "datatug")
	if err != nil || eligBiz.AIAllowed {
		t.Fatalf("expected AIAllowed=false and nil err for Business admission, got %+v, %v", eligBiz, err)
	}

	// 4. Pro admission with s.paid == nil (line 83)
	origPaid := service.paid
	service.paid = nil
	service.business = bizService.business
	if _, err := service.ReadGitHubProjectAIEligibility(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("expected ErrProjectAIEligibilityUnavailable when s.paid == nil, got %v", err)
	}
	service.paid = origPaid
	service.business = nil
}

func TestReadCurrentProjectMemberForBusinessMode_AdditionalErrors(t *testing.T) {
	ctx := context.Background()

	// 0. len(roles) == 0 (line 171)
	f0, _ := paidSharedProjectWithReader(t)
	ref0 := contract4linkage.RelationshipEntityRef{
		SpaceID: f0.project.SpaceID,
		ItemRef: contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: f0.project.ItemRef.ItemID},
	}
	projectRecord0, project0 := models4datatug.NewSharedLinkedProjectRecord(string(f0.project.SpaceID), f0.project.ItemRef.ItemID)
	if err := f0.db.Get(ctx, projectRecord0); err != nil {
		t.Fatal(err)
	}
	project0.Related["contactus"]["contacts"]["c0@space"] = &contract4linkage.RelatedItem{
		RolesOfItem: map[string]*contract4linkage.RelationshipRole{},
	}
	err := f0.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := readCurrentProjectMemberForBusinessMode(txCtx, tx, *f0.service.ownerLinks, nil, ref0, project0, "non-existent", "live")
		return err
	})
	if !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized with empty roles contact present, got %v", err)
	}

	// 1. readProjectContactRoles error (line 167): invalid role in catalog
	f1, _ := paidSharedProjectWithReader(t)
	ref1 := contract4linkage.RelationshipEntityRef{
		SpaceID: f1.project.SpaceID,
		ItemRef: contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: f1.project.ItemRef.ItemID},
	}
	projectRecord1, project1 := models4datatug.NewSharedLinkedProjectRecord(string(f1.project.SpaceID), f1.project.ItemRef.ItemID)
	if err := f1.db.Get(ctx, projectRecord1); err != nil {
		t.Fatal(err)
	}
	project1.Related["contactus"]["contacts"]["c1@space"] = &contract4linkage.RelatedItem{
		RolesOfItem: map[string]*contract4linkage.RelationshipRole{"unknown-role": {}},
	}
	err = f1.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := readCurrentProjectMemberForBusinessMode(txCtx, tx, *f1.service.ownerLinks, nil, ref1, project1, "reader", "live")
		return err
	})
	if !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on invalid catalog role, got %v", err)
	}

	// 2. graphItem edge roles mismatch (line 186)
	f2, _ := paidSharedProjectWithReader(t)
	ref2 := contract4linkage.RelationshipEntityRef{
		SpaceID: f2.project.SpaceID,
		ItemRef: contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: f2.project.ItemRef.ItemID},
	}
	projectRecord2, project2 := models4datatug.NewSharedLinkedProjectRecord(string(f2.project.SpaceID), f2.project.ItemRef.ItemID)
	if err := f2.db.Get(ctx, projectRecord2); err != nil {
		t.Fatal(err)
	}
	contactRef := contactFixtureRef(string(f2.project.SpaceID), "reader-contact")
	r, _ := models4datatug.NewProjectContactLinkageRecord(contactRef)
	var contactVal projectContactFixture
	if err := f2.db.Get(ctx, record.NewRecordWithData(r.Key(), &contactVal)); err != nil {
		t.Fatal(err)
	}
	// Tamper with graph so edge roles don't match (rolesOf(edge, false) checks RolesToItem)
	contactVal.Related["datatug"]["projects"][f2.project.ItemRef.ItemID].RolesToItem = map[string]*contract4linkage.RelationshipRole{"other-role": {}}
	_ = f2.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, record.NewRecordWithData(r.Key(), &contactVal))
	})
	err = f2.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := readCurrentProjectMemberForBusinessMode(txCtx, tx, *f2.service.ownerLinks, nil, ref2, project2, "reader", "live")
		return err
	})
	if !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("expected ErrProjectAIEligibilityUnavailable on graphItem role mismatch, got %v", err)
	}
}

func TestReadCurrentPaidSponsorAccess_AdditionalErrors(t *testing.T) {
	ctx := context.Background()
	f, _ := paidSharedProjectWithReader(t)
	opts := *f.service.paid

	// -1. ReadOwner error (line 213)
	injectedErr := errors.New("simulated read owner failure")
	optsBadOwner := opts
	optsBadOwner.Owner = &mockPlanOwnerFenceReader{err: injectedErr}
	err := f.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := readCurrentPaidSponsorAccess(txCtx, tx, optsBadOwner, "personal-1", sharedTestTime)
		return err
	})
	if !errors.Is(err, injectedErr) {
		t.Fatalf("expected injectedErr, got %v", err)
	}

	// 0. f.Mode != o.Mode (line 216)
	badModeOwner := &mockPlanOwnerFenceReader{fence: PlanOwnerFence{Mode: "wrong-mode"}}
	optsBadMode := opts
	optsBadMode.Owner = badModeOwner
	err = f.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := readCurrentPaidSponsorAccess(txCtx, tx, optsBadMode, "personal-1", sharedTestTime)
		return err
	})
	if !errors.Is(err, ErrPlanEffectUnproved) {
		t.Fatalf("expected ErrPlanEffectUnproved on mode mismatch, got %v", err)
	}

	// 1. readPlanApplication error (line 220)
	_ = f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		faultTx1 := &sharedFaultTx{ReadwriteTransaction: tx, failGet: 2}
		_, err := readCurrentPaidSponsorAccess(txCtx, faultTx1, opts, "personal-1", sharedTestTime)
		if err == nil {
			t.Fatal("expected error on readPlanApplication failure")
		}
		return nil
	})

	// 2. readPublicPlan error (line 227)
	_ = f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		faultTx2 := &sharedFaultTx{ReadwriteTransaction: tx, failGet: 3}
		_, err := readCurrentPaidSponsorAccess(txCtx, faultTx2, opts, "personal-1", sharedTestTime)
		if err == nil {
			t.Fatal("expected error on readPublicPlan failure")
		}
		return nil
	})

	// 3. !exists on public plan (line 230)
	planKey := models4datatug.NewCurrentPlanKey("personal-1")
	_ = f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, planKey)
	})
	err = f.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := readCurrentPaidSponsorAccess(txCtx, tx, opts, "personal-1", sharedTestTime)
		return err
	})
	if !errors.Is(err, ErrPlanEffectUnproved) {
		t.Fatalf("expected ErrPlanEffectUnproved when plan doesn't exist, got %v", err)
	}

	// 4. Limits resolution/model validation failure (line 240)
	f4, _ := paidSharedProjectWithReader(t)
	paidUpdate(t, f4.db, models4datatug.NewCurrentPlanKey("personal-1"), "aiExtraQuestions", -1)
	err = f4.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := readCurrentPaidSponsorAccess(txCtx, tx, *f4.service.paid, "personal-1", sharedTestTime)
		return err
	})
	if !errors.Is(err, ErrPlanEffectUnproved) {
		t.Fatalf("expected ErrPlanEffectUnproved on negative aiExtraQuestions, got %v", err)
	}
}

type mockPlanOwnerFenceReader struct {
	fence PlanOwnerFence
	err   error
}

func (m *mockPlanOwnerFenceReader) ReadOwner(_ context.Context, _ dal.ReadTransaction, _, _, _ string) (PlanOwnerFence, error) {
	return m.fence, m.err
}
