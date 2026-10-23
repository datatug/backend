package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/datatug/datatug-core/pkg/incidents"
)

// Fail one named storage boundary while preserving the real transaction's
// rollback behavior. Tests inspect the underlying store after each failure.
type detectivePersistenceFaultDB struct {
	dal.DB
	collection string
	write      bool
	err        error
}

func (db detectivePersistenceFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, detectivePersistenceFaultTx{ReadwriteTransaction: tx, fault: db})
	}, options...)
}

func (db detectivePersistenceFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, detectivePersistenceReadFaultTx{ReadTransaction: tx, fault: db})
	}, options...)
}

type detectivePersistenceReadFaultTx struct {
	dal.ReadTransaction
	fault detectivePersistenceFaultDB
}

func (tx detectivePersistenceReadFaultTx) Get(ctx context.Context, r record.Record) error {
	if !tx.fault.write && r.Key().Collection() == tx.fault.collection {
		return tx.fault.err
	}
	return tx.ReadTransaction.Get(ctx, r)
}

type detectivePersistenceFaultTx struct {
	dal.ReadwriteTransaction
	fault detectivePersistenceFaultDB
}

func (tx detectivePersistenceFaultTx) Get(ctx context.Context, r record.Record) error {
	return (detectivePersistenceReadFaultTx{ReadTransaction: tx.ReadwriteTransaction, fault: tx.fault}).Get(ctx, r)
}

func (tx detectivePersistenceFaultTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if tx.fault.write && r.Key().Collection() == tx.fault.collection {
		return tx.fault.err
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, options...)
}

