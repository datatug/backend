package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func sessionPinFixtureQuery(t *testing.T, f hostedSessionFixture) (record.Record, *models4datatug.SharedProjectQuery, record.Record, *models4datatug.DetectiveDocument, detective.Check) {
	t.Helper()
	cr, doc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveChecksCollection, f.request.CheckID)
	if err := f.db.Get(f.ctx, cr); err != nil {
		t.Fatal(err)
	}
	var check detective.Check
	if err := json.Unmarshal(doc.Payload, &check); err != nil {
		t.Fatal(err)
	}
	for _, step := range check.Steps {
		if step.Kind != "query" {
			continue
		}
		folder, id, err := splitDetectiveQueryID(step.QueryID)
		if err != nil {
			t.Fatal(err)
		}
		qr, query := models4datatug.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.ProjectID, folder, id)
		if err := f.db.Get(f.ctx, qr); err != nil {
			t.Fatal(err)
		}
		return qr, query, cr, doc, check
	}
	t.Fatal("fixture Check has no query")
	return nil, nil, nil, nil, detective.Check{}
}

func sessionPinInventory(t *testing.T, f hostedSessionFixture) sessioncontext.RetainedInventory {
	t.Helper()
	repo, err := SessionNativeRepository(f.bridge.options.Mounted, f.scope)
	if err != nil {
		t.Fatal(err)
	}
	var out sessioncontext.RetainedInventory
	err = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		out, err = repo.RetainedInventoryInTransaction(ctx, tx, sessioncontext.RetainedInventoryLimits{MaxDocuments: 1000, MaxBytes: 4 << 20})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHostedSessionPinSourceDenialLeavesNoAcceptance(t *testing.T) {
	f := newHostedSessionFixture(t)
	qr, query, _, _, _ := sessionPinFixtureQuery(t, f)
	// A valid stored SQL query requires the native Shipping source; this one
	// deliberately lacks that grant. Structural pin validation alone admits it.
	query.Query.Type, query.Query.Text = datatug.QueryTypeSQL, "select 1"
	query.Query.Federation, query.Query.ConnectionID = nil, ""
	query.Query.StructuredBody = false
	query.Query.SemanticModel, query.Query.Comparison, query.Query.RelationshipBindings = nil, nil, nil
	if err := query.Query.Validate(); err != nil {
		t.Fatal(err)
	}
	query.Revision = models4datatug.SharedProjectQueryRevision(query.Query)
	if err := query.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, qr) }); err != nil {
		t.Fatal(err)
	}
	before := sessionPinInventory(t, f)
	_, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
	if !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("source denial was ignored: %v", err)
	}
	if !reflect.DeepEqual(before, sessionPinInventory(t, f)) || f.executor.count() != 0 {
		t.Fatal("denied source created session/input/run/operation state or executed")
	}
}

func TestHostedSessionPinCanonicalizesSavedRootQueryCopy(t *testing.T) {
	f := newHostedSessionFixture(t)
	_, query, cr, doc, check := sessionPinFixtureQuery(t, f)
	qr, root := models4datatug.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.ProjectID, "~", "root-query")
	*root = *query
	root.FolderPath, root.QueryID = "~", "root-query"
	root.Query.FolderPath, root.Query.ID = "~", "root-query"
	root.Revision = models4datatug.SharedProjectQueryRevision(root.Query)
	for i := range check.Steps {
		if check.Steps[i].Kind == "query" {
			check.Steps[i].QueryID = "root-query"
		}
	}
	doc.Payload, _ = json.Marshal(check)
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Set(ctx, qr); err != nil {
			return err
		}
		return tx.Set(ctx, cr)
	}); err != nil {
		t.Fatal(err)
	}
	repo, err := SessionNativeRepository(f.bridge.options.Mounted, f.scope)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, f.request.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	pin, _, _, err := f.detective.captureSessionPin(f.ctx, "actor", f.scope, f.request, snapshot, repo.NativeNamespace())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, value := range pin.Definition.Queries {
		if value.QueryID != "root-query" {
			continue
		}
		var pinned datatug.QueryDefWithFolderPath
		if err := json.Unmarshal(value.DefinitionJSON, &pinned); err != nil {
			t.Fatal(err)
		}
		if pinned.FolderPath != "" || value.Revision != root.Revision {
			t.Fatalf("root pin identity changed: %+v", value)
		}
		found = true
	}
	if !found {
		t.Fatal("root query missing from canonical pin")
	}
	if err := f.db.Get(f.ctx, qr); err != nil || root.Query.FolderPath != "~" {
		t.Fatalf("capture mutated storage: %v", err)
	}
}

type sessionPinGetFaultDB struct {
	dal.DB
	fault error
}
type sessionPinGetFaultTx struct {
	dal.ReadTransaction
	fault error
	reads map[string]int
}

func (db sessionPinGetFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, sessionPinGetFaultTx{tx, db.fault, map[string]int{}})
	}, options...)
}
func (tx sessionPinGetFaultTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == models4datatug.SharedProjectQueriesCollection {
		key := r.Key().String()
		tx.reads[key]++
		if tx.reads[key] > 1 {
			return tx.fault
		}
	}
	return tx.ReadTransaction.Get(ctx, r)
}

func TestHostedSessionPinReadFailureDiscardsPartialCapture(t *testing.T) {
	f := newHostedSessionFixture(t)
	repo, err := SessionNativeRepository(f.bridge.options.Mounted, f.scope)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, f.request.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	fault := errors.New("query read failed after catalog admission")
	f.detective.project.db = sessionPinGetFaultDB{f.db, fault}
	pin, currentCase, binding, err := f.detective.captureSessionPin(f.ctx, "actor", f.scope, f.request, snapshot, repo.NativeNamespace())
	if !errors.Is(err, fault) || !reflect.DeepEqual(pin, sessioncontext.DetectiveInputPin{}) || currentCase != nil || !reflect.DeepEqual(binding, detective.OperationBinding{}) {
		t.Fatalf("capture returned partial or swallowed failure: %+v %v", pin, err)
	}
}
