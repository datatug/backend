package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/strongo/aichat/ai"
)

func TestDetectiveAI_ScopeAndPortsCoverage(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "ai-cov-demo"})
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor"
	spaceID := ref.SpaceID
	projectID := ref.ProjectID

	// 1. aiProjectScope error branches
	if _, err := aiProjectScope(actor, HostedAIProjectRef{Storage: "sqlite", SpaceID: spaceID, Project: projectID}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on non-firestore storage, got %v", err)
	}
	if _, err := aiProjectScope(actor, HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: "bad/space", Project: projectID}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on invalid space ID, got %v", err)
	}
	if _, err := aiProjectScope("", HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on empty actor, got %v", err)
	}

	scope, err := aiProjectScope(actor, HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID})
	if err != nil {
		t.Fatal(err)
	}
	ports := hostedAIPorts{s: service, space: spaceID, scope: scope}

	// 2. stagedAIStore.Get
	staged := &stagedAIStore{}
	if _, err := staged.Get(ctx, "any"); !errors.Is(err, detective.ErrNotFound) {
		t.Fatalf("expected ErrNotFound from stagedAIStore.Get, got %v", err)
	}

	// 3. hostedAIPorts.Get edge branches
	if _, err := ports.Get(ctx, "bad/id"); !errors.Is(err, detectiveai.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on bad ID in ports.Get, got %v", err)
	}

	// 4. hostedAIPorts.getInTx edge branches
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		var p detectiveai.Proposal
		if err := ports.getInTx(txCtx, tx, "non-existent-prop", &p); !errors.Is(err, detective.ErrNotFound) {
			t.Fatalf("expected ErrNotFound from getInTx, got %v", err)
		}
		if err := ports.getInTx(txCtx, tx, "bad/id", &p); !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid from getInTx on bad id, got %v", err)
		}
		return nil
	})

	// 5. hostedAIPorts.Save edge branches
	if err := ports.Save(ctx, detectiveai.Proposal{Scope: detectiveai.Scope{Key: "other-scope"}, ID: "prop1"}); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from Save on scope mismatch, got %v", err)
	}
	if err := ports.Save(ctx, detectiveai.Proposal{Scope: scope, ID: "bad/id"}); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from Save on bad ID, got %v", err)
	}

	// 6. hostedAIPorts.authorizeProposalInTx edge branches
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		noSaveAccess := sharedProjectQueryAccess{CanSave: false}
		if err := ports.authorizeProposalInTx(txCtx, tx, noSaveAccess, detectiveai.Proposal{}); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized from authorizeProposalInTx on CanSave=false, got %v", err)
		}
		saveAccess := sharedProjectQueryAccess{CanSave: true, CanRun: false, Environments: []string{"demo"}}
		// Run draft with nil Run
		if err := ports.authorizeProposalInTx(txCtx, tx, saveAccess, detectiveai.Proposal{
			Draft: detectiveai.Draft{Kind: detectiveai.KindRun},
		}); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized from authorizeProposalInTx on nil Run, got %v", err)
		}
		// Run draft with unauthorized environment
		if err := ports.authorizeProposalInTx(txCtx, tx, saveAccess, detectiveai.Proposal{
			Draft: detectiveai.Draft{Kind: detectiveai.KindRun, Run: &detectiveai.RunDraft{Environment: "prod"}},
		}); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized on unauthorized environment, got %v", err)
		}
		// Run draft with admitted environment but CanRun=false
		if err := ports.authorizeProposalInTx(txCtx, tx, saveAccess, detectiveai.Proposal{
			Draft: detectiveai.Draft{Kind: detectiveai.KindRun, Run: &detectiveai.RunDraft{Environment: "demo"}},
		}); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized on CanRun=false, got %v", err)
		}
		return nil
	})

	// 7. hostedAIPorts.authorizeRunSourcesInTx & authorizeQueryReceiptInTx
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Environments: []string{"demo"}}
		if err := ports.authorizeRunSourcesInTx(txCtx, tx, access, "non-existent-check", "demo"); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized from authorizeRunSourcesInTx on missing check, got %v", err)
		}
		if err := ports.authorizeQueryReceiptInTx(txCtx, tx, access, "invalid//query"); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized from authorizeQueryReceiptInTx on bad query id, got %v", err)
		}
		if err := ports.authorizeQueryReceiptInTx(txCtx, tx, access, "missing-query"); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized from authorizeQueryReceiptInTx on missing query, got %v", err)
		}
		return nil
	})

	// 8. AuthorizeSources & PriorReceipt edge branches
	if err := ports.AuthorizeSources(ctx, detectiveai.Scope{Key: "different"}, nil); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from AuthorizeSources on scope mismatch, got %v", err)
	}
	if _, _, err := ports.PriorReceipt(ctx, detectiveai.Scope{Key: "different"}, "op1"); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from PriorReceipt on scope mismatch, got %v", err)
	}
	if _, found, err := ports.PriorReceipt(ctx, scope, "non-existent-op"); err != nil || found {
		t.Fatalf("expected not found from PriorReceipt on non-existent op, got found=%v err=%v", found, err)
	}

	// 9. AIProposals edge branches
	var nilService *DetectiveService
	if _, err := nilService.AIProposals(ctx, actor, spaceID, projectID, ""); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid from nilService.AIProposals, got %v", err)
	}
	if _, err := service.AIProposals(ctx, "", spaceID, projectID, ""); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on empty actor, got %v", err)
	}
	if _, err := service.AIProposals(ctx, actor, spaceID, projectID, "bad/cursor"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on bad cursor, got %v", err)
	}

	// 10. AIReview edge branches
	if _, err := service.AIReview(ctx, actor, HostedAIReview{
		HostedAIProjectRef: HostedAIProjectRef{Storage: "bad"},
	}); err == nil {
		t.Fatal("expected error from AIReview on bad storage")
	}
	if _, err := service.AIReview(ctx, actor, HostedAIReview{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		Type:               "draft",
		Draft:              nil,
	}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid from AIReview on nil draft, got %v", err)
	}
	if _, err := service.AIReview(ctx, actor, HostedAIReview{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		Type:               "draft",
		Draft:              &detectiveai.ReviewedDraftRequest{},
		Context:            &detectiveai.ContextReviewRequest{},
	}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid from AIReview on draft with context, got %v", err)
	}
	if _, err := service.AIReview(ctx, actor, HostedAIReview{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		Type:               "context",
		Context:            nil,
	}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid from AIReview on nil context, got %v", err)
	}
	if _, err := service.AIReview(ctx, actor, HostedAIReview{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		Type:               "unknown-type",
	}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid from AIReview on unknown type, got %v", err)
	}

	// 11. AIConfirm edge branches
	if _, err := service.AIConfirm(ctx, actor, HostedAIConfirm{
		HostedAIProjectRef: HostedAIProjectRef{Storage: "bad"},
	}); err == nil {
		t.Fatal("expected error from AIConfirm on bad storage")
	}

	// 12. AIGenerate validation edge branches
	if _, err := service.AIGenerate(ctx, actor, HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: "bad"},
	}, nil); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid from AIGenerate on bad storage, got %v", err)
	}
	if _, err := service.AIGenerate(ctx, actor, HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		OperationID:        "op1",
		Text:               "",
	}, nil); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on empty text, got %v", err)
	}
	if _, err := service.AIGenerate(ctx, actor, HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		OperationID:        "op1",
		Text:               strings.Repeat("a", 17<<10),
	}, nil); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on text > 16KB, got %v", err)
	}
	if _, err := service.AIGenerate(ctx, actor, HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		OperationID:        "op1",
		Text:               "some query",
		CaseID:             "bad/case",
	}, nil); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on bad case ID, got %v", err)
	}
	// Source validations in AIGenerate
	badSources := [][]detectiveai.Source{
		{{ID: "s1", Kind: "other", Revision: "user-supplied", Text: "t"}},
		{{ID: "s1", Kind: "paste", Revision: "wrong-rev", Text: "t"}},
		{{ID: "catalog", Kind: "paste", Revision: "user-supplied", Text: "t"}},
		{{ID: "case-1", Kind: "paste", Revision: "user-supplied", Text: "t"}},
	}
	for _, sources := range badSources {
		if _, err := service.AIGenerate(ctx, actor, HostedAIGenerate{
			HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
			OperationID:        "op-src",
			Text:               "prompt",
			Sources:            sources,
		}, nil); !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid on bad source %+v, got %v", sources, err)
		}
	}
}