func (tx detectivePersistenceFaultTx) Set(ctx context.Context, r record.Record) error {
	if tx.fault.write && r.Key().Collection() == tx.fault.collection {
		return tx.fault.err
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func detectivePersistenceFixture(t *testing.T) (dal.DB, *DetectiveService, hostedAIPorts) {
	t.Helper()
	db, project := sharedProjectQueryServiceFixture(t)
	s, err := NewDetectiveService(project, &detectiveFixtureExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ref, err := s.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "persistence-demo"})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := aiProjectScope("actor", HostedAIProjectRef{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	return db, s, hostedAIPorts{s: s, space: ref.SpaceID, scope: scope}
}

func TestHostedAIStoreRejectsStaleAndUntrustedProposalsWithoutWriting(t *testing.T) {
	db, s, ports := detectivePersistenceFixture(t)
	ctx := context.Background()
	snapshot, err := ports.Current(ctx, ports.scope)
	if err != nil {
		t.Fatal(err)
	}
	base := detectiveai.Proposal{ID: "stored-proposal", Scope: ports.scope, Basis: detectiveai.Snapshot{CatalogRevision: snapshot.CatalogRevision}, Draft: detectiveai.Draft{Kind: detectiveai.KindCheck}}
	for _, test := range []struct {
		name   string
		mutate func(*detectiveai.Proposal)
		want   error
	}{
		{"foreign-scope", func(p *detectiveai.Proposal) { p.Scope.Actor = "other" }, detectiveai.ErrUnauthorized},
		{"invalid-id", func(p *detectiveai.Proposal) { p.ID = "../proposal" }, detectiveai.ErrUnauthorized},
		{"missing-run", func(p *detectiveai.Proposal) { p.Draft.Kind = detectiveai.KindRun }, detectiveai.ErrUnauthorized},
		{"unadmitted-environment", func(p *detectiveai.Proposal) {
			p.Draft = detectiveai.Draft{Kind: detectiveai.KindRun, Run: &detectiveai.RunDraft{Environment: "private"}}
		}, detectiveai.ErrUnauthorized},
		{"stale-catalog", func(p *detectiveai.Proposal) { p.Basis.CatalogRevision = "old" }, detectiveai.ErrStale},
		{"missing-source-evidence", func(p *detectiveai.Proposal) { p.Sources = []detectiveai.SourceEvidence{{ID: "paste-1"}} }, detectiveai.ErrUnauthorized},
		{"forged-source-revision", func(p *detectiveai.Proposal) {
			p.Sources = []detectiveai.SourceEvidence{{ID: "paste-1", Kind: "paste", Digest: "digest", Length: 1, Revision: "server"}}
		}, detectiveai.ErrUnauthorized},
		{"unsupported-source-kind", func(p *detectiveai.Proposal) {
			p.Sources = []detectiveai.SourceEvidence{{ID: "external", Kind: "url", Digest: "digest", Length: 1}}
		}, detectiveai.ErrUnauthorized},
	} {
		t.Run(test.name, func(t *testing.T) {
			proposal := base
			test.mutate(&proposal)
			if err := ports.Save(ctx, proposal); !errors.Is(err, test.want) {
				t.Fatalf("untrusted proposal accepted: %v", err)
			}
			if _, err := ports.Get(ctx, base.ID); !errors.Is(err, detective.ErrNotFound) {
				t.Fatalf("rejected save left proposal: %v", err)
			}
		})
	}
	failure := errors.New("proposal storage unavailable")
	for _, test := range []struct {
		name, collection string
		write            bool
	}{
		{"proposal-read", models4datatug.DetectiveAIProposalsCollection, false},
		{"proposal-write", models4datatug.DetectiveAIProposalsCollection, true},
		{"audit-write", models4datatug.DetectiveAuditCollection, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s.project.db = detectivePersistenceFaultDB{DB: db, collection: test.collection, write: test.write, err: failure}
			err := ports.Save(ctx, base)
			s.project.db = db
			if !errors.Is(err, failure) {
				t.Fatalf("storage error lost: %v", err)
			}
			if _, err := ports.Get(ctx, base.ID); !errors.Is(err, detective.ErrNotFound) {
				t.Fatalf("failed transaction left proposal: %v", err)
			}
		})
	}
	if err := ports.Save(ctx, base); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
	if err := ports.Save(ctx, base); !errors.Is(err, detective.ErrConflict) {
		t.Fatalf("duplicate proposal overwritten: %v", err)
	}
}

func TestHostedAIPrivatePortsRejectForeignScopeAndRevokedAccess(t *testing.T) {
	_, _, ports := detectivePersistenceFixture(t)
	ctx := context.Background()
	foreign := ports.scope
	foreign.Actor = "other"
	proposal := detectiveai.Proposal{ID: "private-proposal", Scope: ports.scope}
	for _, scope := range []detectiveai.Scope{foreign, ports.scope} {
		p := ports
		if scope == ports.scope {
			p.scope = foreign // Caller supplied a matching scope but has no grant.
			scope = foreign
			proposal.Scope = foreign
		}
		if err := p.Authorize(ctx, scope, proposal); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("private authorization: %v", err)
		}
		if err := p.AuthorizeSources(ctx, scope, nil); err == nil {
			t.Fatal("private source authority accepted foreign actor")
		}
		if _, found, err := p.PriorReceipt(ctx, scope, "private-operation"); err == nil || found {
			t.Fatalf("private receipt escaped grant: found=%v err=%v", found, err)
		}
		if err := p.Save(ctx, detectiveai.Proposal{ID: "private-proposal", Scope: scope}); err == nil {
			t.Fatal("private proposal written by foreign actor")
		}
	}
}

func TestHostedFinalizationStorageFailureKeepsAcceptanceRecoverable(t *testing.T) {
	for _, kind := range []string{"query", "check"} {
		for _, boundary := range []struct {
			name, collection string
			write            bool
			checkOnly        bool
		}{
			{"acceptance-read", models4datatug.DetectiveQueryAcceptancesCollection, false, false},
			{"snapshot-read", models4datatug.DetectiveQuerySnapshotsCollection, false, false},
			{"snapshot-write", models4datatug.DetectiveQuerySnapshotsCollection, true, false},
			{"audit-write", models4datatug.DetectiveAuditCollection, true, false},
			{"receipt-write", models4datatug.DetectiveReceiptsCollection, true, false},
			{"acceptance-write", models4datatug.DetectiveQueryAcceptancesCollection, true, false},
			{"run-read", models4datatug.DetectiveRunsCollection, false, true},
			{"run-write", models4datatug.DetectiveRunsCollection, true, true},
			{"case-read", models4datatug.DetectiveCasesCollection, false, true},
			{"case-write", models4datatug.DetectiveCasesCollection, true, true},
			{"case-link-read", models4datatug.DetectiveCaseRunLinksCollection, false, true},
			{"case-link-write", models4datatug.DetectiveCaseRunLinksCollection, true, true},
			{"case-event-write", models4datatug.DetectiveCaseEventsCollection, true, true},
		} {
			if boundary.checkOnly && kind != "check" {
				continue
			}
			t.Run(kind+"/"+boundary.name, func(t *testing.T) {
				db, s, ports := detectivePersistenceFixture(t)
				ctx := context.Background()
				if kind == "check" {
					if _, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ports.space, OperationID: "finalization-case-create", ActionRequest: detective.ActionRequest{Project: ports.scope.Project, Type: "create-case", Case: &detective.Case{ID: "finalization-case", Title: "Review invoices"}}}); err != nil {
						t.Fatal(err)
					}
				}
				collection := boundary.collection
				if kind == "check" && collection == models4datatug.DetectiveQueryAcceptancesCollection {
					collection = models4datatug.DetectiveRunAcceptancesCollection
				}
				failure := errors.New("finalization storage failure")
				executor := &caseMutationDuringQueryExecutor{delegate: &detectiveFixtureExecutor{}, onFirst: func() {
					s.project.db = detectivePersistenceFaultDB{DB: db, collection: collection, write: boundary.write, err: failure}
				}}
				s.execute = executor
				operation := "failed-finalization"
				var err error
				if kind == "query" {
					_, err = s.RunSavedQuery(ctx, "actor", HostedQueryRunRequest{Storage: "firestore", SpaceID: ports.space, Project: ports.scope.Project, OperationID: operation, QueryID: "hosted/chinook-customer-preview", Environment: "demo"})
				} else {
					_, err = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ports.space, OperationID: operation, ActionRequest: detective.ActionRequest{Project: ports.scope.Project, Type: "run-check", CheckID: "validate-invoice-list", CaseID: "finalization-case", Environment: "demo"}})
				}
				s.project.db = db
				want := failure
				if kind == "check" && boundary.name == "snapshot-read" {
					want = ErrDetectiveConflict // A snapshot identity that cannot be proved cannot be finalized.
				}
				if !errors.Is(err, want) || executor.calls == 0 {
					t.Fatalf("failed finalization acknowledged: calls=%d err=%v", executor.calls, err)
				}
				if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
					r, _ := models4datatug.NewDetectiveReceiptRecord(ports.space, ports.scope.Project, "actor", operation)
					if err := tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
						return err
					}
					if r.Exists() {
						t.Fatal("rollback left a completed operation receipt")
					}
					if kind == "query" {
						r, acceptance := models4datatug.NewDetectiveQueryAcceptanceRecord(ports.space, ports.scope.Project, "actor", operation)
						if err := tx.Get(ctx, r); err != nil {
							return err
						}
						if acceptance.Completed {
							t.Fatal("rollback consumed query acceptance")
						}
					} else {
						r, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(ports.space, ports.scope.Project, "actor", operation)
						if err := tx.Get(ctx, r); err != nil {
							return err
						}
						if acceptance.Completed {
							t.Fatal("rollback consumed run acceptance")
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestHostedIncidentCreateFailureRollsBackAllocationAndEvent(t *testing.T) {
	for _, boundary := range []struct {
		name, collection string
		write            bool
	}{
		{"receipt-read", models4datatug.DetectiveIncidentReceiptsCollection, false},
		{"counter-read", models4datatug.DetectiveIncidentCountersCollection, false},
		{"projection-read", models4datatug.DetectiveIncidentRecordsCollection, false},
		{"event-write", models4datatug.DetectiveIncidentEventsCollection, true},
		{"projection-write", models4datatug.DetectiveIncidentRecordsCollection, true},
		{"counter-write", models4datatug.DetectiveIncidentCountersCollection, true},
		{"receipt-write", models4datatug.DetectiveIncidentReceiptsCollection, true},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			db, s, ports := detectivePersistenceFixture(t)
			store, err := NewHostedIncidentStore(s.project, "incidents")
			if err != nil {
				t.Fatal(err)
			}
			ctx := withHostedIncidentScope(context.Background(), "actor", ports.space, ports.scope.Project, "demo")
			scope, err := store.scope(ctx)
			if err != nil {
				t.Fatal(err)
			}
			mutation := incidents.CreateMutation{MutationID: "create-with-failure", StoreID: store.scopedStoreID(scope), UID: "failure-incident", Title: "Invoice mismatch", PrimaryProject: store.projectRef(scope), Reporter: incidents.Actor{Kind: incidents.ActorHuman, ID: "actor", Via: incidents.ActorViaWeb}, At: s.now().UTC()}
			failure := errors.New("incident storage unavailable")
			s.project.db = detectivePersistenceFaultDB{DB: db, collection: boundary.collection, write: boundary.write, err: failure}
			_, err = store.Create(ctx, mutation)
			s.project.db = db
			if !errors.Is(err, failure) {
				t.Fatalf("storage failure acknowledged: %v", err)
			}
			recovered, err := store.Create(ctx, mutation)
			if err != nil || recovered.Replayed || recovered.Projection.Ref.IncidentID != "INC-1" || recovered.Projection.LastSeq != 1 {
				t.Fatalf("failed transaction consumed allocation or replay: %+v %v", recovered, err)
			}
			events, err := store.Events(ctx, recovered.Projection.Ref, 0)
			if err != nil || len(events) != 1 {
				t.Fatalf("failed transaction left partial event stream: %+v %v", events, err)
			}
		})
	}
}

func TestHostedAIConfirmationReplayRejectsCorruptReceiptAndMissingProposal(t *testing.T) {
	db, s, ports := detectivePersistenceFixture(t)
	ctx := context.Background()
	operation := "corrupt-confirmation"
	setReceipt := func(payload []byte) {
		t.Helper()
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, receipt := models4datatug.NewDetectiveReceiptRecord(ports.space, ports.scope.Project, "actor", operation)
			*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: ports.space, ProjectID: ports.scope.Project, ActorID: "actor", OperationID: operation, Action: "ai-confirm-check", Response: payload, CreatedAt: s.now().UTC()}
			return tx.Set(ctx, r)
		}); err != nil {
			t.Fatal(err)
		}
	}
	setReceipt([]byte(`{broken`))
	if _, found, err := ports.PriorReceipt(ctx, ports.scope, operation); !errors.Is(err, ErrDetectiveConflict) || found {
		t.Fatalf("corrupt receipt replayed: found=%v err=%v", found, err)
	}
	payload, err := json.Marshal(detectiveai.Receipt{ProposalID: "missing-proposal"})
	if err != nil {
		t.Fatal(err)
	}
	setReceipt(payload)
	if _, found, err := ports.PriorReceipt(ctx, ports.scope, operation); !errors.Is(err, detective.ErrNotFound) || found {
		t.Fatalf("missing proposal replayed: found=%v err=%v", found, err)
	}
	failure := errors.New("receipt storage unavailable")
	s.project.db = detectivePersistenceFaultDB{DB: db, collection: models4datatug.DetectiveReceiptsCollection, err: failure}
	if _, found, err := ports.PriorReceipt(ctx, ports.scope, operation); !errors.Is(err, failure) || found {
		t.Fatalf("failed receipt read replayed: found=%v err=%v", found, err)
	}
	s.project.db = db
	// A canceled lifecycle clock cannot produce a valid incident or consume an ID.
	store, err := NewHostedIncidentStore(s.project, "incidents")
	if err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return time.Time{} }
	scoped := withHostedIncidentScope(ctx, "actor", ports.space, ports.scope.Project, "demo")
	scope, _ := store.scope(scoped)
	_, err = store.Create(scoped, incidents.CreateMutation{MutationID: "zero-clock", StoreID: store.scopedStoreID(scope), UID: "zero-clock-incident", Title: "Mismatch", PrimaryProject: store.projectRef(scope), Reporter: incidents.Actor{Kind: incidents.ActorHuman, ID: "actor", Via: incidents.ActorViaWeb}, At: s.now().UTC()})
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("zero clock created incident: %v", err)
	}
}

