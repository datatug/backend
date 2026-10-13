//go:build integration

package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2firestore"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"google.golang.org/api/option"
)

// This fixture uses the real DAL Firestore adapter and Core's Personal Space
// capability authority. Only the verified-identity and owner lookup ports are
// synthetic; the owning host tests their Firebase bootstrap separately.
func detectiveAIFirestoreFixture(t *testing.T) (dal.DB, *firestore.Client, string, context.Context, *DetectiveService, models4datatug.SharedProjectRef) {
	t.Helper()
	db, client, _, projectID := paidFirestore(t)
	seedProjectContact(t, db, contactFixtureRef("space", "owner-contact"), "actor", true)
	seedCoreSpaceWithRole(t, db, "space", "actor", const4contactus.SpaceMemberRoleOwner)
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID("space"))
		user := dbo4userus.NewUserEntry("actor")
		if err := tx.Get(ctx, space.Record); err != nil {
			return err
		}
		if err := tx.Get(ctx, user.Record); err != nil {
			return err
		}
		if err := tx.Update(ctx, space.Key, []update.Update{update.ByFieldName("type", coretypes.SpaceTypePersonal)}); err != nil {
			return err
		}
		return tx.Update(ctx, user.Key, []update.Update{update.ByFieldPath([]string{"spaces", "space", "type"}, coretypes.SpaceTypePersonal)})
	}); err != nil {
		t.Fatal(err)
	}
	catalog := models4datatug.ProjectRoleCatalog()
	roles := make([]string, len(catalog.Roles))
	for i, role := range catalog.Roles {
		roles[i] = string(role.ID)
	}
	links := &PaidProjectOwnerLinksOptions{Roles: ProjectRoleCatalog{Version: strconv.FormatUint(uint64(catalog.Version), 10), Roles: roles, OwnerRole: string(models4datatug.ProjectRoleOwner)}, Owner: projectContactFixturePort{}, Contacts: projectContactFixturePort{}}
	project, err := NewDetectiveSharedProjectService(db, &sharedCounterIDs{}, func() time.Time { return sharedTestTime }, links)
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := NewHostedEmbeddedDemoExecutor(func() time.Time { return sharedTestTime })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemoWithActivation(detectiveDemoSpace{id: "space"}, demoPersonalOwner{}, DetectivePersonalActivationOptions{Activator: facade4spaceus.NewCapabilityAuthority()}); err != nil {
		t.Fatal(err)
	}
	ctx := facade.NewContextWithUserID(context.Background(), "actor")
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "firestore-demo"})
	if err != nil {
		t.Fatal(err)
	}
	// A second client proves the fixture is genuinely persisted in the emulator.
	second, err := firestore.NewClient(ctx, projectID, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if _, err := second.Doc(models4datatug.NewDetectiveDocumentKey(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveChecksCollection, "validate-invoice-list").String()).Get(ctx); err != nil {
		t.Fatalf("seeded Check missing from Firestore: %v", err)
	}
	return db, client, projectID, ctx, service, ref
}

