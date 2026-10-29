package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestHostedLifecycleForeignSessionSourceContracts(t *testing.T) {
	scope := datatug.ProjectLifecycleScope{SpaceID: "space", Project: "reviewed"}
	ns := sessioncontext.NativeNamespace{SpaceID: "space", ProjectID: "foreign"}
	source, subject, err := EmbeddedDemoSessionScope(ns.SpaceID, ns.ProjectID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	template := embeddedDemoQueries()[0]
	template.CreatedAt = sharedTestTime.Format("2006-01-02T15:04:05Z07:00")
	definition, err := json.Marshal(template)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"valid", "same namespace", "ordinary", "work item", "legacy context", "digest context", "unknown context scope", "unknown context subject", "legacy provenance", "digest provenance", "unknown provenance scope", "native wrong store", "native reverse target", "native wrong space", "native unknown scope", "native unknown subject", "native malformed definition", "native changed query", "native wrong query ID"} {
		t.Run(mode, func(t *testing.T) {
			subjects := []sessioncontext.RetainedScopedSubject{{Scope: source, Subject: subject}}
			sources := sessioncontext.RetainedSessionSources{Contexts: []sessioncontext.RetainedContextBinding{{Scopes: []sessioncontext.Scope{source}, Subjects: subjects}}, Provenance: []sessioncontext.RetainedSessionProvenance{{Scopes: []sessioncontext.Scope{source}}}, Native: []sessioncontext.RetainedDetectiveExecution{{Scope: source, Subjects: subjects, Dispatch: sessioncontext.DetectiveDispatchBinding{NativeStoreID: m.FirestoreStoreID, NativeSpaceID: ns.SpaceID, NativeProjectID: ns.ProjectID}, Definition: sessioncontext.DetectiveCheckDefinitionPin{Queries: []sessioncontext.DetectiveAcceptedQueryPin{{QueryID: template.FolderPath + "/" + template.ID, DefinitionJSON: definition}}}}}}
			namespace := ns
			switch mode {
			case "same namespace":
				namespace.ProjectID = scope.Project
			case "ordinary":
				sources.Ordinary = []sessioncontext.RetainedOrdinaryExecution{{}}
			case "work item":
				sources.Contexts[0].WorkItemID = "work"
			case "legacy context":
				sources.Contexts[0].LegacySourceID = "legacy"
			case "digest context":
				sources.Contexts[0].SourceDigest = watchHash("digest")
			case "unknown context scope":
				sources.Contexts[0].Scopes[0].IdentityDomain = "unresolved"
			case "unknown context subject":
				sources.Contexts[0].Subjects[0].Subject.ModelRef = "unresolved"
			case "legacy provenance":
				sources.Provenance[0].LegacySourceID = "legacy"
			case "digest provenance":
				sources.Provenance[0].SourceDigest = watchHash("digest")
			case "unknown provenance scope":
				sources.Provenance[0].Scopes[0].IdentityDomain = "unresolved"
			case "native wrong store":
				sources.Native[0].Dispatch.NativeStoreID = m.GithubStoreID
			case "native reverse target":
				sources.Native[0].Dispatch.NativeProjectID = scope.Project
			case "native wrong space":
				sources.Native[0].Dispatch.NativeSpaceID = "foreign-space"
			case "native unknown scope":
				sources.Native[0].Scope.IdentityDomain = "unresolved"
			case "native unknown subject":
				sources.Native[0].Subjects[0].Subject.ModelRef = "unresolved"
			case "native malformed definition":
				sources.Native[0].Definition.Queries[0].DefinitionJSON = []byte(`{"unknown":true}`)
			case "native changed query":
				changed := template
				changed.Text = "select * from sensitive"
				sources.Native[0].Definition.Queries[0].DefinitionJSON, _ = json.Marshal(changed)
			case "native wrong query ID":
				sources.Native[0].Definition.Queries[0].QueryID = "customers"
			}
			if got := foreignEmbeddedSessionSources(scope, namespace, sources); got != (mode == "valid") {
				t.Fatal("foreign source excluded without exact contract", mode, got)
			}
		})
	}
}