func TestHostedAIGenerationConcurrentCompletionUsesDurableWinner(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-request", true: "changed-request"}[changed], func(t *testing.T) {
			_, s, ports := detectivePersistenceFixture(t)
			ctx := context.Background()
			request := HostedAIGenerate{HostedAIProjectRef: HostedAIProjectRef{Storage: "firestore", SpaceID: ports.space, Project: ports.scope.Project}, OperationID: "concurrent-generation", Text: "invoice 7"}
			draft := detectiveai.Draft{Kind: detectiveai.KindRun, Title: "Review invoices", Run: &detectiveai.RunDraft{CheckID: "validate-invoice-list", Environment: "demo"}, Sources: []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: "invoice 7", Confidence: .9}}}
			var winner detectiveai.Response
			provider := &mutatingHostedAIProvider{hostedAIProvider: &hostedAIProvider{draft: draft}, beforeFirstCall: func() {
				winningRequest := request
				if changed {
					winningRequest.Text = "invoice 8"
				}
				winningDraft := draft
				winningDraft.Sources = []detectiveai.Provenance{{SourceID: "paste-1", Start: 0, End: 9, Quote: winningRequest.Text, Confidence: .9}}
				var err error
				winner, err = s.AIGenerate(ctx, "actor", winningRequest, &hostedAIProvider{draft: winningDraft})
				if err != nil || len(winner.Proposals) != 1 {
					t.Fatalf("winning generation: %+v %v", winner, err)
				}
			}}
			loser, err := s.AIGenerate(ctx, "actor", request, provider)
			if changed {
				if !errors.Is(err, ErrDetectiveConflict) {
					t.Fatalf("changed concurrent request overwrote winner: %v", err)
				}
			} else if err != nil || !reflect.DeepEqual(loser, winner) {
				t.Fatalf("same concurrent request did not replay winner: %+v %+v %v", loser, winner, err)
			}
			page, err := s.AIProposals(ctx, "actor", ports.space, ports.scope.Project, "")
			if err != nil || len(page.Proposals) != 1 || page.Proposals[0].ID != winner.Proposals[0].ID {
				t.Fatalf("concurrent completion duplicated proposals: %+v %v", page, err)
			}
		})
	}
}