func TestDetectiveAIFirestoreRoundtrip(t *testing.T) {
	db, client, projectID, ctx, service, ref := detectiveAIFirestoreFixture(t)
	values := make([]apicontract.TypedValue, 0, 7)
	for i := 1; i <= 7; i++ {
		values = append(values, apicontract.NewIntegerValue(strconv.Itoa(i)))
	}
	set, err := apicontract.NewTypedValueSet(values...)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "firestore-case-create", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "invoice-case", Title: "Investigate seven invoices", Context: map[string]detective.InputValue{"invoice_ids": {Set: &set}}}}})
	if err != nil || created.Case == nil {
		t.Fatalf("Case create: %+v %v", created, err)
	}
	invoice := apicontract.NewIntegerValue("7")
	provider := &hostedAIProvider{draft: detectiveai.Draft{Kind: detectiveai.KindContext, Title: "Extract invoice ID", Context: map[string]detectiveai.ExtractedValue{"invoice_id": {Value: detective.InputValue{Scalar: &invoice}, Provenance: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .8}}}}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .8}}}}
	projectRef := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	generated, err := service.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: projectRef, OperationID: "firestore-ai-generate", Text: "invoice 7", CaseID: created.Case.ID, ExpectedCounts: map[string]int{"invoice_id": 1}}, provider)
	if err != nil || len(generated.Proposals) != 1 {
		t.Fatalf("AI generate: %+v %v", generated, err)
	}
	proposal := generated.Proposals[0]
	contextEdit := map[string]detective.InputValue{"invoice_ids": {Set: &set}, "invoice_id": {Scalar: &invoice}}
	reviewed, err := service.AIReview(ctx, "actor", HostedAIReview{HostedAIProjectRef: projectRef, Type: "context", Context: &detectiveai.ContextReviewRequest{ProposalID: proposal.ID, Digest: proposal.Digest, CaseID: created.Case.ID, ExpectedVersion: created.Case.Version, Context: contextEdit}})
	if err != nil || reviewed.Draft.Kind != detectiveai.KindCase {
		t.Fatalf("AI review: %+v %v", reviewed, err)
	}
	confirm := HostedAIConfirm{HostedAIProjectRef: projectRef, ConfirmRequest: detectiveai.ConfirmRequest{ProposalID: reviewed.ID, Digest: reviewed.Digest, OperationID: "firestore-ai-confirm"}}
	// The receipt write happens after the Case update. An injected final insert
	// failure must roll back both the user-visible edit and its audit entry.
	baseDB := service.project.db
	service.project.db = sharedFaultDB{DB: db, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &sharedFaultTx{ReadwriteTransaction: tx, failInsert: 2}
	}}
	if _, err := service.AIConfirm(ctx, "actor", confirm); err == nil {
		t.Fatal("injected receipt failure accepted")
	}
	service.project.db = baseDB
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Cases) != 1 || state.Cases[0].Version != created.Case.Version {
		t.Fatalf("failed confirmation changed Case: %+v %v", state.Cases, err)
	}
	auditDigest := sha256.Sum256([]byte("actor\x00" + confirm.OperationID))
	auditRecord, _ := models4datatug.NewDetectiveAuditRecord(ref.SpaceID, ref.ProjectID, hex.EncodeToString(auditDigest[:]))
	if _, err := client.Doc(auditRecord.Key().String()).Get(ctx); err == nil {
		t.Fatal("rolled-back AI confirmation left audit")
	}
	receipt, err := service.AIConfirm(ctx, "actor", confirm)
	if err != nil || receipt.ResourceID != created.Case.ID {
		t.Fatalf("confirmed Case edit: %+v %v", receipt, err)
	}
	if _, err := client.Doc(auditRecord.Key().String()).Get(ctx); err != nil {
		t.Fatalf("committed AI audit absent: %v", err)
	}
	storedReceipt, _ := models4datatug.NewDetectiveReceiptRecord(ref.SpaceID, ref.ProjectID, "actor", confirm.OperationID)
	if _, err := client.Doc(storedReceipt.Key().String()).Get(ctx); err != nil {
		t.Fatalf("committed AI receipt absent: %v", err)
	}
	state, err = service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Cases) != 1 || state.Cases[0].Context["invoice_id"].Scalar == nil {
		t.Fatalf("confirmed Case context: %+v %v", state.Cases, err)
	}
	run, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "firestore-seven-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-case-set", CaseID: created.Case.ID, Environment: "demo"}})
	if err != nil || run.Run == nil || run.Run.Outcome != "fail" || len(run.Run.Steps) != 1 || run.Run.Steps[0].RowCount != 7 {
		t.Fatalf("nested SQLite Check: %+v %v", run.Run, err)
	}
	if got := failingInvoiceRows(run.Run.Steps[0].Validators); len(got) != 1 || got[0] != 6 {
		t.Fatalf("unexpected nested failing rows: %v", got)
	}
	second, err := firestore.NewClient(ctx, projectID, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	service.project.db = dalgo2firestore.NewDatabase("(default)", second)
	restarted, err := NewDetectiveService(service.project, service.execute)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := restarted.AIConfirm(ctx, "actor", confirm); err != nil || replay != receipt {
		t.Fatalf("restart replay: %+v %v", replay, err)
	}
	contact, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(ref.SpaceID, "owner-contact"))
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, contact.Key(), []update.Update{update.ByFieldName("active", false)})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.AIConfirm(ctx, "actor", confirm); !errors.Is(err, detectiveai.ErrUnauthorized) && !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("revoked replay disclosed receipt: %v", err)
	}
}

func TestDetectiveAIFirestorePersistsTwoProposalsAtomically(t *testing.T) {
	_, client, _, ctx, service, ref := detectiveAIFirestoreFixture(t)
	projectRef := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	draft := func(id string) detectiveai.Draft {
		return detectiveai.Draft{Kind: detectiveai.KindCheck, Title: "Review invoice", Check: &detective.Check{ID: id, Title: "Review invoice", Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: "validate-invoice-list"}}}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}
	}
	provider := &hostedAIProvider{drafts: []detectiveai.Draft{draft("ai-firestore-first"), draft("ai-firestore-second")}}
	request := HostedAIGenerate{HostedAIProjectRef: projectRef, OperationID: "firestore-two-ai-proposals", Text: "invoice 7"}
	generated, err := service.AIGenerate(ctx, "actor", request, provider)
	if err != nil || len(generated.Proposals) != 2 {
		t.Fatalf("two reviewable proposals must commit together: count=%d err=%v", len(generated.Proposals), err)
	}
	for _, proposal := range generated.Proposals {
		key := models4datatug.NewDetectiveDocumentKey(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveAIProposalsCollection, proposal.ID)
		if _, err := client.Doc(key.String()).Get(ctx); err != nil {
			t.Fatalf("proposal %s absent from Firestore: %v", proposal.ID, err)
		}
	}
	if replay, err := service.AIGenerate(ctx, "actor", request, provider); err != nil || len(replay.Proposals) != 2 || provider.calls != 2 {
		t.Fatalf("lost-ack replay re-ran model or lost proposals: count=%d err=%v calls=%d", len(replay.Proposals), err, provider.calls)
	}
}

