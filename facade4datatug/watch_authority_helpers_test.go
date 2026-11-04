package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

// This borrows the fleet's Firestore-profile DALGO memory DB for ordinary CI.
// It changes only the adapter identity required by the host constructor; the
// existing strict reads-before-writes, snapshots and rollback remain enforced.
// Provider concurrency is covered separately by the required real emulator.
type watchAuthorityDB struct{ dal.DB }

func (watchAuthorityDB) Adapter() dal.Adapter {
	return dal.NewAdapter("firestore", "authority-contract")
}

type watchAuthorityFixture struct {
	s          *CloudWatchService
	scope      WatchCloudScope
	definition watch.Definition
	sourceIDs  []string
}

func newWatchAuthorityFixture(t *testing.T) watchAuthorityFixture {
	t.Helper()
	detective, action, _ := shippingPublishedFixture(t)
	shippingSaveTestQuery(t, detective, action, shippingSQLDefinition("SELECT a.assignment_id AS n FROM requests r JOIN attempts t ON t.request_id=r.request_id JOIN assignments a ON a.attempt_id=t.attempt_id WHERE r.order_id=@order_id"))
	check := shippingSaveTestCheck(t, detective, action, "watch-authority", "shipping/receipt")
	db := watchAuthorityDB{detective.project.db}
	s, e := NewCloudWatchService(CloudWatchOptions{DB: db, Detective: detective, Now: detective.now, Identity: func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error) {
		return watch.RecipientAuthority{AccountID: "personal-1", Email: "actor@example.test", Phone: "+15551234567"}, nil
	}, ProjectUIBase: func(WatchCloudScope) string { return "https://datatug.app/space/space/store/firestore/project/project" }, Enqueue: func(context.Context, string, time.Duration) error { return nil }})
	if e != nil {
		t.Fatal(e)
	}
	scope := WatchCloudScope{action.SpaceID, action.ProjectID, "demo"}
	sources, e := s.Sources(context.Background(), "actor", scope)
	if e != nil {
		t.Fatal(e)
	}
	ids := make([]string, 0, len(sources))
	for _, source := range sources {
		ids = append(ids, source.ID)
	}
	d := watch.Definition{Scope: scope.Scope(), ID: "authority-watch", Title: "Authority Watch", Visibility: "personal", CheckID: check.ID, CheckVersion: "1", Owner: "actor", Schedule: watch.Schedule{IntervalSeconds: 5}, Trigger: "becomes_true", InitialObservation: "baseline", Mode: "continuous"}
	return watchAuthorityFixture{s, scope, d, ids}
}

var errWatchAuthority = errors.New("injected cloud Watch authority failure")

type watchAuthorityFault struct {
	kind, table string
	at, calls   int
	triggered   bool
	err         error
}

func (f *watchAuthorityFault) hit(kind, table string) error {
	if f.kind != "" && f.kind != kind || f.table != "" && f.table != table {
		return nil
	}
	f.calls++
	if f.calls == f.at {
		f.triggered = true
		if f.err != nil {
			return f.err
		}
		return errWatchAuthority
	}
	return nil
}

type watchAuthorityFaultDB struct {
	dal.DB
	fault *watchAuthorityFault
}

func (db watchAuthorityFaultDB) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, o ...dal.TransactionOption) error {
	if e := db.fault.hit("readonly", ""); e != nil {
		return e
	}
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return fn(ctx, watchAuthorityFaultRead{tx, db.fault})
	}, o...)
}
func (db watchAuthorityFaultDB) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, o ...dal.TransactionOption) error {
	if e := db.fault.hit("transaction", ""); e != nil {
		return e
	}
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return fn(ctx, watchAuthorityFaultWrite{tx, db.fault})
	}, o...)
}

type watchAuthorityFaultRead struct {
	dal.ReadTransaction
	fault *watchAuthorityFault
}