func TestHostedStateRejectsMalformedPersistedCatalog(t *testing.T) {
	for _, collection := range []string{models4datatug.DetectiveChecksCollection, models4datatug.DetectiveValidatorsCollection, models4datatug.DetectiveQueryValidatorsCollection, models4datatug.DetectiveCasesCollection, models4datatug.DetectiveScenariosCollection, models4datatug.DetectiveRunsCollection} {
		t.Run(collection, func(t *testing.T) {
			db, s, ports := detectivePersistenceFixture(t)
			ctx := context.Background()
			payload := []byte(`{"id":123}`)
			if collection == models4datatug.DetectiveQueryValidatorsCollection {
				payload = []byte(`{"queryId":123}`)
			}
			if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, doc := models4datatug.NewDetectiveDocumentRecord(ports.space, ports.scope.Project, collection, "corrupt-entry")
				*doc = models4datatug.DetectiveDocument{Version: 1, SpaceID: ports.space, ProjectID: ports.scope.Project, Kind: collection, ID: "corrupt-entry", Revision: 1, UpdatedAt: s.now().UTC(), Payload: payload}
				return tx.Insert(ctx, r)
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.State(ctx, "actor", ports.space, ports.scope.Project, ""); !errors.Is(err, ErrDetectiveUnavailable) {
				t.Fatalf("corrupt catalog presented as usable: %v", err)
			}
		})
	}
}

