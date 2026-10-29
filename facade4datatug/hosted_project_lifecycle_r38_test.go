package facade4datatug

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestHostedLifecycleManifestCoversActualPostmortemStorageLiterals(t *testing.T) {
	manifest := hostedLifecycleCollections()
	found := map[string]bool{}
	for _, dir := range []string{".", "../models4datatug"} {
		files, err := filepath.Glob(filepath.Join(dir, "postmortem*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(parsed, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				value, err := strconv.Unquote(literal.Value)
				if err != nil {
					return true
				}
				if strings.HasPrefix(value, "postmortem") && len(value) > len("postmortem") && value[len("postmortem")] >= 'A' && value[len("postmortem")] <= 'Z' {
					found[value] = true
					if !slices.Contains(manifest, value) {
						t.Errorf("actual Postmortem storage family %s in %s omitted from lifecycle source registry", value, name)
					}
				}
				return true
			})
		}
	}
	if len(found) < 14 {
		t.Fatal("structural source scan did not inspect the owning storage family", found)
	}
}
func TestHostedLifecycleRetainedPostmortemOrphansDisableActions(t *testing.T) {
	for _, collection := range []string{"postmortemProposals", "postmortemEvidence", "postmortemPromotions", "postmortemPromotionOutcomes", "postmortemPromotionRequests", "postmortemReconciliations", "postmortemApprovals", "postmortemEmailBudgets"} {
		t.Run(collection, func(t *testing.T) {
			f := newHostedLifecycleFixture(t)
			ctx := context.Background()
			raw := map[string]any{"retained": "unknown reference"}
			key := m.NewDetectiveDocumentKey(f.scope.SpaceID, f.scope.Project, collection, "orphan")
			if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, record.NewRecordWithData(key, &raw))
			}); err != nil {
				t.Fatal(err)
			}
			review := f.review(t, datatug.ProjectObjectRef{Kind: "query", ID: "customers"})
			if review.Complete || review.CanArchive || review.CanDelete {
				t.Fatal("omitted retained family was certified", review)
			}
		})
	}
}
func TestHostedLifecycleGlobalWatchMetadataUsesOwningScope(t *testing.T) {
	for _, mode := range []string{"matching change", "foreign change", "matching scope", "foreign scope", "orphan query change"} {
		t.Run(mode, func(t *testing.T) {
			f := newHostedLifecycleFixture(t)
			ctx := context.Background()
			scope := WatchCloudScope{SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, Environment: "prod"}
			if strings.HasPrefix(mode, "foreign") {
				scope.ProjectID = "foreign-project"
			}
			err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if strings.HasSuffix(mode, "scope") {
					return tx.Set(ctx, watchScopeRecord(scope, &watchActiveScope{SpaceID: scope.SpaceID, ProjectID: scope.ProjectID, Environment: scope.Environment, Enabled: true, Generation: 1, TickID: watchHash("tick"), NextTick: sharedTestTime}))
				}
				kind := "watch"
				if mode == "orphan query change" {
					kind = "query"
					scope.Environment = ""
				}
				return writeWatchChange(ctx, tx, scope, kind, "opaque-resource", "1", sharedTestTime)
			})
			if err != nil {
				t.Fatal(err)
			}
			review := f.review(t, datatug.ProjectObjectRef{Kind: "query", ID: "customers"})
			want := strings.HasPrefix(mode, "foreign")
			if review.Complete != want || review.CanArchive != want {
				t.Fatal("global metadata was rebound or skipped", mode, review)
			}
		})
	}
}

type hostedFinalCancelContext struct {
	context.Context
	checks, at int
	cancel     context.CancelFunc
}