func TestDetectiveAIDispatch_Coverage(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "dispatch-cov-demo"})
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor"
	spaceID := ref.SpaceID
	projectID := ref.ProjectID

	scope, err := aiProjectScope(actor, HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID})
	if err != nil {
		t.Fatal(err)
	}
	ports := hostedAIPorts{s: service, space: spaceID, scope: scope}

	// 1. Dispatch unauthorized command validation (line 25)
	badCommands := []detectiveai.Command{
		{Scope: detectiveai.Scope{Key: "other"}},
		{Scope: scope, Proposal: detectiveai.Proposal{Scope: detectiveai.Scope{Key: "other"}}},
		{Scope: scope, Proposal: detectiveai.Proposal{Scope: scope}, Binding: detective.OperationBinding{Project: "mismatch"}},
		{Scope: scope, Proposal: detectiveai.Proposal{Scope: scope}, Binding: detective.OperationBinding{Project: scope.Key, Actor: "other"}},
		{Scope: scope, Proposal: detectiveai.Proposal{Scope: scope, ID: "p1"}, Binding: detective.OperationBinding{Project: scope.Key, Actor: scope.Actor, ResourceID: "p2"}},
		{Scope: scope, Proposal: detectiveai.Proposal{Scope: scope, ID: "p1"}, Binding: detective.OperationBinding{Project: scope.Key, Actor: scope.Actor, ResourceID: "p1"}, OperationID: ""},
	}
	for _, cmd := range badCommands {
		if _, err := ports.Dispatch(ctx, cmd); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized from Dispatch on %+v, got %v", cmd, err)
		}
	}

	// 2. aiExistingVersion branches
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if v := ports.aiExistingVersion(txCtx, tx, models4datatug.DetectiveChecksCollection, "bad/id"); v != -1 {
			t.Fatalf("expected -1 from aiExistingVersion on bad id, got %d", v)
		}
		if v := ports.aiExistingVersion(txCtx, tx, models4datatug.DetectiveChecksCollection, "non-existent"); v != 0 {
			t.Fatalf("expected 0 from aiExistingVersion on non-existent, got %d", v)
		}
		return nil
	})

	// 3. saveConfirmedQueryInTx error branches
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Environments: []string{"demo"}}
		// nil query draft
		if _, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: nil}},
		}, access); !errors.Is(err, detectiveai.ErrInvalid) {
			t.Fatalf("expected ErrInvalid on nil query draft, got %v", err)
		}
		// bad query ID
		if _, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: &detectiveai.QueryDraft{ID: "invalid//query"}}},
		}, access); err == nil {
			t.Fatal("expected error on invalid query ID")
		}
		// expected revision on non-existent query
		if _, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: &detectiveai.QueryDraft{ID: "folder/q1", ExpectedRevision: "rev-1"}}},
		}, access); !errors.Is(err, detectiveai.ErrStale) {
			t.Fatalf("expected ErrStale on non-existent query with expected revision, got %v", err)
		}
		return nil
	})

	// 4. aiQueryTemplateInTx edge branches
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Environments: []string{"demo"}}
		if _, err := ports.aiQueryTemplateInTx(txCtx, tx, "", datatug.QueryTypeTugQL, access); !errors.Is(err, detectiveai.ErrInvalid) {
			t.Fatalf("expected ErrInvalid on empty selector, got %v", err)
		}
		if _, err := ports.aiQueryTemplateInTx(txCtx, tx, strings.Repeat("a", 129), datatug.QueryTypeTugQL, access); !errors.Is(err, detectiveai.ErrInvalid) {
			t.Fatalf("expected ErrInvalid on long selector, got %v", err)
		}
		if _, err := ports.aiQueryTemplateInTx(txCtx, tx, "non-existent-selector", datatug.QueryTypeTugQL, access); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized on unmatched selector, got %v", err)
		}
		return nil
	})

	// 5. validateAIQuerySource error branches
	if err := validateAIQuerySource(datatug.QueryDefWithFolderPath{
		QueryDef: datatug.QueryDef{Type: "sql"},
	}); !errors.Is(err, detectiveai.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on non-tugql query, got %v", err)
	}
	if err := validateAIQuerySource(datatug.QueryDefWithFolderPath{
		QueryDef: datatug.QueryDef{Type: datatug.QueryTypeTugQL, Federation: nil},
	}); !errors.Is(err, detectiveai.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on nil federation, got %v", err)
	}

	// 6. dispatchRun error branches
	if _, err := ports.dispatchRun(ctx, detectiveai.Command{
		Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Run: nil}},
	}); !errors.Is(err, detectiveai.ErrInvalid) {
		t.Fatalf("expected ErrInvalid from dispatchRun on nil draft run, got %v", err)
	}

	// 7. aiRunConfirmation.accept error branches
	conf := aiRunConfirmation{
		ports: ports,
		command: detectiveai.Command{
			Scope:       scope,
			OperationID: "op-conf-err",
			Proposal:    detectiveai.Proposal{ID: "p1", Digest: "d1"},
		},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		// proposal not found in getInTx
		if err := conf.accept(txCtx, tx, time.Now().UTC(), "run-1"); err == nil {
			t.Fatal("expected error from accept when proposal not found")
		}
		return nil
	})
}