func TestHostedAISourceReauthorizationRejectsMissingOrUnadmittedQueries(t *testing.T) {
	db, s, ports := detectivePersistenceFixture(t)
	ctx := context.Background()
	if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveAccess(ctx, tx, "actor", ports.space, ports.scope.Project, true)
		if err != nil {
			return err
		}
		for _, id := range []string{"../query", "detective/missing-query"} {
			if err := ports.authorizeQueryReceiptInTx(ctx, tx, access, id); !errors.Is(err, detectiveai.ErrUnauthorized) {
				t.Fatalf("missing query authorized receipt: %s %v", id, err)
			}
		}
		if err := ports.authorizeRunSourcesInTx(ctx, tx, access, "missing-check", "demo"); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("missing check authorized run: %v", err)
		}
		access.Demo, access.Environments = false, []string{"unadmitted"}
		if err := ports.authorizeQueryReceiptInTx(ctx, tx, access, "detective/invoice-list"); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("unadmitted source authorized receipt: %v", err)
		}
		if err := ports.authorizeRunSourcesInTx(ctx, tx, access, "validate-invoice-list", "unadmitted"); !errors.Is(err, detectiveai.ErrUnauthorized) {
			t.Fatalf("unadmitted source authorized run: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHostedCatalogMutationStorageFailureLeavesNoReceipt(t *testing.T) {
	for _, action := range []struct {
		collection string
		request    detective.ActionRequest
	}{
		{models4datatug.DetectiveChecksCollection, detective.ActionRequest{Type: "save-check", Check: &detective.Check{ID: "persist-check", Title: "Review invoice", Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: "validate-invoice-list"}}}}},
		{models4datatug.DetectiveValidatorsCollection, detective.ActionRequest{Type: "save-validator", Validator: &detective.PublishedValidator{ID: "persist-validator", Title: "Customer present", Validator: detective.Validator{ID: "present", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}},
		{models4datatug.DetectiveQueryValidatorsCollection, detective.ActionRequest{Type: "save-query-validators", QueryValidators: &detective.QueryValidators{QueryID: "detective/invoice-list", Validators: []detective.Validator{{ID: "present", Scope: "row", Kind: "non-null", Severity: "error", Field: "CustomerId"}}}}},
		{models4datatug.DetectiveScenariosCollection, detective.ActionRequest{Type: "save-scenario", Scenario: &detective.Scenario{ID: "persist-scenario", Title: "Review invoice", Steps: []detective.ScenarioStep{{ID: "nested", Kind: "check", Ref: "validate-invoice-list"}}}}},
		{models4datatug.DetectiveCasesCollection, detective.ActionRequest{Type: "create-case", Case: &detective.Case{ID: "persist-case", Title: "Review invoice"}}},
	} {
		for _, write := range []bool{false, true} {
			t.Run(action.request.Type+map[bool]string{false: "/read", true: "/write"}[write], func(t *testing.T) {
				db, s, ports := detectivePersistenceFixture(t)
				ctx := context.Background()
				request := HostedDetectiveAction{Storage: "firestore", SpaceID: ports.space, OperationID: "catalog-storage-failure", ActionRequest: action.request}
				request.Project = ports.scope.Project
				failure := errors.New("catalog storage unavailable")
				s.project.db = detectivePersistenceFaultDB{DB: db, collection: action.collection, write: write, err: failure}
				_, err := s.Action(ctx, "actor", request)
				s.project.db = db
				if !errors.Is(err, failure) {
					t.Fatalf("catalog failure acknowledged: %v", err)
				}
				if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
					r, _ := models4datatug.NewDetectiveReceiptRecord(ports.space, ports.scope.Project, "actor", request.OperationID)
					if err := tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
						return err
					}
					if r.Exists() {
						t.Fatal("failed catalog mutation consumed operation")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Action(ctx, "actor", request); err != nil {
					t.Fatalf("catalog retry after rollback: %v", err)
				}
			})
		}
	}
}

func TestHostedAIAdapterRejectsCorruptDraftBeforeMutation(t *testing.T) {
	for _, draft := range []detectiveai.Draft{
		{Kind: detectiveai.KindCheck},
		{Kind: detectiveai.KindValidator},
		{Kind: detectiveai.KindScenario},
		{Kind: detectiveai.KindCase},
		{Kind: detectiveai.KindQuery},
		{Kind: "unsupported"},
		{Kind: detectiveai.KindQuery, Query: &detectiveai.QueryDraft{ID: "../query"}},
		{Kind: detectiveai.KindQuery, Query: &detectiveai.QueryDraft{ID: "detective/missing", ExpectedRevision: "deleted-revision"}},
		{Kind: detectiveai.KindCheck, Check: &detective.Check{ID: "invalid-check"}},
		{Kind: detectiveai.KindValidator, Validator: &detective.PublishedValidator{ID: "invalid-validator"}},
		{Kind: detectiveai.KindScenario, Scenario: &detective.Scenario{ID: "invalid-scenario"}},
		{Kind: detectiveai.KindCase, Case: &detectiveai.CaseEdit{CaseID: "missing-case", ExpectedVersion: 1}},
		{Kind: detectiveai.KindQuery, Query: &detectiveai.QueryDraft{ID: "detective/new-query", Type: "TugQL"}},
		{Kind: detectiveai.KindQuery, Query: &detectiveai.QueryDraft{ID: "detective/invoice-list", ExpectedRevision: "stale-revision"}},
	} {
		t.Run(draft.Kind+"/"+func() string {
			if draft.Query != nil {
				return draft.Query.ID
			}
			return "missing-body"
		}(), func(t *testing.T) {
			_, _, ports := detectivePersistenceFixture(t)
			ctx := context.Background()
			snapshot, err := ports.Current(ctx, ports.scope)
			if err != nil {
				t.Fatal(err)
			}
			proposal := detectiveai.Proposal{ID: "corrupt-draft", Scope: ports.scope, Basis: snapshot, Draft: draft, Digest: "stored-digest"}
			// Model a damaged persisted draft while retaining its valid storage envelope.
			if err := ports.Save(ctx, proposal); err != nil {
				t.Fatal(err)
			}
			command := detectiveai.Command{Scope: ports.scope, OperationID: "corrupt-confirm", Proposal: proposal, Binding: detective.OperationBinding{Project: ports.scope.Key, Actor: "actor", ResourceID: proposal.ID, Action: "ai-confirm-" + draft.Kind, PayloadDigest: strings.Repeat("a", 64)}}
			if _, err := ports.Dispatch(ctx, command); err == nil {
				t.Fatal("corrupt persisted draft mutated project")
			}
			if _, found, err := ports.PriorReceipt(ctx, ports.scope, command.OperationID); err != nil || found {
				t.Fatalf("corrupt draft left receipt: found=%v err=%v", found, err)
			}
		})
	}
}

func TestHostedAIUnprovedCatalogVersionCannotMutate(t *testing.T) {
	db, _, ports := detectivePersistenceFixture(t)
	ctx := context.Background()
	for _, kind := range []struct {
		collection string
		draft      detectiveai.Draft
	}{
		{models4datatug.DetectiveChecksCollection, detectiveai.Draft{Kind: detectiveai.KindCheck, Check: &detective.Check{ID: "candidate"}}},
		{models4datatug.DetectiveValidatorsCollection, detectiveai.Draft{Kind: detectiveai.KindValidator, Validator: &detective.PublishedValidator{ID: "candidate"}}},
		{models4datatug.DetectiveScenariosCollection, detectiveai.Draft{Kind: detectiveai.KindScenario, Scenario: &detective.Scenario{ID: "candidate"}}},
	} {
		failed := detectiveai.Command{Scope: ports.scope}
		failed.Proposal.Draft = kind.draft
		fault := detectivePersistenceFaultDB{DB: db, collection: kind.collection, err: errors.New("version read unavailable")}
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			_, _, err := ports.applyConfirmedInTx(ctx, detectivePersistenceFaultTx{ReadwriteTransaction: tx, fault: fault}, failed, sharedProjectQueryAccess{CanSave: true})
			return err
		}); !errors.Is(err, detectiveai.ErrStale) {
			t.Fatalf("unproved catalog revision mutated %s: %v", kind.collection, err)
		}
	}
}