func (tx watchAuthorityFaultRead) Get(ctx context.Context, r record.Record) error {
	if e := tx.fault.hit("get", r.Key().Collection()); e != nil {
		return e
	}
	return tx.ReadTransaction.Get(ctx, r)
}
func (tx watchAuthorityFaultRead) GetMulti(ctx context.Context, rows []record.Record) error {
	for _, row := range rows {
		if err := tx.fault.hit("get", row.Key().Collection()); err != nil {
			return err
		}
	}
	return tx.ReadTransaction.GetMulti(ctx, rows)
}
func (tx watchAuthorityFaultRead) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	table := q.(dal.StructuredQuery).From().Base().(dal.CollectionRef).Name()
	if e := tx.fault.hit("query", table); e != nil {
		return nil, e
	}
	r, e := tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
	if e != nil {
		return nil, e
	}
	return watchAuthorityFaultReader{r, tx.fault, table}, nil
}

type watchAuthorityFaultReader struct {
	dal.RecordsReader
	fault *watchAuthorityFault
	table string
}

func (r watchAuthorityFaultReader) Next() (record.Record, error) {
	if e := r.fault.hit("next", r.table); e != nil {
		return nil, e
	}
	return r.RecordsReader.Next()
}

type watchAuthorityFaultWrite struct {
	dal.ReadwriteTransaction
	fault *watchAuthorityFault
}

func (tx watchAuthorityFaultWrite) Get(ctx context.Context, r record.Record) error {
	return (watchAuthorityFaultRead{tx.ReadwriteTransaction, tx.fault}).Get(ctx, r)
}
func (tx watchAuthorityFaultWrite) GetMulti(ctx context.Context, rows []record.Record) error {
	return (watchAuthorityFaultRead{tx.ReadwriteTransaction, tx.fault}).GetMulti(ctx, rows)
}
func (tx watchAuthorityFaultWrite) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	return (watchAuthorityFaultRead{tx.ReadwriteTransaction, tx.fault}).ExecuteQueryToRecordsReader(ctx, q)
}
func (tx watchAuthorityFaultWrite) Set(ctx context.Context, r record.Record) error {
	if e := tx.fault.hit("set", r.Key().Collection()); e != nil {
		return e
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}
func (tx watchAuthorityFaultWrite) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	if e := tx.fault.hit("insert", r.Key().Collection()); e != nil {
		return e
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, o...)
}
func (tx watchAuthorityFaultWrite) Update(ctx context.Context, k *record.Key, u []update.Update, p ...dal.Precondition) error {
	if e := tx.fault.hit("update", k.Collection()); e != nil {
		return e
	}
	return tx.ReadwriteTransaction.Update(ctx, k, u, p...)
}
func (tx watchAuthorityFaultWrite) Delete(ctx context.Context, k *record.Key) error {
	if e := tx.fault.hit("delete", k.Collection()); e != nil {
		return e
	}
	return tx.ReadwriteTransaction.Delete(ctx, k)
}
func requireWatchAuthorityError(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v; want %v", got, want)
	}
}

// DALGO memory serializes JSON; Firestore serializes firestore tags and int64.
// Keep the private enrollment fields and scalar engine metadata in the explicit
// provider shape without changing production models to satisfy a test adapter.
type watchAuthorityEnrollmentWire struct {
	WatchRunnerEnrollment
	Environment string `json:"environment"`
	TokenHash   string `json:"tokenHash"`
	RequestHash string `json:"requestHash"`
}

func watchAuthorityWire(r record.Record) record.Record {
	if g, ok := r.Data().(*WatchRunnerEnrollment); ok {
		return record.NewRecordWithData(r.Key(), &watchAuthorityEnrollmentWire{*g, g.Environment, g.TokenHash, g.RequestHash})
	}
	return r
}
func watchAuthorityNormalize(r record.Record) {
	if m, ok := r.Data().(map[string]any); ok {
		for _, field := range []string{"revision", "pendingOutbox", "ready", "updated"} {
			if v, ok := m[field].(float64); ok {
				m[field] = int64(v)
			}
		}
	}
}

type watchAuthorityCodecRead struct{ dal.ReadTransaction }

