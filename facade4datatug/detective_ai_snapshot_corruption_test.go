package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
)

func TestHostedAISnapshotFailsClosedOnCorruptCatalogRecords(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, &detectiveFixtureExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "ai-snapshot-corruption-demo"})
	if err != nil {
		t.Fatal(err)
	}
	act := func(operation, kind string, request detective.ActionRequest) {
		t.Helper()
		request.Project, request.Type = ref.ProjectID, kind
		if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: operation, ActionRequest: request}); err != nil {
			t.Fatal(err)
		}
	}
	act("ai-corrupt-case", "create-case", detective.ActionRequest{Case: &detective.Case{ID: "ai-corrupt-case", Title: "Review"}})
	act("ai-corrupt-check", "save-check", detective.ActionRequest{Check: &detective.Check{ID: "ai-corrupt-check", Title: "Review invoices", Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: "validate-invoice-list"}}}})
	act("ai-corrupt-promoted", "save-validator", detective.ActionRequest{Validator: &detective.PublishedValidator{ID: "ai-corrupt-promoted", Title: "Customer is present", Validator: detective.Validator{ID: "nonnull", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}})
	act("ai-corrupt-local", "save-query-validators", detective.ActionRequest{QueryValidators: &detective.QueryValidators{QueryID: "hosted/chinook-customer-preview", Validators: []detective.Validator{{ID: "nonnull", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}})
	act("ai-corrupt-local-second", "save-query-validators", detective.ActionRequest{QueryValidators: &detective.QueryValidators{QueryID: "detective/invoice-list", Validators: []detective.Validator{{ID: "invoice-customer", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}})
	run, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "ai-corrupt-run", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"}})
	if err != nil || run.Run == nil {
		t.Fatalf("seed run: %+v %v", run, err)
	}
	scope, err := aiProjectScope("actor", HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	ports := hostedAIPorts{s: service, space: ref.SpaceID, scope: scope}
	initial, err := ports.Current(ctx, scope)
	if err != nil || len(initial.Checks) < 2 || initial.Checks[0].ID != "ai-corrupt-check" {
		t.Fatalf("valid catalog: %v", err)
	}
	foreignScope, err := aiProjectScope("other-actor", HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (hostedAIPorts{s: service, space: ref.SpaceID, scope: foreignScope}).Current(ctx, foreignScope); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign actor observed assistant catalog: %v", err)
	}
	for _, item := range []struct{ name, collection, id string }{
		{"check", models4datatug.DetectiveChecksCollection, "validate-invoice-list"},
		{"validator", models4datatug.DetectiveValidatorsCollection, "ai-corrupt-promoted"},
		{"scenario", models4datatug.DetectiveScenariosCollection, "invoice-reconciliation"},
		{"case", models4datatug.DetectiveCasesCollection, "ai-corrupt-case"},
		{"run", models4datatug.DetectiveRunsCollection, run.Run.ID},
		{"query-local-validator", models4datatug.DetectiveQueryValidatorsCollection, queryDocumentID("hosted/chinook-customer-preview")},
	} {
		t.Run(item.name, func(t *testing.T) {
			var original []byte
			setPayload := func(payload []byte) {
				t.Helper()
				if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
					r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, item.collection, item.id)
					if err := tx.Get(txCtx, r); err != nil {
						return err
					}
					if !r.Exists() {
						return fmt.Errorf("missing seeded %s", item.name)
					}
					if original == nil {
						original = append([]byte(nil), doc.Payload...)
					}
					doc.Payload = payload
					return tx.Set(txCtx, r)
				}); err != nil {
					t.Fatal(err)
				}
			}
			broken := []byte(`{"id":123}`)
			if item.name == "query-local-validator" {
				broken = []byte(`{"queryId":123}`)
			}
			setPayload(broken)
			if _, err := ports.Current(ctx, scope); err == nil {
				t.Fatalf("corrupt %s entered assistant authority snapshot", item.name)
			}
			setPayload(original)
			if _, err := ports.Current(ctx, scope); err != nil {
				t.Fatalf("repaired %s unavailable: %v", item.name, err)
			}
		})
	}
}

type snapshotQueryFailureTx struct {
	dal.ReadTransaction
	reader dal.RecordsReader
	err    error
}

func (tx snapshotQueryFailureTx) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return tx.reader, tx.err
}

type snapshotQueryFailureReader struct {
	dal.RecordsReader
	err error
}

func (r snapshotQueryFailureReader) Next() (record.Record, error) { return nil, r.err }

func TestHostedAISnapshotRejectsFailedOrMalformedQueryReader(t *testing.T) {
	service := &DetectiveService{}
	failure := errors.New("synthetic storage failure")
	for _, test := range []struct {
		name string
		tx   snapshotQueryFailureTx
		want error
	}{
		{"query-open", snapshotQueryFailureTx{err: failure}, failure},
		{"query-next", snapshotQueryFailureTx{reader: snapshotQueryFailureReader{RecordsReader: dal.NewRecordsReader(nil), err: failure}}, failure},
		{"wrong-record-type", snapshotQueryFailureTx{reader: dal.NewRecordsReader([]record.Record{record.NewRecordWithIncompleteKey(models4datatug.SharedProjectQueriesCollection, reflect.String, new(struct{}))})}, ErrDetectiveUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			var snapshot detectiveai.Snapshot
			if err := service.aiQueriesInTx(context.Background(), test.tx, "space", "project", &snapshot); !errors.Is(err, test.want) || len(snapshot.Queries) != 0 {
				t.Fatalf("untrusted query catalog reached assistant: %+v %v", snapshot, err)
			}
		})
	}
}