func TestHostedAIConfirmedCaseEditPreservesContextAndClosesOnce(t *testing.T) {
	_, s, ports := detectivePersistenceFixture(t)
	ctx := context.Background()
	oldValue, newValue := apicontract.NewIntegerValue("7"), apicontract.NewIntegerValue("8")
	created, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ports.space, OperationID: "case-edit-create", ActionRequest: detective.ActionRequest{Project: ports.scope.Project, Type: "create-case", Case: &detective.Case{ID: "case-edit", Title: "Invoice review", Context: map[string]detective.InputValue{"original": {Scalar: &oldValue}}}}})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := ports.Current(ctx, ports.scope)
	if err != nil {
		t.Fatal(err)
	}
	edit := &detectiveai.CaseEdit{CaseID: created.Case.ID, ExpectedVersion: created.Case.Version, Title: "Resolved invoice review", Context: map[string]detective.InputValue{"reviewed": {Scalar: &newValue}}, Findings: []detective.Finding{{ID: "explanation", Text: "Possible duplicate invoice", Status: "hypothesis"}}, Status: "closed", ClosureReason: "Analyst completed review"}
	proposal := detectiveai.Proposal{ID: "case-edit-proposal", Scope: ports.scope, Basis: snapshot, Digest: "stored-digest", Draft: detectiveai.Draft{Kind: detectiveai.KindCase, Case: edit}}
	if err := ports.Save(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	command := detectiveai.Command{Scope: ports.scope, OperationID: "case-edit-confirm", Proposal: proposal, Binding: detective.OperationBinding{Project: ports.scope.Key, Actor: "actor", ResourceID: proposal.ID, Action: "ai-confirm-case", PayloadDigest: strings.Repeat("a", 64)}}
	first, err := ports.Dispatch(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := ports.Dispatch(ctx, command)
	if err != nil || first != replayed {
		t.Fatalf("lost-ack replay changed Case edit: %+v %+v %v", first, replayed, err)
	}
	state, err := s.State(ctx, "actor", ports.space, ports.scope.Project, "")
	if err != nil || len(state.Cases) != 1 {
		t.Fatalf("edited Case unavailable: %+v %v", state.Cases, err)
	}
	actual := state.Cases[0]
	if actual.Title != edit.Title || actual.Status != "closed" || actual.ClosureReason != edit.ClosureReason || actual.Version != created.Case.Version+1 || !reflect.DeepEqual(actual.Findings, edit.Findings) || actual.Context["original"].Scalar.Str != "7" || actual.Context["reviewed"].Scalar.Str != "8" {
		t.Fatalf("confirmed edit lost context, findings, lifecycle, or replay identity: %+v", actual)
	}
	changed := command
	changed.Binding.PayloadDigest = strings.Repeat("b", 64)
	if _, err := ports.Dispatch(ctx, changed); !errors.Is(err, detective.ErrConflict) {
		t.Fatalf("changed binding replayed Case edit: %v", err)
	}
}