func TestDetectiveAI_AdditionalBranches(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "ai-add-branches-demo"})
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor"
	spaceID := ref.SpaceID
	projectID := ref.ProjectID
	scope, _ := aiProjectScope(actor, HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID})
	ports := hostedAIPorts{s: service, space: spaceID, scope: scope}

	// 1. Invalid doc in proposals collection -> ErrUnauthorized (lines 83-84, 99-100)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, "bad-prop-doc")
		doc.Version = 1
		doc.Revision = 2 // doc.Validate succeeds, but getInTx checks doc.Revision != 1 -> ErrUnauthorized
		doc.Kind = models4datatug.DetectiveAIProposalsCollection
		doc.ID = "bad-prop-doc"
		doc.SpaceID = spaceID
		doc.ProjectID = projectID
		doc.Payload = []byte(`{}`)
		doc.UpdatedAt = time.Now().UTC()
		return tx.Set(txCtx, r)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ports.Get(ctx, "bad-prop-doc"); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from ports.Get, got %v", err)
	}
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		var p detectiveai.Proposal
		if err := ports.getInTx(txCtx, tx, "bad-prop-doc", &p); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized from ports.getInTx, got %v", err)
		}
		return nil
	})

	// 2. ports.Save duplicate proposal ID -> ErrConflict (line 127)
	snap, _ := ports.Current(ctx, scope)
	prop := detectiveai.Proposal{
		ID:    "dup-prop-id",
		Scope: scope,
		Basis: detectiveai.Snapshot{CatalogRevision: snap.CatalogRevision},
		Draft: detectiveai.Draft{Kind: detectiveai.KindQuery, Query: &detectiveai.QueryDraft{ID: "detective/invoice-list"}},
	}
	if err := ports.Save(ctx, prop); err != nil {
		t.Fatal(err)
	}
	if err := ports.Save(ctx, prop); !errors.Is(err, detective.ErrConflict) {
		t.Fatalf("expected detective.ErrConflict on duplicate proposal ID, got %v", err)
	}

	// 3. ports.authorizeRunSourcesInTx branches (lines 197, 201, 205)
	checkNonStep := detective.Check{
		ID:    "non-query-step-check",
		Title: "Non query step check",
		Steps: []detective.Step{{ID: "s1", Kind: "check", CheckID: "validate-invoice-list"}},
	}
	badQueryStepCheck := detective.Check{
		ID:    "bad-query-step-check",
		Title: "Bad query step check",
		Steps: []detective.Step{{ID: "s1", Kind: "query", QueryID: "bad//query"}},
	}
	missingQueryStepCheck := detective.Check{
		ID:    "missing-query-step-check",
		Title: "Missing query step check",
		Steps: []detective.Step{{ID: "s1", Kind: "query", QueryID: "folder/missing"}},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r1, d1 := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, "non-query-step-check")
		_ = writeDetectiveDocument(txCtx, tx, r1, d1, spaceID, projectID, models4datatug.DetectiveChecksCollection, "non-query-step-check", 1, checkNonStep, time.Now().UTC())
		r2, d2 := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, "bad-query-step-check")
		_ = writeDetectiveDocument(txCtx, tx, r2, d2, spaceID, projectID, models4datatug.DetectiveChecksCollection, "bad-query-step-check", 1, badQueryStepCheck, time.Now().UTC())
		r3, d3 := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, "missing-query-step-check")
		_ = writeDetectiveDocument(txCtx, tx, r3, d3, spaceID, projectID, models4datatug.DetectiveChecksCollection, "missing-query-step-check", 1, missingQueryStepCheck, time.Now().UTC())
		return nil
	})
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, _ := service.detectiveAccess(txCtx, tx, actor, spaceID, projectID, false)
		if err := ports.authorizeRunSourcesInTx(txCtx, tx, access, "non-query-step-check", "demo"); err != nil {
			t.Fatalf("expected nil for non-query step, got %v", err)
		}
		if err := ports.authorizeRunSourcesInTx(txCtx, tx, access, "bad-query-step-check", "demo"); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized on bad step query ID, got %v", err)
		}
		if err := ports.authorizeRunSourcesInTx(txCtx, tx, access, "missing-query-step-check", "demo"); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized on missing step query, got %v", err)
		}
		return nil
	})

	// 4. AIProposals with corrupt document payload (lines 359-360)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, "corrupt-prop-doc")
		doc.Version = 1
		doc.Revision = 1
		doc.Kind = models4datatug.DetectiveAIProposalsCollection
		doc.ID = "corrupt-prop-doc"
		doc.SpaceID = spaceID
		doc.ProjectID = projectID
		doc.Payload = []byte(`{"id": 12345}`)
		doc.UpdatedAt = time.Now().UTC()
		return tx.Set(txCtx, r)
	})
	if _, err := service.AIProposals(ctx, actor, spaceID, projectID, ""); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on corrupt proposal in AIProposals, got %v", err)
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, "corrupt-prop-doc")
		return tx.Delete(txCtx, r.Key())
	})

	// 5. AIGenerate: Case with excerpt > 16KB -> ErrDetectiveCapacity (lines 467-468)
	bigFindings := make([]detective.Finding, 500)
	for i := range bigFindings {
		bigFindings[i] = detective.Finding{ID: fmt.Sprintf("f-%d", i), Text: strings.Repeat("x", 100), Status: "confirmed"}
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCasesCollection, "big-case")
		c := detective.Case{ID: "big-case", Version: 1, Title: "Big case", Findings: bigFindings}
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveCasesCollection, "big-case", 1, c, time.Now().UTC())
	})
	provider := &hostedAIProvider{draft: detectiveai.Draft{Kind: detectiveai.KindRun, Title: "Run", Run: &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "demo"}}}
	_, err = service.AIGenerate(ctx, actor, HostedAIGenerate{
		Storage: "firestore", SpaceID: spaceID, Project: projectID, OperationID: "big-case-gen-op",
		Text: "help", CaseID: "big-case",
	}, provider)
	if !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity on >16KB case, got %v", err)
	}

	// AssistantText + hint breaks 16KB (line 442)
	nearMaxText := strings.Repeat("a", (16<<10)-100)
	_, _ = service.AIGenerate(ctx, actor, HostedAIGenerate{
		Storage: "firestore", SpaceID: spaceID, Project: projectID, OperationID: "near-max-text-op",
		Text: nearMaxText,
	}, provider)

	// 6. Dispatch edge branches (lines 50, 60 in detective_ai_dispatch.go)
	freshSnap, _ := ports.Current(ctx, scope)
	validProp := detectiveai.Proposal{
		ID: "disp-prop-1", Scope: scope, Digest: "d-disp-1",
		Basis: detectiveai.Snapshot{CatalogRevision: freshSnap.CatalogRevision},
		Draft: detectiveai.Draft{Kind: detectiveai.KindQuery, Query: &detectiveai.QueryDraft{ID: "folder/q-disp", Title: "Q", Text: "SELECT 1"}},
	}
	if err := ports.Save(ctx, validProp); err != nil {
		t.Fatal(err)
	}
	// Digest mismatch (line 50)
	badDigestCmd := detectiveai.Command{
		Scope: scope, OperationID: "disp-bad-digest-op",
		Proposal: detectiveai.Proposal{ID: validProp.ID, Scope: scope, Digest: "mismatch-digest"},
		Binding:  detective.OperationBinding{Action: "ai-confirm-query", Project: scope.Key, Actor: scope.Actor, ResourceID: validProp.ID, PayloadDigest: "d-disp-1"},
	}
	if _, err := ports.Dispatch(ctx, badDigestCmd); !errors.Is(err, detectiveai.ErrInvalid) {
		t.Fatalf("expected ErrInvalid on proposal digest mismatch, got %v", err)
	}
	// Stale catalog revision (line 60): insert proposal with old revision directly
	staleProp := detectiveai.Proposal{
		ID: "stale-prop-1", Scope: scope, Digest: "d-stale-1",
		Basis: detectiveai.Snapshot{CatalogRevision: "old-rev"},
		Draft: detectiveai.Draft{Kind: detectiveai.KindQuery, Query: &detectiveai.QueryDraft{ID: "folder/q-disp", Title: "Q", Text: "SELECT 1"}},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, staleProp.ID)
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, staleProp.ID, 1, staleProp, time.Now().UTC())
	})
	staleCmd := detectiveai.Command{
		Scope: scope, OperationID: "disp-stale-rev-op",
		Proposal: staleProp,
		Binding:  detective.OperationBinding{Action: "ai-confirm-query", Project: scope.Key, Actor: scope.Actor, ResourceID: staleProp.ID, PayloadDigest: "d-stale-1"},
	}
	if _, err := ports.Dispatch(ctx, staleCmd); !errors.Is(err, detectiveai.ErrStale) {
		t.Fatalf("expected ErrStale on stale catalog revision, got %v", err)
	}

	// 7. saveConfirmedQueryInTx: connection ID mismatch (line 215) and validation error (line 235)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Environments: []string{"demo"}}
		// Existing query with different connection ID
		folder, qID, _ := splitDetectiveQueryID("detective/invoice-list")
		rq, storedQ := models4datatug.NewSharedProjectQueryRecord(ports.space, ports.scope.Project, folder, qID)
		_ = tx.Get(ctx, rq)
		mismatchConnCmd := detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: &detectiveai.QueryDraft{
				ID: "detective/invoice-list", ExpectedRevision: storedQ.Revision, ConnectionID: "other-conn",
			}}},
		}
		if _, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, mismatchConnCmd, access); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized on connection ID mismatch, got %v", err)
		}
		// Invalid query candidate text
		invalidQueryCmd := detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: &detectiveai.QueryDraft{
				ID: "folder/new-invalid-q", Type: "tugql", Title: "", Text: "", // empty title/text invalid
			}}},
		}
		if _, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, invalidQueryCmd, access); !errors.Is(err, detectiveai.ErrInvalid) {
			t.Fatalf("expected ErrInvalid on invalid candidate, got %v", err)
		}
		return nil
	})

	// 8. aiRunConfirmation.accept error branches (lines 400, 407, 417)
	runProp := detectiveai.Proposal{
		ID: "run-prop-1", Scope: scope, Digest: "d-run-prop-1",
		Basis: detectiveai.Snapshot{CatalogRevision: "wrong-rev"},
		Draft: detectiveai.Draft{Kind: detectiveai.KindRun, Run: &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "demo"}},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, runProp.ID)
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, runProp.ID, 1, runProp, time.Now().UTC())
	})
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		// Digest mismatch (line 407)
		badConf := aiRunConfirmation{
			ports: ports,
			command: detectiveai.Command{
				Scope:       scope,
				OperationID: "op-conf-bad-dig",
				Proposal:    detectiveai.Proposal{ID: runProp.ID, Digest: "mismatch"},
			},
		}
		if err := badConf.accept(txCtx, tx, time.Now().UTC(), "run-1"); !errors.Is(err, detectiveai.ErrInvalid) {
			t.Fatalf("expected ErrInvalid on digest mismatch in accept, got %v", err)
		}
		// Stale catalog revision (line 417)
		staleConf := aiRunConfirmation{
			ports: ports,
			command: detectiveai.Command{
				Scope:       scope,
				OperationID: "op-conf-stale-rev",
				Proposal:    runProp,
			},
		}
		if err := staleConf.accept(txCtx, tx, time.Now().UTC(), "run-1"); !errors.Is(err, detectiveai.ErrStale) {
			t.Fatalf("expected ErrStale on stale catalog revision in accept, got %v", err)
		}
		return nil
	})
	// Receipt already exists (line 400)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, rcpt := models4datatug.NewDetectiveReceiptRecord(spaceID, projectID, actor, "op-conf-dup-rcpt")
		*rcpt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: spaceID, ProjectID: projectID, ActorID: actor, OperationID: "op-conf-dup-rcpt"}
		return tx.Insert(txCtx, r)
	})
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		dupRcptConf := aiRunConfirmation{
			ports: ports,
			command: detectiveai.Command{
				Scope:       scope,
				OperationID: "op-conf-dup-rcpt",
				Proposal:    runProp,
			},
		}
		if err := dupRcptConf.accept(txCtx, tx, time.Now().UTC(), "run-1"); !errors.Is(err, detective.ErrConflict) {
			t.Fatalf("expected ErrConflict on duplicate receipt in accept, got %v", err)
		}
		return nil
	})

	// 9. aiExistingVersion with bad ID returns -1 (lines 182-183) and existing doc returns revision (line 188)
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if v := ports.aiExistingVersion(txCtx, tx, models4datatug.DetectiveChecksCollection, "bad//id"); v != -1 {
			t.Fatalf("expected -1 on invalid id in aiExistingVersion, got %d", v)
		}
		if v := ports.aiExistingVersion(txCtx, tx, models4datatug.DetectiveChecksCollection, "validate-invoice-list"); v != 1 {
			t.Fatalf("expected 1 for existing check revision, got %d", v)
		}
		if v := ports.aiExistingVersion(txCtx, tx, models4datatug.DetectiveChecksCollection, "non-existent-check"); v != 0 {
			t.Fatalf("expected 0 for absent check, got %d", v)
		}
		return nil
	})

	// 10. applyConfirmedInTx case draft edge branches (lines 142-143, 169-170)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCasesCollection, "disp-case-1")
		c := detective.Case{ID: "disp-case-1", Version: 1, Status: "active", Title: "Disp case"}
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveCasesCollection, "disp-case-1", 1, c, time.Now().UTC())
	})
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access, _ := service.detectiveAccess(txCtx, tx, actor, spaceID, projectID, false)
		// ExpectedVersion mismatch -> ErrStale
		caseEditMismatchCmd := detectiveai.Command{
			Proposal: detectiveai.Proposal{
				Draft: detectiveai.Draft{
					Kind: detectiveai.KindCase,
					Case: &detectiveai.CaseEdit{
						CaseID:          "disp-case-1",
						ExpectedVersion: 999,
					},
				},
			},
		}
		if _, _, err := ports.applyConfirmedInTx(txCtx, tx, caseEditMismatchCmd, access); !errors.Is(err, detectiveai.ErrStale) {
			t.Fatalf("expected ErrStale on case version mismatch, got %v", err)
		}
		// Invalid candidate status -> detectorError (ErrDetectiveInvalid)
		invalidStatusCmd := detectiveai.Command{
			Proposal: detectiveai.Proposal{
				Draft: detectiveai.Draft{
					Kind: detectiveai.KindCase,
					Case: &detectiveai.CaseEdit{
						CaseID:          "disp-case-1",
						ExpectedVersion: 1,
						Status:          "invalid-status-xyz",
					},
				},
			},
		}
		if _, _, err := ports.applyConfirmedInTx(txCtx, tx, invalidStatusCmd, access); !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid on invalid status in applyConfirmedInTx, got %v", err)
		}
		return nil
	})

	// 12. ports.Get and ports.Save remaining branches (lines 83, 124)
	unauthProp := detectiveai.Proposal{
		ID:    "unauth-prop-id",
		Scope: scope,
		Draft: detectiveai.Draft{Kind: detectiveai.KindRun, Run: &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "unauth-env"}},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, unauthProp.ID)
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, unauthProp.ID, 1, unauthProp, time.Now().UTC())
	})
	if _, err := ports.Get(ctx, "unauth-prop-id"); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on unauth proposal in Get, got %v", err)
	}
	// ports.Save with unauthorized source
	propBadSrc := detectiveai.Proposal{
		ID:      "bad-src-save-prop",
		Scope:   scope,
		Basis:   detectiveai.Snapshot{CatalogRevision: freshSnap.CatalogRevision},
		Sources: []detectiveai.SourceEvidence{{ID: "unauth", Kind: "unknown"}},
	}
	if err := ports.Save(ctx, propBadSrc); err == nil {
		t.Fatal("expected error on bad source in Save")
	}

	// 13. PriorReceipt branches (lines 301, 305, 311)
	// Receipt with Run kind where Run == nil (line 305)
	nilRunProp := detectiveai.Proposal{
		ID:    "nil-run-prop",
		Scope: scope,
		Draft: detectiveai.Draft{Kind: detectiveai.KindRun, Run: nil},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, nilRunProp.ID)
		_ = writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, nilRunProp.ID, 1, nilRunProp, time.Now().UTC())
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(spaceID, projectID, actor, "nil-run-receipt-op")
		respBytes, _ := json.Marshal(detectiveai.Receipt{ProposalID: nilRunProp.ID, ResourceID: "run-nil"})
		*receipt = models4datatug.DetectiveReceipt{
			Version:     1,
			SpaceID:     spaceID,
			ProjectID:   projectID,
			ActorID:     actor,
			OperationID: "nil-run-receipt-op",
			Action:      "ai-confirm-run",
			Response:    respBytes,
			CreatedAt:   time.Now().UTC(),
		}
		return tx.Insert(txCtx, rr)
	})
	if _, _, err := ports.PriorReceipt(ctx, scope, "nil-run-receipt-op"); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on nil run in PriorReceipt, got %v", err)
	}

	// Receipt with Run kind where acceptance missing (line 311)
	validRunProp := detectiveai.Proposal{
		ID:    "missing-acc-run-prop",
		Scope: scope,
		Draft: detectiveai.Draft{Kind: detectiveai.KindRun, Run: &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "demo"}},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, validRunProp.ID)
		_ = writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, validRunProp.ID, 1, validRunProp, time.Now().UTC())
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(spaceID, projectID, actor, "missing-acc-receipt-op")
		respBytes, _ := json.Marshal(detectiveai.Receipt{ProposalID: validRunProp.ID, ResourceID: "run-missing-acc"})
		*receipt = models4datatug.DetectiveReceipt{
			Version:     1,
			SpaceID:     spaceID,
			ProjectID:   projectID,
			ActorID:     actor,
			OperationID: "missing-acc-receipt-op",
			Action:      "ai-confirm-run",
			Response:    respBytes,
			CreatedAt:   time.Now().UTC(),
		}
		return tx.Insert(txCtx, rr)
	})
	if _, _, err := ports.PriorReceipt(ctx, scope, "missing-acc-receipt-op"); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on missing acceptance in PriorReceipt, got %v", err)
	}

	// 14. dispatchRun runAction error branch (line 376)
	badRunCmd := detectiveai.Command{
		Scope:       scope,
		OperationID: "bad-dispatch-run-op",
		Proposal: detectiveai.Proposal{
			Scope: scope,
			Draft: detectiveai.Draft{Kind: detectiveai.KindRun, Run: &detectiveai.RunDraft{CheckID: "", Environment: ""}}, // empty check ID invalid
		},
	}
	if _, err := ports.dispatchRun(ctx, badRunCmd); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on bad dispatch run, got %v", err)
	}

	// 15. aiQueryTemplateInTx branches: queryType mismatch (line 307), unadmitted source (line 326)
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Environments: []string{"demo"}}
		// queryType mismatch (SQL vs TugQL)
		if _, err := ports.aiQueryTemplateInTx(txCtx, tx, "detective/invoice-list", datatug.QueryTypeSQL, access); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized on queryType mismatch, got %v", err)
		}
		// unadmitted source (demo=false without bindings)
		unadmittedAccess := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: false, Environments: []string{"demo"}}
		if _, err := ports.aiQueryTemplateInTx(txCtx, tx, "detective/invoice-list", datatug.QueryTypeTugQL, unadmittedAccess); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized on unadmitted template access, got %v", err)
		}
		return nil
	})
}