func (ctx *hostedFinalCancelContext) Err() error {
	ctx.checks++
	if ctx.at > 0 && ctx.checks == ctx.at {
		ctx.cancel()
	}
	return ctx.Context.Err()
}
func TestHostedLifecycleInventoryFinalCancellationReturnsZero(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	p := f.services.Project.hostedLifecycle
	run := func(ctx context.Context) (out ProjectLifecycleInventoryView, err error) {
		outer := f.db.RunReadonlyTransaction(context.Background(), func(_ context.Context, tx dal.ReadTransaction) error {
			out, err = p.ReadProjectLifecycleInventory(ctx, tx, f.scope)
			return nil
		})
		if outer != nil {
			t.Fatal(outer)
		}
		return
	}
	probe := &hostedFinalCancelContext{Context: context.Background()}
	baseline, err := run(probe)
	if err != nil || !baseline.Snapshot.Complete {
		t.Fatal("positive final-check baseline missing", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	final := &hostedFinalCancelContext{Context: ctx, at: probe.checks, cancel: cancel}
	out, err := run(final)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(out, ProjectLifecycleInventoryView{}) {
		t.Fatalf("final cancellation returned partial inventory: %+v %v", out, err)
	}
}

func TestHostedLifecycleUnrelatedHealthyDemoNamespaceDoesNotDisableProject(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	command := sharedCommand()
	command.CommandID = "foreign-project"
	foreign, err := f.services.Project.Create(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	mount := f.services.Project.hostedLifecycle.mounted
	selected, err := SessionOperationScopeFor(mount, m.FirestoreStoreID, foreign.ProjectID, foreign.SpaceID, foreign.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := f.services.Project.GuardedSessionRepository(mount, selected, "actor")
	if err != nil {
		t.Fatal(err)
	}
	service, err := sessioncontext.NewNativePinService(repo, func(context.Context, sessioncontext.Access) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	principal := sessioncontext.Principal{Actor: "actor", DatabaseID: mount.ID(), ProjectID: foreign.ProjectID}
	source, subject, err := EmbeddedDemoSessionScope(foreign.SpaceID, foreign.ProjectID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	create, err := service.Execute(ctx, principal, sessioncontext.Command{OpID: "foreign-create", Action: "createSession", SessionID: "foreign-session", BagID: "foreign-bag", DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Scope: &source, Title: "Foreign demo context"})
	if err != nil {
		t.Fatal(err)
	}
	value := apicontract.NewIntegerValue("1")
	_, err = service.Execute(ctx, principal, sessioncontext.Command{OpID: "foreign-put", Action: "putEntry", SessionID: "foreign-session", BagID: "foreign-bag", EntryID: "invoice", RevisionID: "invoice-rev", ExpectedVersion: create.Receipt.SessionVersion, ExpectedBagVersion: 1, Scope: &source, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		inventory, err := repo.RetainedInventoryInTransaction(ctx, tx, sessioncontext.RetainedInventoryLimits{MaxDocuments: 10000, MaxBytes: 16 << 20})
		if err != nil {
			t.Fatalf("owning retained read failed: %v", err)
		}
		_, err = sessioncontext.ProjectRetainedSessionSources(ctx, inventory)
		if err != nil {
			t.Fatalf("owning projector failed for %d documents: %v", len(inventory.Documents), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	review := f.review(t, datatug.ProjectObjectRef{Kind: "query", ID: "customers"})
	if !review.Complete || !review.CanArchive {
		t.Fatal("unrelated proven external demo context disabled project", review)
	}
	// The same namespace becomes unknown when a semantic source contract cannot
	// be resolved. An opaque ConceptID/ModelRef must never be treated as project ID.
	snapshot, err := service.GetSnapshot(ctx, principal, "foreign-session")
	if err != nil {
		t.Fatal(err)
	}
	unknown := subject
	unknown.ModelRef = "meaning://unresolved/model"
	unknown.ConceptID = "customers"
	_, err = service.Execute(ctx, principal, sessioncontext.Command{OpID: "foreign-unknown", Action: "putEntry", SessionID: "foreign-session", BagID: "foreign-bag", EntryID: "unknown", RevisionID: "unknown-rev", ExpectedVersion: snapshot.Session.Version, ExpectedBagVersion: snapshot.Bags[0].Version, Scope: &source, Subject: &unknown, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}})
	if err != nil {
		t.Fatal(err)
	}
	review = f.review(t, datatug.ProjectObjectRef{Kind: "query", ID: "customers"})
	if review.Complete || review.CanArchive {
		t.Fatal("unresolved foreign semantic contract was excluded", review)
	}
}

// Core's Firestore retained reader uses a map value factory; the memory engine
// decodes through pointers. Preserve the real owning reader and adapt only that
// wire convention in this unit fixture. Actual adapter conformance is separately
// required by TestHostedProjectLifecycleFirestoreRoundtrip.
type hostedLifecycleMapRead struct{ dal.ReadTransaction }
type hostedLifecycleMapRW struct{ dal.ReadwriteTransaction }

func hostedLifecycleMapQuery(ctx context.Context, executor dal.QueryExecutor, query dal.Query) (dal.RecordsReader, error) {
	q := query.(dal.StructuredQuery)
	// The owning Watch fixture already preserves its native scalar/map codec.
	// Collection groups remain neutral and bypass that collection-only wrapper.
	if from, ok := q.From().Base().(dal.CollectionRef); ok && strings.HasPrefix(from.Name(), "dt_watch_") {
		return (watchAuthorityCodecRead{ReadTransaction: executor.(dal.ReadTransaction)}).ExecuteQueryToRecordsReader(ctx, query)
	}
	prototype := q.IntoRecord()
	if prototype != nil {
		if _, ok := prototype.Data().(map[string]any); ok {
			from := q.From().Base().(dal.CollectionRef)
			builder := dal.From(from).NewQuery().Where(q.Where()).Limit(q.Limit())
			if len(q.OrderBy()) > 0 {
				builder = builder.OrderBy(q.OrderBy()...)
			}
			query = builder.SelectIntoRecord(func() record.Record {
				return record.NewRecordWithData(record.NewIncompleteKey(from.Name(), reflect.String, from.Parent()), new(map[string]any))
			})
		}
	}
	return executor.ExecuteQueryToRecordsReader(ctx, query)
}
func (tx hostedLifecycleMapRead) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	return hostedLifecycleMapQuery(ctx, tx.ReadTransaction, q)
}
func (tx hostedLifecycleMapRW) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	return hostedLifecycleMapQuery(ctx, tx.ReadwriteTransaction, q)
}
func (db hostedLifecycleTestDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, hostedLifecycleMapRead{tx})
	}, options...)
}
func (db hostedLifecycleTestDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, hostedLifecycleMapRW{tx})
	}, options...)
}
