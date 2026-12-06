package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/record"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func pendingBusinessTestFixture(t *testing.T) (dal.DB, *SharedProjectService, *businessCurrentServiceReader, *sharedAuthority, *fakeGitHubSetupPRRepo, GitHubProjectCreateCommand, GitHubProjectCreateResult) {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	seedPaidOwnerContact(t, db, "space")
	access := validPaymentusBusinessAccess(sharedTestTime)
	access.Scope.Mode = subscriptions.ModeTest
	access.Scope.SpaceID = "space"
	access.PayerSpaceID = "space"
	reader := &businessCurrentServiceReader{access: access, mode: subscriptions.ModeTest}
	authority := &sharedAuthority{}
	service, err := NewBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, func() time.Time { return sharedTestTime }, BusinessSharedProjectOptions{AccessPolicy: BusinessProjectAccessPolicy{GrantVersion: "business-project-test-v1", Mode: subscriptions.ModeTest}, ServiceReader: reader, ContactLinks: paidFixtureOwnerLinks()})
	if err != nil {
		t.Fatal(err)
	}
	command := githubCommand()
	command.BillingIntent = BillingIntentSpaceBusiness
	command.Source.Project = &models4datatug.GitHubProjectCloneSource{Kind: "github-project", RepositoryID: 330379815, Owner: "datatug", Name: "datatug-demo-project", Folder: "demo-project-1", Branch: "main", Commit: strings.Repeat("c", 40), Tree: strings.Repeat("d", 40)}
	command.Source.TemplateID = "github-project"
	command.Source.TemplateCommit = command.Source.Project.Commit
	command.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{"datatug-project.json": []byte(`{"id":"source","title":"Copied source"}`)}, nil
	}
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open", advanceBaseOnSetup: true}
	result, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil || result.Status != models4datatug.GitHubProjectPendingMerge || result.SetupPR == nil || repo.setupCalls != 1 {
		t.Fatalf("native Business TEST pending PR: result=%+v error=%v writes=%d", result, err, repo.setupCalls)
	}
	return db, service, reader, authority, repo, command, result
}

func TestBusinessPendingSetupPRExactRetryKeepsNativeOwnerProof(t *testing.T) {
	_, service, _, _, repo, command, first := pendingBusinessTestFixture(t)
	retry, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil || retry.SetupPR == nil || *retry.SetupPR != *first.SetupPR || retry.SharedProjectID != first.SharedProjectID || retry.Status != models4datatug.GitHubProjectPendingMerge || repo.setupCalls != 1 {
		t.Fatalf("same-operation pending PR retry: result=%+v error=%v setup writes=%d", retry, err, repo.setupCalls)
	}
}

func TestBusinessPendingSetupPRReplayRejectsChangedProofAndRevokedAuthority(t *testing.T) {
	for _, reason := range []string{"owner authority", "inactive owner contact", "rebound owner contact", "missing reciprocal owner", "current service", "service mode", "repository write", "repository identity", "repository actor", "command actor", "selected Space", "source descriptor", "source access", "expected head", "operation digest"} {
		t.Run(reason, func(t *testing.T) {
			db, service, reader, authority, repo, command, _ := pendingBusinessTestFixture(t)
			contactRecord, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef("space", "owner-contact"))
			switch reason {
			case "owner authority":
				authority.check = func(context.Context, dal.ReadwriteTransaction, SharedProjectCreateBinding, time.Time) error {
					return ErrSharedProjectUnauthorized
				}
			case "inactive owner contact":
				paidUpdate(t, db, contactRecord.Key(), "active", false)
			case "rebound owner contact":
				paidUpdate(t, db, contactRecord.Key(), "userID", "foreign")
			case "missing reciprocal owner":
				paidUpdate(t, db, contactRecord.Key(), "related", nil)
				paidUpdate(t, db, contactRecord.Key(), "relatedIDs", []string{"-"})
			case "current service":
				reader.access.State = contract4paymentus.ServiceCurrentFinancialRefunded
			case "service mode":
				reader.mode = subscriptions.ModeLive
			case "repository write":
				repo.scope.Permission = "read"
			case "repository identity":
				repo.scope.RepositoryID++
			case "repository actor":
				repo.scope.ActorID = "foreign"
			case "command actor":
				command.ActorID = "foreign"
			case "selected Space":
				command.SpaceID = "other-space"
			case "source descriptor":
				source := *command.Source.Project
				source.Commit = strings.Repeat("e", 40)
				command.Source.Project = &source
				command.Source.TemplateCommit = source.Commit
			case "source access":
				command.ReadSource = func(context.Context) (map[string][]byte, error) { return nil, ErrSharedProjectUnauthorized }
			case "expected head":
				command.Source.ExpectedHead = strings.Repeat("e", 40)
			case "operation digest":
				operationRecord, _ := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
				paidUpdate(t, db, operationRecord.Key(), "requestDigest", "changed-digest")
			}
			if _, err := service.CreateGitHubProject(context.Background(), command, repo); err == nil || repo.setupCalls != 1 || repo.commitCount != 0 {
				t.Fatalf("%s: error=%v setup writes=%d base writes=%d", reason, err, repo.setupCalls, repo.commitCount)
			}
		})
	}
}