func (tx watchAuthorityCodecRead) Get(ctx context.Context, r record.Record) error {
	if g, ok := r.Data().(*WatchRunnerEnrollment); ok {
		wire := watchAuthorityEnrollmentWire{}
		raw := record.NewRecordWithData(r.Key(), &wire)
		e := tx.ReadTransaction.Get(ctx, raw)
		r.SetError(e)
		if e == nil {
			*g = wire.WatchRunnerEnrollment
			g.Environment = wire.Environment
			g.TokenHash = wire.TokenHash
			g.RequestHash = wire.RequestHash
		}
		return e
	}
	if m, ok := r.Data().(map[string]any); ok {
		value := map[string]any{}
		e := tx.ReadTransaction.Get(ctx, record.NewRecordWithData(r.Key(), &value))
		r.SetError(e)
		if e == nil {
			for k := range m {
				delete(m, k)
			}
			for k, v := range value {
				m[k] = v
			}
			watchAuthorityNormalize(r)
		}
		return e
	}
	e := tx.ReadTransaction.Get(ctx, r)
	if e == nil {
		watchAuthorityNormalize(r)
	}
	return e
}
func (tx watchAuthorityCodecRead) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	q := query.(dal.StructuredQuery)
	from := q.From().Base().(dal.CollectionRef)
	enrollment := from.Name() == "watchRunnerEnrollments"
	neutralEnrollment := false
	if enrollment && q.IntoRecord() != nil {
		_, neutralEnrollment = q.IntoRecord().Data().(*map[string]any)
	}
	maps := strings.HasPrefix(from.Name(), "dt_watch_")
	if enrollment || maps {
		if q.IntoRecord() == nil {
			return nil, errors.New("missing provider record factory")
		}
		builder := dal.From(from).NewQuery().Where(watchAuthorityCondition(q.Where())).Limit(q.Limit())
		if len(q.OrderBy()) > 0 {
			builder = builder.OrderBy(q.OrderBy()...)
		}
		if q.StartAfter() != "" {
			builder = builder.StartAfter(q.StartAfter())
		}
		query = builder.SelectIntoRecord(func() record.Record {
			var data any = new(watchAuthorityEnrollmentWire)
			if maps || neutralEnrollment {
				data = new(map[string]any)
			}
			return record.NewRecordWithData(record.NewIncompleteKey(from.Name(), reflect.String, from.Parent()), data)
		})
	}
	if from.Name() == watchScopesCollection && q.Where() != nil {
		comparison := q.Where().(dal.Comparison)
		builder := dal.From(from).NewQuery().Limit(q.Limit()).OrderBy(q.OrderBy()...).StartAfter(dal.Cursor(comparison.Right.(dal.Constant).Value.(string)))
		query = builder.SelectIntoRecord(q.IntoRecord)
	}
	r, e := tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, query)
	if e != nil {
		return nil, e
	}
	return watchAuthorityCodecReader{r, enrollment && !neutralEnrollment, maps}, nil
}

type watchAuthorityCodecReader struct {
	dal.RecordsReader
	enrollment, maps bool
}

func (r watchAuthorityCodecReader) Next() (record.Record, error) {
	row, e := r.RecordsReader.Next()
	if e != nil {
		return row, e
	}
	if r.enrollment {
		w := row.Data().(*watchAuthorityEnrollmentWire)
		g := w.WatchRunnerEnrollment
		g.Environment = w.Environment
		g.TokenHash = w.TokenHash
		g.RequestHash = w.RequestHash
		return record.NewRecordWithData(row.Key(), &g), nil
	}
	if r.maps {
		row = record.NewRecordWithData(row.Key(), *row.Data().(*map[string]any))
	}
	watchAuthorityNormalize(row)
	return row, nil
}

type watchAuthorityCodecWrite struct{ dal.ReadwriteTransaction }

func (tx watchAuthorityCodecWrite) Get(ctx context.Context, r record.Record) error {
	return (watchAuthorityCodecRead{tx.ReadwriteTransaction}).Get(ctx, r)
}
func (tx watchAuthorityCodecWrite) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	return (watchAuthorityCodecRead{tx.ReadwriteTransaction}).ExecuteQueryToRecordsReader(ctx, q)
}
func (tx watchAuthorityCodecWrite) Set(ctx context.Context, r record.Record) error {
	return tx.ReadwriteTransaction.Set(ctx, watchAuthorityWire(r))
}
func (tx watchAuthorityCodecWrite) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	return tx.ReadwriteTransaction.Insert(ctx, watchAuthorityWire(r), o...)
}
func (db watchAuthorityDB) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error { return fn(ctx, watchAuthorityCodecRead{tx}) }, o...)
}
func (db watchAuthorityDB) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return fn(ctx, watchAuthorityCodecWrite{tx})
	}, o...)
}
func (db watchAuthorityDB) Get(ctx context.Context, r record.Record) error {
	return db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error { return tx.Get(ctx, r) })
}