func TestHostedAISnapshotRejectsOverCapacitySavedQueryCatalog(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "ai-query-capacity-demo"})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := aiProjectScope("actor", HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	ports := hostedAIPorts{s: service, space: ref.SpaceID, scope: scope}
	initial, err := ports.Current(ctx, scope)
	if err != nil || len(initial.Queries) == 0 || len(initial.Queries) >= 200 {
		t.Fatalf("initial query catalog: %+v %v", initial.Queries, err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, template := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, "detective", "invoice-list")
		if err := tx.Get(txCtx, r); err != nil {
			return err
		}
		for i := 0; i < 201-len(initial.Queries); i++ {
			id := fmt.Sprintf("ai-capacity-%03d", i)
			added, record := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, "detective", id)
			*record = *template
			record.QueryID, record.Query.ID = id, id
			record.Revision = models4datatug.SharedProjectQueryRevision(record.Query)
			if err := record.Validate(); err != nil {
				return err
			}
			if err := tx.Insert(txCtx, added); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ports.Current(ctx, scope); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("oversized saved-query catalog entered model context: %v", err)
	}
	provider := &hostedAIProvider{}
	_, err = service.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}, OperationID: "ai-query-capacity-generate", Text: "check invoices"}, provider)
	if !errors.Is(err, ErrDetectiveCapacity) || provider.calls != 0 {
		t.Fatalf("model read unbounded catalog: %v, calls=%d", err, provider.calls)
	}
}

func TestHostedAIProposalPagesRemainScopedAndBounded(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "ai-proposal-pages-demo"})
	if err != nil {
		t.Fatal(err)
	}
	projectRef := HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}
	draft := detectiveai.Draft{Kind: detectiveai.KindCheck, Title: "Review invoice", Check: &detective.Check{ID: "ai-page-review", Title: "Review invoice", Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: "validate-invoice-list"}}}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}
	for i := range aiProposalPageSize + 1 {
		operation := fmt.Sprintf("ai-proposal-page-%03d", i)
		response, err := service.AIGenerate(ctx, "actor", HostedAIGenerate{HostedAIProjectRef: projectRef, OperationID: operation, Text: "invoice 7"}, &hostedAIProvider{draft: draft})
		if err != nil || len(response.Proposals) != 1 {
			t.Fatalf("proposal %d: %+v %v", i, response, err)
		}
	}
	first, err := service.AIProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(first.Proposals) != aiProposalPageSize || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("first bounded page: %+v %v", first, err)
	}
	second, err := service.AIProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, first.NextCursor)
	if err != nil || len(second.Proposals) != 1 || second.HasMore || second.NextCursor != "" {
		t.Fatalf("second bounded page: %+v %v", second, err)
	}
	seen := map[string]bool{}
	for _, proposal := range append(first.Proposals, second.Proposals...) {
		if seen[proposal.ID] {
			t.Fatalf("duplicate proposal across pages: %s", proposal.ID)
		}
		seen[proposal.ID] = true
	}
	if _, err := service.AIProposals(ctx, "actor", ref.SpaceID, ref.ProjectID, "../escape"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("invalid private cursor accepted: %v", err)
	}
	if foreign, err := service.AIProposals(ctx, "other-actor", ref.SpaceID, ref.ProjectID, ""); err == nil && len(foreign.Proposals) != 0 {
		t.Fatalf("foreign actor observed private proposals: %+v", foreign)
	}
}