type covFailingAIProvider struct {
	err error
}

func (*covFailingAIProvider) Name() string { return "cov-failing" }
func (p *covFailingAIProvider) Stream(_ context.Context, _ ai.ChatRequest) iter.Seq2[ai.Event, error] {
	return func(yield func(ai.Event, error) bool) {
		yield(ai.Event{}, p.err)
	}
}

type faultQueryTx struct {
	dal.ReadTransaction
}

func (f faultQueryTx) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	return nil, errors.New("query execution fault")
}

func TestDetectiveAI_FinalBranches(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "ai-final-demo"})
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor"
	spaceID := ref.SpaceID
	projectID := ref.ProjectID

	scope, err := aiProjectScope(actor, HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID})
	if err != nil {
		t.Fatal(err)
	}
	ports := hostedAIPorts{s: service, space: spaceID, scope: scope}
	freshSnap, err := ports.Current(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Corrupted check in database: tests aiSnapshotInTx error in Save (line 118), Dispatch (line 57), accept (line 414)
	rCheck, checkDoc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, "corrupt-check")
	checkDoc.Payload = []byte("{invalid json")
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, rCheck)
	})
	if err := ports.Save(ctx, detectiveai.Proposal{Scope: scope, ID: "prop-save-corrupt", Basis: freshSnap}); err == nil {
		t.Fatalf("expected error from Save when check record is corrupted")
	}
	dispCmd := detectiveai.Command{
		Scope:       scope,
		OperationID: "disp-corrupt-op",
		Proposal:    detectiveai.Proposal{ID: "prop-save-corrupt", Scope: scope, Digest: "d-disp"},
		Binding:     detective.OperationBinding{Action: "ai-confirm-query", Project: scope.Key, Actor: scope.Actor, ResourceID: "prop-save-corrupt", PayloadDigest: "d-disp"},
	}
	// Seed proposal for Dispatch
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, dispCmd.Proposal.ID)
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, dispCmd.Proposal.ID, 1, dispCmd.Proposal, time.Now().UTC())
	})
	if _, err := ports.Dispatch(ctx, dispCmd); err == nil {
		t.Fatalf("expected error from Dispatch when check record is corrupted")
	}
	// Test accept when aiSnapshotInTx fails (line 414)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		conf := aiRunConfirmation{ports: ports, command: dispCmd}
		if err := conf.accept(txCtx, tx, time.Now().UTC(), "run-1"); err == nil {
			t.Fatalf("expected error from accept when check record is corrupted")
		}
		// Clean up corrupted check
		return tx.Delete(txCtx, rCheck.Key())
	})

	// 2. ensureDetectiveCatalogCapacity in Save (line 127) and AIGenerate capacity check (line 511)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < 200; i++ {
			r, d := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, fmt.Sprintf("cap-prop-%03d", i))
			p := detectiveai.Proposal{ID: fmt.Sprintf("cap-prop-%03d", i), Scope: scope}
			_ = writeDetectiveDocument(txCtx, tx, r, d, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, p.ID, 1, p, time.Now().UTC())
		}
		return nil
	})
	if err := ports.Save(ctx, detectiveai.Proposal{Scope: scope, ID: "prop-exceed-cap", Basis: freshSnap}); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity from Save on 200 proposals, got %v", err)
	}
	// Clean up 180 of the 200 proposals to leave fewer for other tests
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < 200; i++ {
			r, _ := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, fmt.Sprintf("cap-prop-%03d", i))
			_ = tx.Delete(txCtx, r.Key())
		}
		return nil
	})

	// 3. authorizeRunSourcesInTx query missing or invalid (line 201)
	invQ := datatug.QueryDefWithFolderPath{
		ID: "invalid-q", FolderPath: "folder", Type: "TugQL", Title: "Inv", Text: "SELECT 1",
		ConnectionID: "demo-invoices",
		Federation:   &datatug.QueryFederation{Tables: []datatug.QueryFederationTable{{Database: "db", Name: "invoices"}}},
	}
	badCheck2 := detective.Check{ID: "check-missing-query", Version: 1, Title: "Missing", Steps: []detective.Step{{ID: "s2", Kind: "query", QueryID: "folder/invalid-q"}}}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rq, storedQ := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, invQ.FolderPath, invQ.ID)
		*storedQ = models4datatug.SharedProjectQuery{Version: 99, SpaceID: spaceID, ProjectID: projectID, FolderPath: invQ.FolderPath, QueryID: invQ.ID, Query: invQ, Revision: "q1-bad", UpdatedAt: time.Now().UTC()}
		_ = tx.Insert(ctx, rq)
		r2, d2 := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, badCheck2.ID)
		_ = writeDetectiveDocument(txCtx, tx, r2, d2, spaceID, projectID, models4datatug.DetectiveChecksCollection, badCheck2.ID, 1, badCheck2, time.Now().UTC())
		return nil
	})
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Environments: []string{"demo"}}
		// Check with invalid query in DB -> line 201
		if err := ports.authorizeRunSourcesInTx(txCtx, tx, access, badCheck2.ID, "demo"); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized from authorizeRunSourcesInTx on invalid query record, got %v", err)
		}
		return nil
	})

	// 4. PriorReceipt branches:
	// 4a. Proposal with invalid source (line 301)
	invSourceProp := detectiveai.Proposal{
		ID:      "inv-source-prop",
		Scope:   scope,
		Sources: []detectiveai.SourceEvidence{{ID: "s1", Kind: "unknown"}},
		Draft:   detectiveai.Draft{Kind: detectiveai.KindQuery, Query: &detectiveai.QueryDraft{ID: "detective/invoice-list"}},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, invSourceProp.ID)
		_ = writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, invSourceProp.ID, 1, invSourceProp, time.Now().UTC())
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(spaceID, projectID, actor, "inv-source-receipt-op")
		respBytes, _ := json.Marshal(detectiveai.Receipt{ProposalID: invSourceProp.ID, ResourceID: "detective/invoice-list"})
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: spaceID, ProjectID: projectID, ActorID: actor, OperationID: "inv-source-receipt-op", Action: "ai-confirm-query", Response: respBytes, CreatedAt: time.Now().UTC()}
		return tx.Insert(txCtx, rr)
	})
	if _, _, err := ports.PriorReceipt(ctx, scope, "inv-source-receipt-op"); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from PriorReceipt on invalid source, got %v", err)
	}

	// 4b. Proposal with Run kind whose check has missing query (line 319)
	runMissingQProp := detectiveai.Proposal{
		ID:    "run-missing-q-prop",
		Scope: scope,
		Draft: detectiveai.Draft{Kind: detectiveai.KindRun, Run: &detectiveai.RunDraft{CheckID: badCheck2.ID, Environment: "demo"}},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, runMissingQProp.ID)
		_ = writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, runMissingQProp.ID, 1, runMissingQProp, time.Now().UTC())
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(spaceID, projectID, actor, "run-missing-q-op")
		respBytes, _ := json.Marshal(detectiveai.Receipt{ProposalID: runMissingQProp.ID, ResourceID: "run-miss-1"})
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: spaceID, ProjectID: projectID, ActorID: actor, OperationID: "run-missing-q-op", Action: "ai-confirm-run", Response: respBytes, CreatedAt: time.Now().UTC()}
		_ = tx.Insert(txCtx, rr)
		// Acceptance record
		h := sha256.Sum256([]byte(scope.Key + ":" + scope.Actor + ":run-missing-q-op"))
		internalID := "ai-run-" + hex.EncodeToString(h[:16])
		ar, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, internalID)
		*acceptance = models4datatug.DetectiveRunAcceptance{RunID: "run-miss-1"}
		return tx.Insert(txCtx, ar)
	})
	if _, _, err := ports.PriorReceipt(ctx, scope, "run-missing-q-op"); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from PriorReceipt on run check missing query, got %v", err)
	}

	// 4c. Proposal with Query kind whose ResourceID is missing (line 324)
	queryMissProp := detectiveai.Proposal{
		ID:    "query-miss-prop",
		Scope: scope,
		Draft: detectiveai.Draft{Kind: detectiveai.KindQuery, Query: &detectiveai.QueryDraft{ID: "folder/missing"}},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, queryMissProp.ID)
		_ = writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, queryMissProp.ID, 1, queryMissProp, time.Now().UTC())
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(spaceID, projectID, actor, "query-miss-op")
		respBytes, _ := json.Marshal(detectiveai.Receipt{ProposalID: queryMissProp.ID, ResourceID: "folder/missing"})
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: spaceID, ProjectID: projectID, ActorID: actor, OperationID: "query-miss-op", Action: "ai-confirm-query", Response: respBytes, CreatedAt: time.Now().UTC()}
		return tx.Insert(txCtx, rr)
	})
	if _, _, err := ports.PriorReceipt(ctx, scope, "query-miss-op"); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from PriorReceipt on missing query receipt, got %v", err)
	}

	// 5. AIProposals corrupted record (line 359)
	rCorruptProp, docCorruptProp := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, "corrupt-prop-doc")
	docCorruptProp.Payload = []byte("{corrupt json")
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, rCorruptProp)
	})
	if _, err := service.AIProposals(ctx, actor, spaceID, projectID, ""); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable from AIProposals on corrupt doc, got %v", err)
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, rCorruptProp.Key())
	})

	// 6. AIGenerate branches:
	// 6a. Provider returns error (line 474)
	errProvider := &covFailingAIProvider{err: errors.New("ai provider failed")}
	genReq := HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		OperationID:        "gen-err-op",
		Text:               "Generate a check",
	}
	if _, err := service.AIGenerate(ctx, actor, genReq, errProvider); err == nil {
		t.Fatalf("expected error from AIGenerate when provider fails")
	}

	// 6b. Replay proposal with unauthorized environment (line 416)
	unauthReplayProp := detectiveai.Proposal{
		ID:    "unauth-replay-prop",
		Scope: scope,
		Draft: detectiveai.Draft{Kind: detectiveai.KindRun, Run: &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "prod"}},
	}
	replayRespBytes, _ := json.Marshal(detectiveai.Response{Proposals: []detectiveai.Proposal{unauthReplayProp}})
	replayReq := HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		OperationID:        "gen-replay-unauth-op",
		Text:               "Prompt",
		Sources:            []detectiveai.Source{{ID: "paste-1", Kind: "paste", Revision: "user-supplied", Text: "Prompt"}},
	}
	replayDigest, _ := models4datatug.DetectiveRequestDigest(spaceID, projectID, actor, "ai-generate", replayReq)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(spaceID, projectID, actor, replayReq.OperationID)
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: spaceID, ProjectID: projectID, ActorID: actor, OperationID: replayReq.OperationID, Action: "ai-generate", RequestDigest: replayDigest, Response: replayRespBytes, CreatedAt: time.Now().UTC()}
		return tx.Insert(txCtx, rr)
	})
	if _, err := service.AIGenerate(ctx, actor, replayReq, &hostedAIProvider{}); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from AIGenerate replay on unauthorized environment, got %v", err)
	}

	// 6c. Replay proposal with unauthorized source (line 419)
	unauthSourceReplayProp := detectiveai.Proposal{
		ID:      "unauth-source-replay-prop",
		Scope:   scope,
		Sources: []detectiveai.SourceEvidence{{ID: "bad", Kind: "unknown"}},
		Draft:   detectiveai.Draft{Kind: detectiveai.KindQuery, Query: &detectiveai.QueryDraft{ID: "detective/invoice-list"}},
	}
	replaySourceRespBytes, _ := json.Marshal(detectiveai.Response{Proposals: []detectiveai.Proposal{unauthSourceReplayProp}})
	replaySourceReq := HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		OperationID:        "gen-replay-source-op",
		Text:               "Prompt",
		Sources:            []detectiveai.Source{{ID: "paste-1", Kind: "paste", Revision: "user-supplied", Text: "Prompt"}},
	}
	replaySourceDigest, _ := models4datatug.DetectiveRequestDigest(spaceID, projectID, actor, "ai-generate", replaySourceReq)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rr, receipt := models4datatug.NewDetectiveReceiptRecord(spaceID, projectID, actor, replaySourceReq.OperationID)
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: spaceID, ProjectID: projectID, ActorID: actor, OperationID: replaySourceReq.OperationID, Action: "ai-generate", RequestDigest: replaySourceDigest, Response: replaySourceRespBytes, CreatedAt: time.Now().UTC()}
		return tx.Insert(txCtx, rr)
	})
	if _, err := service.AIGenerate(ctx, actor, replaySourceReq, &hostedAIProvider{}); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from AIGenerate replay on unauthorized source, got %v", err)
	}

	// 6e. Provider proposal already exists in DB (line 535)
	existingDraft := detectiveai.Draft{
		Kind:  detectiveai.KindRun,
		Title: "Run invoice reconciliation",
		Run:   &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "demo"},
		Sources: []detectiveai.Provenance{
			{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: 0.9},
		},
	}
	draftProviderExisting := &hostedAIProvider{draft: existingDraft}
	// First generation succeeds and persists proposal
	genReqExisting := HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		OperationID:        "gen-exist-1",
		Text:               "invoice 7",
	}
	resp, err := service.AIGenerate(ctx, actor, genReqExisting, draftProviderExisting)
	if err != nil {
		t.Fatalf("failed first generation: %v", err)
	}
	if len(resp.Proposals) > 0 {
		// Calling writeDetectiveDocument failure with zero time (line 541)
		origNow := service.now
		service.now = func() time.Time { return time.Time{} }
		genReqZeroTime := HostedAIGenerate{
			HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
			OperationID:        "gen-zero-time-op",
			Text:               "invoice 7",
		}
		_, _ = service.AIGenerate(ctx, actor, genReqZeroTime, &hostedAIProvider{draft: existingDraft})
		service.now = origNow
	}

	// 7. Dispatch branches:
	// 7a. CanSave is false (line 33)
	noSavePorts := hostedAIPorts{s: service, space: spaceID, scope: detectiveai.Scope{Actor: "other-user", Key: "other-user:" + spaceID + "/" + projectID, Project: projectID}}
	noSaveCmd := detectiveai.Command{
		Scope:       noSavePorts.scope,
		OperationID: "no-save-disp",
		Proposal:    detectiveai.Proposal{ID: "prop-nosave", Scope: noSavePorts.scope},
		Binding:     detective.OperationBinding{Action: "ai-confirm-query", Project: noSavePorts.scope.Key, Actor: "other-user", ResourceID: "prop-nosave"},
	}
	if _, err := noSavePorts.Dispatch(ctx, noSaveCmd); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from Dispatch on no save access, got %v", err)
	}
	// 7b. Proposal does not exist (line 47)
	missingPropCmd := detectiveai.Command{
		Scope:       scope,
		OperationID: "missing-disp",
		Proposal:    detectiveai.Proposal{ID: "missing-prop-id", Scope: scope},
		Binding:     detective.OperationBinding{Action: "ai-confirm-query", Project: scope.Key, Actor: scope.Actor, ResourceID: "missing-prop-id"},
	}
	if _, err := ports.Dispatch(ctx, missingPropCmd); !errors.Is(err, detective.ErrNotFound) {
		t.Fatalf("expected ErrNotFound from Dispatch on missing proposal, got %v", err)
	}
	// 7c. Proposal with invalid source (line 53)
	dispInvSourceCmd := detectiveai.Command{
		Scope:       scope,
		OperationID: "disp-inv-src-op",
		Proposal:    invSourceProp,
		Binding:     detective.OperationBinding{Action: "ai-confirm-query", Project: scope.Key, Actor: scope.Actor, ResourceID: invSourceProp.ID, PayloadDigest: invSourceProp.Digest},
	}
	if _, err := ports.Dispatch(ctx, dispInvSourceCmd); !errors.Is(err, detectiveai.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized from Dispatch on invalid source, got %v", err)
	}

	// 8. saveConfirmedQueryInTx branches:
	var sampleTugQL string
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		folder, qID, _ := splitDetectiveQueryID("detective/invoice-list")
		rq, storedQ := models4datatug.NewSharedProjectQueryRecord(ports.space, ports.scope.Project, folder, qID)
		_ = tx.Get(ctx, rq)
		sampleTugQL = storedQ.Query.Text
		return nil
	})

	// 8a. Draft with Inputs (lines 231-233)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: true, Environments: []string{"demo"}}
		inputsDraftCmd := detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: &detectiveai.QueryDraft{
				ID: "folder/q-with-inputs", Type: "TugQL", Title: "With Inputs", Text: sampleTugQL,
				ConnectionID: "detective/invoice-list",
				Inputs: []detective.Input{
					{Name: "id", Type: "integer", Required: true, Cardinality: "scalar"},
					{Name: "tags", Type: "string", Required: false, Cardinality: "set"},
				},
			}}},
		}
		if qID, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, inputsDraftCmd, access); err != nil {
			t.Fatalf("failed saveConfirmedQueryInTx with inputs: %v", err)
		} else if qID != "folder/q-with-inputs" {
			t.Fatalf("unexpected qID: %s", qID)
		}
		return nil
	})

	// 8b. Query text > 512KB (line 242)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: true, Environments: []string{"demo"}}
		largeTextDraftCmd := detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: &detectiveai.QueryDraft{
				ID: "folder/q-large", Type: "TugQL", Title: "Large", Text: sampleTugQL + strings.Repeat(" ", 600000),
				ConnectionID: "detective/invoice-list",
			}}},
		}
		if _, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, largeTextDraftCmd, access); !errors.Is(err, detectiveai.ErrInvalid) {
			t.Fatalf("expected ErrInvalid on query text exceeding max bytes, got %v", err)
		}
		return nil
	})

	// 8c. Unadmitted source connection (line 252)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		folder, qID, _ := splitDetectiveQueryID("detective/invoice-list")
		rq, storedQ := models4datatug.NewSharedProjectQueryRecord(ports.space, ports.scope.Project, folder, qID)
		_ = tx.Get(ctx, rq)
		unadmittedConnCmd := detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: &detectiveai.QueryDraft{
				ID: "detective/invoice-list", Type: "TugQL", Title: "Unadmitted", Text: sampleTugQL,
				ConnectionID:     storedQ.Query.ConnectionID,
				ExpectedRevision: storedQ.Revision,
			}}},
		}
		noDemoAccess := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: false, Environments: []string{"demo"}}
		if _, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, unadmittedConnCmd, noDemoAccess); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized on unadmitted query source, got %v", err)
		}
		return nil
	})

	// 8f. verifyQueryProjectWriteService error (line 255)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		folder, qID, _ := splitDetectiveQueryID("detective/invoice-list")
		rq, storedQ := models4datatug.NewSharedProjectQueryRecord(ports.space, ports.scope.Project, folder, qID)
		_ = tx.Get(ctx, rq)
		writeSvcCmd := detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: &detectiveai.QueryDraft{
				ID: "detective/invoice-list", Type: "TugQL", Title: "Write Svc", Text: sampleTugQL,
				ConnectionID:     storedQ.Query.ConnectionID,
				ExpectedRevision: storedQ.Revision,
			}}},
		}
		admittedNonDemoAccess := sharedProjectQueryAccess{
			CanSave: true, CanRun: true, Demo: false, Environments: []string{"demo"},
			EnvironmentSources: map[string][]HostedProjectSourceBinding{
				"demo": {{Origin: storedQ.Query.Federation.OVDBBaseURL, Database: storedQ.Query.Federation.Tables[0].Database, Collection: storedQ.Query.Federation.Tables[0].Name}},
			},
		}
		if _, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, writeSvcCmd, admittedNonDemoAccess); err == nil {
			t.Fatal("expected error from saveConfirmedQueryInTx on unverified write service")
		}
		return nil
	})

	// 8e. candidate.Validate() fails on invalid input name (line 235)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: true, Environments: []string{"demo"}}
		badInputCmd := detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: &detectiveai.QueryDraft{
				ID: "folder/q-bad-input", Type: "TugQL", Title: "Bad Input", Text: sampleTugQL,
				ConnectionID: "detective/invoice-list",
				Inputs:       []detective.Input{{Name: "", Type: "integer"}},
			}}},
		}
		if _, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, badInputCmd, access); !errors.Is(err, detectiveai.ErrInvalid) {
			t.Fatalf("expected ErrInvalid on bad input name in saveConfirmedQueryInTx, got %v", err)
		}
		return nil
	})

	// 8d. stored.Validate() fails when s.now returns zero time (line 263)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: true, Environments: []string{"demo"}}
		origNow := service.now
		calls := 0
		service.now = func() time.Time {
			calls++
			if calls == 3 {
				return time.Time{}
			}
			return origNow()
		}
		zeroTimeCmd := detectiveai.Command{
			Proposal: detectiveai.Proposal{Draft: detectiveai.Draft{Query: &detectiveai.QueryDraft{
				ID: "folder/q-zero-time", Type: "TugQL", Title: "Zero Time", Text: sampleTugQL,
				ConnectionID: "detective/invoice-list",
			}}},
		}
		if _, _, err := ports.saveConfirmedQueryInTx(txCtx, tx, zeroTimeCmd, access); !errors.Is(err, detectiveai.ErrInvalid) {
			t.Fatalf("expected ErrInvalid on zero time in saveConfirmedQueryInTx, got %v", err)
		}
		service.now = origNow
		return nil
	})

	// 9. aiQueryTemplateInTx 2 queries matching same selector (line 329)
	// Add 2 queries with same ConnectionID and Table
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		dup1 := datatug.QueryDefWithFolderPath{
			CreatedAt: "2026-10-01T00:00:00Z", ID: "invoice-list-dup1", FolderPath: "detective", Type: "TugQL", Title: "Dup 1",
			ConnectionID: "demo-invoices",
			Federation:   &datatug.QueryFederation{Tables: []datatug.QueryFederationTable{{Database: "db", Name: "invoices"}}},
		}
		rDup1, storedDup1 := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, dup1.FolderPath, dup1.ID)
		*storedDup1 = models4datatug.SharedProjectQuery{Version: 1, SpaceID: spaceID, ProjectID: projectID, FolderPath: dup1.FolderPath, QueryID: dup1.ID, Query: dup1, Revision: models4datatug.SharedProjectQueryRevision(dup1), UpdatedAt: time.Now().UTC()}
		_ = tx.Insert(ctx, rDup1)

		dup2 := datatug.QueryDefWithFolderPath{
			CreatedAt: "2026-10-01T00:00:00Z", ID: "invoice-list-dup2", FolderPath: "detective", Type: "TugQL", Title: "Dup 2",
			ConnectionID: "demo-invoices",
			Federation:   &datatug.QueryFederation{Tables: []datatug.QueryFederationTable{{Database: "db", Name: "invoices"}}},
		}
		rDup2, storedDup2 := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, dup2.FolderPath, dup2.ID)
		*storedDup2 = models4datatug.SharedProjectQuery{Version: 1, SpaceID: spaceID, ProjectID: projectID, FolderPath: dup2.FolderPath, QueryID: dup2.ID, Query: dup2, Revision: models4datatug.SharedProjectQueryRevision(dup2), UpdatedAt: time.Now().UTC()}
		return tx.Insert(ctx, rDup2)
	})
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: true, Environments: []string{"demo"}}
		if _, err := ports.aiQueryTemplateInTx(txCtx, tx, "demo-invoices", datatug.QueryTypeTugQL, access); !errors.Is(err, detectiveai.ErrInvalid) {
			t.Fatalf("expected ErrInvalid from aiQueryTemplateInTx on ambiguous template match, got %v", err)
		}
		return nil
	})
	// Clean up dup1 and dup2
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rDup1, _ := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, "detective", "invoice-list-dup1")
		rDup2, _ := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, "detective", "invoice-list-dup2")
		_ = tx.Delete(txCtx, rDup1.Key())
		_ = tx.Delete(txCtx, rDup2.Key())
		return nil
	})

	// 9b. aiQueryTemplateInTx invalid query record in DB -> ErrDetectiveUnavailable (line 300)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rBad, storedBad := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, "detective", "000-bad-rec")
		q := datatug.QueryDefWithFolderPath{ID: "000-bad-rec", FolderPath: "detective", Type: "TugQL", Title: "title", CreatedAt: "2026-10-01T00:00:00Z"}
		*storedBad = models4datatug.SharedProjectQuery{
			Version: 1, SpaceID: "other-space", ProjectID: projectID, FolderPath: "detective",
			QueryID: "000-bad-rec", Query: q, Revision: models4datatug.SharedProjectQueryRevision(q),
			UpdatedAt: time.Now().UTC(),
		}
		return tx.Insert(txCtx, rBad)
	}); err != nil {
		t.Fatalf("failed to insert bad record: %v", err)
	}
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: true, Environments: []string{"demo"}}
		if _, err := ports.aiQueryTemplateInTx(txCtx, tx, "demo-invoices", datatug.QueryTypeTugQL, access); !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on invalid stored query, got %v", err)
		}
		return nil
	})
	// Clean up bad-rec-for-tmpl
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rBad, _ := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, "detective", "000-bad-rec")
		return tx.Delete(txCtx, rBad.Key())
	})

	// 9c. aiQueryTemplateInTx >200 query records -> ErrDetectiveCapacity (line 296)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < 201; i++ {
			id := fmt.Sprintf("q-cap-%03d", i)
			q := datatug.QueryDefWithFolderPath{ID: id, FolderPath: "detective", Type: "TugQL", Title: id, CreatedAt: "2026-10-01T00:00:00Z"}
			r, stored := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, "detective", id)
			*stored = models4datatug.SharedProjectQuery{
				Version: 1, SpaceID: spaceID, ProjectID: projectID, FolderPath: "detective",
				QueryID: id, Query: q, Revision: models4datatug.SharedProjectQueryRevision(q),
				UpdatedAt: time.Now().UTC(),
			}
			if err := tx.Insert(txCtx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("failed inserting 201 query records: %v", err)
	}
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: true, Environments: []string{"demo"}}
		if _, err := ports.aiQueryTemplateInTx(txCtx, tx, "demo-invoices", datatug.QueryTypeTugQL, access); !errors.Is(err, ErrDetectiveCapacity) {
			t.Fatalf("expected ErrDetectiveCapacity on >200 queries, got %v", err)
		}
		return nil
	})
	// Clean up the 201 queries
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < 201; i++ {
			id := fmt.Sprintf("q-cap-%03d", i)
			r, _ := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, "detective", id)
			_ = tx.Delete(txCtx, r.Key())
		}
		return nil
	})

	// 9d. aiQueryTemplateInTx ExecuteQueryToRecordsReader error (line 273)
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: true, Environments: []string{"demo"}}
		faultTx := faultQueryTx{ReadTransaction: tx}
		if _, err := ports.aiQueryTemplateInTx(txCtx, faultTx, "demo-invoices", datatug.QueryTypeTugQL, access); err == nil {
			t.Fatal("expected error from aiQueryTemplateInTx on query reader failure")
		}
		return nil
	})

	// 10. dispatchRun success path
	latestSnap, _ := ports.Current(ctx, scope)
	validRunCmd := detectiveai.Command{
		Scope:       scope,
		OperationID: "disp-run-ok-op",
		Binding:     detective.OperationBinding{Action: "ai-confirm-run", Project: scope.Key, Actor: scope.Actor, ResourceID: "run-prop-ok"},
		Proposal: detectiveai.Proposal{
			ID:    "run-prop-ok",
			Scope: scope,
			Basis: latestSnap,
			Draft: detectiveai.Draft{Kind: detectiveai.KindRun, Run: &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "demo"}},
		},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, validRunCmd.Proposal.ID)
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, validRunCmd.Proposal.ID, 1, validRunCmd.Proposal, time.Now().UTC())
	})
	receipt, err := ports.dispatchRun(ctx, validRunCmd)
	if err != nil {
		t.Fatalf("dispatchRun failed: %v", err)
	}
	if receipt.OperationID != validRunCmd.OperationID {
		t.Fatalf("unexpected receipt operation ID: %s", receipt.OperationID)
	}

	// 11. accept with invalid sources (line 410)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		conf := aiRunConfirmation{ports: ports, command: dispInvSourceCmd}
		if err := conf.accept(txCtx, tx, time.Now().UTC(), "run-accept-inv"); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized from accept on invalid sources, got %v", err)
		}
		return nil
	})

	// 12. AIGenerate edge cases
	// 12a. SpaceID invalid/not found -> access error (line 393)
	badSpaceGenReq := HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: "nonexistent", Project: projectID},
		OperationID:        "gen-bad-space",
		Text:               "find invoices",
	}
	if _, err := service.AIGenerate(ctx, actor, badSpaceGenReq, &hostedAIProvider{}); err == nil {
		t.Fatal("expected error from AIGenerate on bad space ID")
	}

	// 12b. >200 proposals -> ErrDetectiveCapacity (line 494)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < 200; i++ {
			id := fmt.Sprintf("pre-prop-%03d", i)
			p := detectiveai.Proposal{ID: id, Scope: scope}
			r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, id)
			_ = writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, id, 1, p, time.Now().UTC())
		}
		return nil
	})
	singleRunDraft := detectiveai.Draft{
		Kind:    detectiveai.KindRun,
		Title:   "Cap test run",
		Run:     &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "demo"},
		Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 4, Quote: "find", Confidence: 0.9}},
	}
	capProvider := &hostedAIProvider{draft: singleRunDraft}
	capGenReq := HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		OperationID:        "gen-cap-exceeded",
		Text:               "find invoices",
	}
	if _, err := service.AIGenerate(ctx, actor, capGenReq, capProvider); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity from AIGenerate on >200 proposals, got %v", err)
	}
	// Clean up the 200 pre-populated proposals
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < 200; i++ {
			id := fmt.Sprintf("pre-prop-%03d", i)
			r, _ := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, id)
			_ = tx.Delete(txCtx, r.Key())
		}
		return nil
	})

	// 12c. Conflict on proposal already in DB (line 507)
	fixedPropID := "fixed-conflict-prop-id"
	service.newProposalID = func() (string, error) { return fixedPropID, nil }
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		p := detectiveai.Proposal{ID: fixedPropID, Scope: scope}
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, fixedPropID)
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveAIProposalsCollection, fixedPropID, 1, p, time.Now().UTC())
	})
	confGenReq := HostedAIGenerate{
		HostedAIProjectRef: HostedAIProjectRef{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID},
		OperationID:        "gen-conflict-op",
		Text:               "find invoices",
	}
	confProvider := &hostedAIProvider{draft: singleRunDraft}
	if _, err := service.AIGenerate(ctx, actor, confGenReq, confProvider); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict from AIGenerate on pre-existing proposal, got %v", err)
	}
	service.newProposalID = nil
}