// The memory adapter's predicate evaluator does not implement its typed ID
// sentinel. Enrollment payload IDs are checked against the immutable row key by
// production; map this one provider query to that exact stored field in tests.
func watchAuthorityCondition(c dal.Condition) dal.Condition {
	switch v := c.(type) {
	case dal.Comparison:
		if f, ok := v.Left.(dal.FieldRef); ok && f.IsID() {
			v.Left = dal.Field("id")
		}
		return v
	case dal.GroupCondition:
		items := v.Conditions()
		mapped := make([]dal.Condition, len(items))
		for i, item := range items {
			mapped[i] = watchAuthorityCondition(item)
		}
		return dal.NewGroupCondition(v.Operator(), mapped...)
	}
	return c
}

func watchAuthoritySetActorRole(t *testing.T, f watchAuthorityFixture, role string) {
	t.Helper()
	ctx := context.Background()
	projectRef := projectFixtureRef(f.scope.SpaceID, f.scope.ProjectID)
	if e := f.s.detective.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		pr, linked := models4datatug.NewSharedLinkedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
		if e := tx.Get(ctx, pr); e != nil {
			return e
		}
		roles, e := readProjectContactRoles(projectRef.SpaceID, linked.WithRelatedAndIDs, f.s.detective.project.ownerLinks.catalog)
		if e != nil {
			return e
		}
		for ref, previous := range roles {
			state, e := f.s.detective.project.ownerLinks.contacts.ReadCurrentProjectContact(ctx, sharedProjectReadTransaction{tx}, ref)
			if e != nil {
				return e
			}
			if state.UserID != "actor" {
				continue
			}
			cr, cg := fixtureGraphRecord(ref)
			if e := tx.Get(ctx, cr); e != nil {
				return e
			}
			pc := contract4linkage.RelationshipItemRolesCommand{ItemRef: ref.ItemRef, Remove: &contract4linkage.RolesCommand{RolesOfItem: previous}, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{role}}}
			cc := contract4linkage.RelationshipItemRolesCommand{ItemRef: projectRef.ItemRef, Remove: &contract4linkage.RolesCommand{RolesToItem: previous}, Add: &contract4linkage.RolesCommand{RolesToItem: []string{role}}}
			if role == "" { // Remove every role: the actor keeps no project rights.
				pc.Add, cc.Add = nil, nil
			}
			if _, e = linked.ApplyDirectedRelationshipAndID(f.s.now(), "current-authority", projectRef.SpaceID, pc); e != nil {
				return e
			}
			if _, e = cg.ApplyDirectedRelationshipAndID(f.s.now(), "current-authority", ref.SpaceID, cc); e != nil {
				return e
			}
			if e = tx.Update(ctx, pr.Key(), []update.Update{update.ByFieldName("related", linked.Related), update.ByFieldName("relatedIDs", linked.RelatedIDs)}); e != nil {
				return e
			}
			return tx.Update(ctx, cr.Key(), []update.Update{update.ByFieldName("related", cg.Related), update.ByFieldName("relatedIDs", cg.RelatedIDs)})
		}
		return errors.New("actor project-contact missing")
	}); e != nil {
		t.Fatal(e)
	}
}

func (db watchAuthorityDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	var reader dal.RecordsReader
	e := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		reader, e = tx.ExecuteQueryToRecordsReader(ctx, q)
		return e
	})
	return reader, e
}
func (db watchAuthorityFaultDB) Get(ctx context.Context, r record.Record) error {
	if e := db.fault.hit("get", r.Key().Collection()); e != nil {
		return e
	}
	return db.DB.Get(ctx, r)
}
func (db watchAuthorityFaultDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	table := q.(dal.StructuredQuery).From().Base().(dal.CollectionRef).Name()
	if e := db.fault.hit("query", table); e != nil {
		return nil, e
	}
	reader, e := db.DB.ExecuteQueryToRecordsReader(ctx, q)
	if e != nil {
		return nil, e
	}
	return watchAuthorityFaultReader{reader, db.fault, table}, nil
}
func (r watchAuthorityFaultReader) Close() error {
	e := r.RecordsReader.Close()
	if failure := r.fault.hit("close", r.table); failure != nil {
		return failure
	}
	return e
}