func TestPendingCreationReplayPurposeDoesNotAuthorizeOrdinaryAccessOrTerminalStates(t *testing.T) {
	db, service, _, _, repo, command, created := pendingBusinessTestFixture(t)
	if _, err := service.ResolveGitHubProject(context.Background(), "actor", 123, "owner", "repo", "datatug"); err == nil {
		t.Fatal("pending project became readable")
	}
	if _, err := service.AuthorizeGitHubProjectWrite(context.Background(), "actor", 123, "owner", "repo", "datatug"); err == nil {
		t.Fatal("pending project gained write permission")
	}
	queryRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createBaseHead}
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", querySaveRequest(), queryRepo); err == nil || queryRepo.commits != 0 {
		t.Fatal("pending project saved a query")
	}
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(command.SpaceID, created.SharedProjectID)
	if err := db.Get(context.Background(), projectRecord); err != nil {
		t.Fatal(err)
	}
	ref := projectFixtureRef(command.SpaceID, created.SharedProjectID)
	for _, status := range []string{models4datatug.GitHubProjectInitializing, models4datatug.GitHubProjectPendingMerge, models4datatug.GitHubProjectReady, models4datatug.GitHubProjectClosedUnmerged, models4datatug.GitHubProjectNeedsReview, "unknown"} {
		t.Run(status, func(t *testing.T) {
			snapshot := *project
			snapshot.Status = status
			if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				_, ordinaryErr := readLinkedProjectAdmissionForBusinessMode(ctx, tx, ref, &snapshot, string(subscriptions.ModeTest))
				if (ordinaryErr == nil) != (status == models4datatug.GitHubProjectReady) {
					t.Fatalf("ordinary read %s: %v", status, ordinaryErr)
				}
				_, replayErr := readLinkedProjectAdmissionForMode(ctx, tx, ref, &snapshot, string(subscriptions.ModeTest), linkedProjectAdmissionCreateReplay)
				allowed := status == models4datatug.GitHubProjectReady || status == models4datatug.GitHubProjectInitializing || status == models4datatug.GitHubProjectPendingMerge
				if (replayErr == nil) != allowed {
					t.Fatalf("creation replay %s: %v", status, replayErr)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	snapshot := *project
	snapshot.Status = models4datatug.GitHubProjectReady
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		for _, purposes := range [][]linkedProjectAdmissionPurpose{{linkedProjectAdmissionPurpose(255)}, {linkedProjectAdmissionReadyOnly, linkedProjectAdmissionCreateReplay}} {
			if _, err := readLinkedProjectAdmissionForMode(ctx, tx, ref, &snapshot, string(subscriptions.ModeTest), purposes...); err == nil {
				t.Fatal("unknown/ambiguous purpose accepted")
			}
		}
		if _, err := readLinkedProjectAdmissionForMode(ctx, tx, ref, &snapshot, string(subscriptions.ModeTest), linkedProjectAdmissionReadyOnly); err != nil {
			t.Fatalf("explicit ordinary read: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPendingOwnerReplayFailsClosedOnLegacyACLGraphAndReadFailures(t *testing.T) {
	unavailable := errors.New("current owner evidence unavailable")
	for _, reason := range []string{"owner port absent", "malformed owner proof", "legacy public access", "legacy user ACL", "rebound proof", "invalid owner graph", "owner role removed", "contact read failed", "reciprocal read failed"} {
		t.Run(reason, func(t *testing.T) {
			db, service, _, _, _, command, created := pendingBusinessTestFixture(t)
			receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(command.SpaceID, command.OperationID)
			if err := db.Get(context.Background(), receiptRecord); err != nil {
				t.Fatal(err)
			}
			owner := receipt.OwnerContact
			binding := SharedProjectCreateBinding{ActorID: command.ActorID, SpaceID: command.SpaceID, CommandID: command.OperationID, RequestDigest: receipt.RequestDigest, PayerID: receipt.PayerID, Mode: receipt.Mode, Product: receipt.Product}
			projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(command.SpaceID, created.SharedProjectID)
			if err := db.Get(context.Background(), projectRecord); err != nil {
				t.Fatal(err)
			}
			want := ErrSharedProjectConflict
			switch reason {
			case "owner port absent":
				service.ownerLinks = nil
			case "malformed owner proof":
				owner.Role = ""
			case "legacy public access":
				paidUpdate(t, db, projectRecord.Key(), "access", "public")
			case "legacy user ACL":
				paidUpdate(t, db, projectRecord.Key(), "userIDs", []string{"actor"})
			case "rebound proof":
				owner.Role = "role-b"
			case "invalid owner graph":
				paidUpdate(t, db, projectRecord.Key(), "relatedIDs", nil)
			case "owner role removed":
				project.Related["contactus"]["contacts"]["owner-contact"].RolesOfItem = nil
				paidUpdate(t, db, projectRecord.Key(), "related", project.Related)
				want = ErrSharedProjectUnauthorized
			case "contact read failed":
				service.ownerLinks.contacts = businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
					return ProjectContactState{}, unavailable
				})
				want = unavailable
			case "reciprocal read failed":
				want = unavailable
			}
			if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				if reason == "reciprocal read failed" {
					contactRecord, _ := models4datatug.NewProjectContactLinkageRecord(owner.Contact)
					reads := 0
					tx = sharedQueryReadFaultTx{ReadTransaction: tx, projectKey: contactRecord.Key().String(), projectReads: &reads, projectErr: unavailable}
				}
				if err := service.verifyProjectOwnerReplay(ctx, tx, binding, created.SharedProjectID, owner); !errors.Is(err, want) {
					t.Fatalf("%s returned %v; want %v", reason, err, want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	db := sneatcoretesting.NewMemoryDB()
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := readLinkedProjectAdmissionForBusinessMode(ctx, tx, projectFixtureRef("space", "missing"), &models4datatug.SharedLinkedProject{}, string(subscriptions.ModeTest))
		if !record.IsNotFound(err) {
			t.Fatalf("missing admission returned %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