func TestDetectiveIncidentFirestoreListCrossesFirstPage(t *testing.T) {
	_, _, _, ctx, service, ref := detectiveAIFirestoreFixture(t)
	store, err := NewHostedIncidentStore(service.project, "detective-incidents")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	scope := withHostedIncidentScope(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo")
	projectRef := hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo")
	for i := 0; i < 201; i++ {
		mutation := incidents.CreateMutation{
			MutationID: fmt.Sprintf("firestore-list-%03d", i),
			StoreID:    store.scopedStoreID(hostedIncidentScope{actor: "actor", space: ref.SpaceID, project: ref.ProjectID, environment: "demo"}),
			UID:        fmt.Sprintf("incident-%03d", i), Title: "Review invoice", At: time.Now().UTC(),
			Reporter:       incidents.Actor{Kind: incidents.ActorHuman, ID: "actor", Via: incidents.ActorViaWeb},
			PrimaryProject: projectRef,
		}
		if _, err := store.Create(scope, mutation); err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
	}
	listed, err := store.List(scope, incidents.CandidateListQuery{ProjectStoreID: projectRef.StoreID, ProjectID: projectRef.ProjectID, Environment: "demo"})
	if err != nil || len(listed) != 201 {
		t.Fatalf("Firestore list past first page: count=%d err=%v", len(listed), err)
	}
}

type countingHostedExecutor struct {
	delegate HostedDetectiveQueryExecutor
	calls    int
}

func (e *countingHostedExecutor) ExecuteSavedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	e.calls++
	return e.delegate.ExecuteSavedQuery(ctx, request)
}

func TestDetectiveQueryFirestoreSnapshotDeletionKeepsOperationIdentity(t *testing.T) {
	_, client, _, ctx, service, ref := detectiveAIFirestoreFixture(t)
	executor := &countingHostedExecutor{delegate: service.execute}
	service.execute = executor
	request := HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "firestore-query-retention", QueryID: "detective/invoice-list", Environment: "demo"}
	first, err := service.RunSavedQuery(ctx, "actor", request)
	if err != nil || first.Result.Execution == nil || len(first.Result.Recordset.Rows) == 0 || executor.calls != 1 {
		t.Fatalf("ordinary query: %+v %v calls=%d", first, err, executor.calls)
	}
	snapshotPath := models4datatug.NewDetectiveDocumentKey(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveQuerySnapshotsCollection, first.Result.Execution.ExecutionID).String()
	snapshotDoc, err := client.Doc(snapshotPath).Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if expiry, ok := snapshotDoc.Data()["expiresAt"].(time.Time); !ok || expiry.IsZero() {
		t.Fatalf("Firestore snapshot has no physical TTL timestamp: %+v", snapshotDoc.Data()["expiresAt"])
	}
	receiptRecord, _ := models4datatug.NewDetectiveReceiptRecord(ref.SpaceID, ref.ProjectID, "actor", request.OperationID)
	receiptDoc, err := client.Doc(receiptRecord.Key().String()).Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	receiptBytes, ok := receiptDoc.Data()["response"].([]byte)
	if !ok {
		t.Fatalf("permanent receipt response type %T", receiptDoc.Data()["response"])
	}
	var durable HostedQueryRunResponse
	if err := json.Unmarshal(receiptBytes, &durable); err != nil || len(durable.Result.Recordset.Rows) != 0 {
		t.Fatalf("permanent receipt retained rows: %+v %v", durable.Result.Recordset, err)
	}
	if _, err := client.Doc(snapshotPath).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Doc(snapshotPath).Get(ctx); err == nil {
		t.Fatal("snapshot still physically readable after deletion")
	}
	if replay, err := service.RunSavedQuery(ctx, "actor", request); !errors.Is(err, ErrDetectiveSnapshot) || len(replay.Result.Recordset.Rows) != 0 || executor.calls != 1 {
		t.Fatalf("deleted snapshot replay resurrected or re-executed rows: %+v %v calls=%d", replay, err, executor.calls)
	}
}