type hostedSessionDiscoveryTx struct {
	dal.ReadTransaction
	rows map[string][]record.Record
	fail bool
}

func (tx hostedSessionDiscoveryTx) ExecuteQueryToRecordsReader(_ context.Context, q dal.Query) (dal.RecordsReader, error) {
	if tx.fail {
		return nil, errUsageReader
	}
	name := q.(dal.StructuredQuery).From().Base().(interface{ Name() string }).Name()
	return &mockInventoryReader{rows: tx.rows[name]}, nil
}
func TestHostedLifecycleSessionDiscoveryRejectsUnresolvedNamespaces(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	p := f.services.Project.hostedLifecycle
	sum := sha256.Sum256([]byte(m.FirestoreStoreID + "\x00foreign"))
	root := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "space"), "ext", "datatug")
	namespace := record.NewKeyWithParentAndID(root, "sessionProjects", hex.EncodeToString(sum[:]))
	for _, mode := range []string{"query failure", "foreign owner ignored", "missing parent", "bad namespace", "wrong extension", "wrong space", "unsafe space", "missing session", "bad payload", "conflicting project", "unmatched namespace", "missing owning joins"} {
		t.Run(mode, func(t *testing.T) {
			parent := namespace
			collection := sessioncontext.Sessions
			payload := `{"projectId":"foreign"}`
			switch mode {
			case "foreign owner ignored":
				parent = record.NewKeyWithID("sessionProjects", namespace.ID)
			case "missing parent":
				parent = root
			case "bad namespace":
				parent = record.NewKeyWithParentAndID(root, "sessionProjects", "invalid")
			case "wrong extension":
				parent = record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(root, "nested", "child"), "sessionProjects", namespace.ID)
			case "wrong space":
				parent = record.NewKeyWithParentAndID(watchGlobalRoot(), "sessionProjects", namespace.ID)
			case "unsafe space":
				parent = record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "bad/id"), "ext", "datatug"), "sessionProjects", namespace.ID)
			case "missing session":
				collection = sessioncontext.Entries
			case "bad payload":
				payload = `{"projectId":true}`
			case "unmatched namespace":
				parent = record.NewKeyWithParentAndID(root, "sessionProjects", watchHash("unknown"))
			}
			raw := map[string]any{"payload": payload}
			rows := map[string][]record.Record{collection: {record.NewRecordWithData(record.NewKeyWithParentAndID(parent, collection, "one"), &raw)}}
			if mode == "conflicting project" {
				other := map[string]any{"payload": `{"projectId":"different"}`}
				rows[collection] = append(rows[collection], record.NewRecordWithData(record.NewKeyWithParentAndID(parent, collection, "two"), &other))
			}
			known, err := p.unrelatedHostedSessionSources(context.Background(), hostedSessionDiscoveryTx{rows: rows, fail: mode == "query failure"}, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
			if mode == "foreign owner ignored" {
				if err != nil || !known {
					t.Fatal("unowned session collection treated as DataTug source", known, err)
				}
			} else if err == nil || known {
				t.Fatal("unresolved owned namespace accepted", mode, known, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := &hostedFinalCancelContext{Context: ctx}
	if _, err := p.unrelatedHostedSessionSources(first, hostedSessionDiscoveryTx{}, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	final := &hostedFinalCancelContext{Context: ctx, at: first.checks, cancel: cancel}
	known, err := p.unrelatedHostedSessionSources(final, hostedSessionDiscoveryTx{}, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
	if known || !errors.Is(err, context.Canceled) {
		t.Fatal("final reverse discovery cancellation accepted", known, err)
	}
}

type hostedSessionChangingMount struct {
	db           dal.DB
	calls, badAt int
}

func (m *hostedSessionChangingMount) ID() string {
	m.calls++
	if m.calls == m.badAt {
		return "bad/mount"
	}
	return "datatug-sessions"
}
func (m *hostedSessionChangingMount) DB() dal.DB { return m.db }

type hostedSessionEmptyOwningTx struct{ dal.ReadTransaction }

func (tx hostedSessionEmptyOwningTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if _, ok := q.(dal.StructuredQuery).From().Base().(dal.CollectionGroupRef); !ok {
		return &mockInventoryReader{}, nil
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

func hostedLifecycleForeignContext(t *testing.T, ctx context.Context, f hostedLifecycleFixture) *sessioncontext.DALRepository {
	t.Helper()
	mount := f.services.Project.hostedLifecycle.mounted
	selected, err := SessionOperationScopeFor(mount, m.FirestoreStoreID, "foreign", f.scope.SpaceID, "foreign")
	if err != nil {
		t.Fatal(err)
	}
	repo, err := SessionNativeRepository(mount, selected)
	if err != nil {
		t.Fatal(err)
	}
	service, err := sessioncontext.NewNativePinService(repo, func(context.Context, sessioncontext.Access) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	source, _, err := EmbeddedDemoSessionScope(f.scope.SpaceID, "foreign", "demo")
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.Execute(ctx, sessioncontext.Principal{Actor: "actor", DatabaseID: mount.ID(), ProjectID: "foreign"}, sessioncontext.Command{OpID: "foreign-create", Action: "createSession", SessionID: "foreign-session", BagID: "foreign-bag", DatabaseID: mount.ID(), ProjectID: "foreign", Scope: &source, Title: "Foreign demo context"})
	if err != nil {
		t.Fatal(err)
	}
	return repo
}
func TestHostedLifecycleSessionDiscoveryMountedIdentityAndCompleteness(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	repo := hostedLifecycleForeignContext(t, ctx, f)
	p := f.services.Project.hostedLifecycle
	if err := f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		budget := projectUsageReadBudget{Documents: 10000, Bytes: 16 << 20}
		known, err := p.unrelatedHostedSessionSources(ctx, tx, f.scope, &budget)
		if err != nil || !known {
			t.Fatal("actual foreign context failed", known, err)
		}
		used := (16 << 20) - budget.Bytes
		known, err = p.unrelatedHostedSessionSources(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 10000, Bytes: used - 1})
		if err == nil || known {
			t.Fatal("descriptor amplification exceeded total byte budget", known, err)
		}
		known, err = p.unrelatedHostedSessionSources(ctx, hostedSessionEmptyOwningTx{tx}, f.scope, &projectUsageReadBudget{Documents: 10000, Bytes: 16 << 20})
		if err == nil || known {
			t.Fatal("discovery/owning namespace count mismatch accepted", known, err)
		}
		original := p.mounted
		defer func() { p.mounted = original }()
		failures := 0
		for badAt := 1; badAt < 8; badAt++ {
			p.mounted = &hostedSessionChangingMount{db: f.db, badAt: badAt}
			known, err = p.unrelatedHostedSessionSources(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 10000, Bytes: 16 << 20})
			if err != nil {
				failures++
				if known {
					t.Fatal("invalid mounted identity certified")
				}
			}
		}
		if failures < 2 {
			t.Fatal("mount identity was not revalidated", failures)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A syntactically valid retained envelope cannot replace the owning complete
	// context join. Remove the required default bag and prove the projector fails.
	var inventory sessioncontext.RetainedInventory
	err := f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		inventory, e = repo.RetainedInventoryInTransaction(ctx, tx, sessioncontext.RetainedInventoryLimits{MaxDocuments: 10000, MaxBytes: 16 << 20})
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	var bag string
	for _, doc := range inventory.Documents {
		if doc.Collection == sessioncontext.Bags {
			bag = doc.ID
			break
		}
	}
	if bag == "" {
		t.Fatal("missing default bag")
	}
	sum := sha256.Sum256([]byte(m.FirestoreStoreID + "\x00foreign"))
	parent := record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", f.scope.SpaceID), "ext", "datatug"), "sessionProjects", hex.EncodeToString(sum[:]))
	if err = f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, record.NewKeyWithParentAndID(parent, sessioncontext.Bags, bag))
	}); err != nil {
		t.Fatal(err)
	}
	if err = f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		known, e := p.unrelatedHostedSessionSources(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 10000, Bytes: 16 << 20})
		if e == nil || known {
			t.Fatal("missing owning context join accepted", known, e)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
