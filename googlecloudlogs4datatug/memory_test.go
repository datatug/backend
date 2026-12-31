package googlecloudlogs4datatug

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

// memoryDB exercises adapter orchestration in the ordinary Go test job. The
// integration suite separately proves Firestore concurrency and persistence.
type memoryDB struct {
	dal.DB
	mu   sync.Mutex
	rows map[string][]byte
}
type memoryTx struct {
	dal.ReadwriteTransaction
	rows map[string][]byte
}

func newMemoryDB() *memoryDB { return &memoryDB{rows: make(map[string][]byte)} }
func (d *memoryDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, _ ...dal.TransactionOption) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	copyRows := make(map[string][]byte, len(d.rows))
	for k, v := range d.rows {
		copyRows[k] = append([]byte(nil), v...)
	}
	if err := worker(ctx, memoryTx{rows: copyRows}); err != nil {
		return err
	}
	d.rows = copyRows
	return nil
}
func (d *memoryDB) Get(_ context.Context, row record.Record) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return readMemory(d.rows, row)
}
func (d *memoryDB) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	structured, ok := query.(dal.StructuredQuery)
	if !ok {
		return nil, fmt.Errorf("unsupported memory query %T", query)
	}
	source := structured.From().Base().(dal.CollectionRef)
	collection := source.Name()
	prefix := collection + "/"
	if source.Parent() != nil {
		prefix = source.Parent().String() + "/" + prefix
	}
	var comparison dal.Comparison
	hasWhere := false
	if structured.Where() != nil {
		comparison, ok = structured.Where().(dal.Comparison)
		if !ok {
			return nil, fmt.Errorf("unsupported memory where clause %T", structured.Where())
		}
		hasWhere = true
	}
	prototype := structured.IntoRecord()
	dataType := reflect.TypeOf(prototype.Data())
	if dataType.Kind() != reflect.Pointer {
		return nil, fmt.Errorf("memory query target must be pointer, got %s", dataType)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	keys := make([]string, 0)
	for key := range d.rows {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	results := make([]record.Record, 0, structured.Limit())
	after := string(structured.StartAfter())
	for _, storedKey := range keys {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := strings.TrimPrefix(storedKey, prefix)
		if after != "" && id <= after {
			continue
		}
		data := reflect.New(dataType.Elem())
		if err := json.Unmarshal(d.rows[storedKey], data.Interface()); err != nil {
			return nil, err
		}
		if hasWhere {
			field := comparison.Left.(dal.FieldRef).Name()
			value := comparison.Right.(dal.Constant).Value
			fieldValue, found := memoryFieldValue(data.Elem(), field)
			if !found {
				continue
			}
			switch comparison.Operator {
			case dal.Equal:
				if !reflect.DeepEqual(fieldValue.Interface(), value) {
					continue
				}
			case dal.LessOrEqual:
				tVal, isTimeVal := value.(time.Time)
				tField, isTimeField := fieldValue.Interface().(time.Time)
				if isTimeVal && isTimeField {
					if tField.After(tVal) {
						continue
					}
				} else {
					return nil, fmt.Errorf("unsupported LessOrEqual comparison between %T and %T", fieldValue.Interface(), value)
				}
			default:
				return nil, fmt.Errorf("unsupported memory comparison operator %v", comparison.Operator)
			}
		}
		results = append(results, record.NewRecordWithData(record.NewKeyWithParentAndID(source.Parent(), collection, id), data.Interface()))
		if structured.Limit() > 0 && len(results) >= structured.Limit() {
			break
		}
	}
	return dal.NewRecordsReader(results), nil
}

func memoryFieldValue(value reflect.Value, path string) (reflect.Value, bool) {
	for _, part := range strings.Split(path, ".") {
		if value.Kind() == reflect.Pointer {
			if value.IsNil() {
				return reflect.Value{}, false
			}
			value = value.Elem()
		}
		if value.Kind() != reflect.Struct {
			return reflect.Value{}, false
		}
		var found reflect.Value
		typeOfValue := value.Type()
		for i := 0; i < value.NumField(); i++ {
			if strings.EqualFold(typeOfValue.Field(i).Name, part) {
				found = value.Field(i)
				break
			}
		}
		if !found.IsValid() {
			return reflect.Value{}, false
		}
		value = found
	}
	return value, true
}
func readMemory(rows map[string][]byte, row record.Record) error {
	bytes, exists := rows[row.Key().String()]
	if !exists {
		return record.ErrRecordNotFound
	}
	row.SetError(nil)
	return json.Unmarshal(bytes, row.Data())
}
func (t memoryTx) Get(_ context.Context, row record.Record) error { return readMemory(t.rows, row) }
func (t memoryTx) Set(_ context.Context, row record.Record) error {
	row.SetError(nil)
	bytes, err := json.Marshal(row.Data())
	if err == nil {
		t.rows[row.Key().String()] = bytes
	}
	return err
}
func (t memoryTx) Insert(ctx context.Context, row record.Record, _ ...dal.InsertOption) error {
	if _, exists := t.rows[row.Key().String()]; exists {
		return record.ErrRecordExists
	}
	return t.Set(ctx, row)
}
func (t memoryTx) Delete(_ context.Context, key *record.Key) error {
	delete(t.rows, key.String())
	return nil
}

func memoryAdapters(t *testing.T) (*Registry, *Registry, *Operations, *Operations) {
	t.Helper()
	db := newMemoryDB()
	r1, err := NewRegistry(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := NewRegistry(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	revoker := RevokeFunc(func(context.Context, logs.Grant) (bool, error) { return true, nil })
	o1, err := NewOperations(db, revoker, nil)
	if err != nil {
		t.Fatal(err)
	}
	o2, err := NewOperations(db, revoker, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	openActivationForTest(t, ctx, r1, "alice")
	openActivationForTest(t, ctx, r1, "bob")
	return r1, r2, o1, o2
}

func TestMemoryAdapterLifecycleAndFences(t *testing.T) {
	r1, r2, o1, o2 := memoryAdapters(t)
	ctx := context.Background()
	now := time.Now()
	p := logs.Pending{StateHash: serviceHash("memory-state"), UID: "alice", FinishKeyHash: serviceHash("memory-finish"), Verifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Minute)}
	if err := r1.SavePending(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.ConsumePending(ctx, p.StateHash, now); err != nil {
		t.Fatal(err)
	}
	if _, err := r1.ConsumePending(ctx, p.StateHash, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("replay: %v", err)
	}
	g := logs.Grant{ID: "memory-grant", UID: "alice", OAuthProject: "isolated-oauth", Subject: "subject", Generation: "generation", State: logs.Active, Ciphertext: []byte("sealed"), CreatedAt: now}
	c := logs.Completion{ReceiptHash: serviceHash("memory-receipt"), FinishKeyHash: p.FinishKeyHash, Grant: g, ExpiresAt: now.Add(time.Minute), ActivationEpoch: 2}
	if err := r1.SaveCompletion(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.ActivateCompletion(ctx, "bob", c.ReceiptHash, c.FinishKeyHash, g.OAuthProject, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("foreign completion: %v", err)
	}
	if _, err := r2.ActivateCompletion(ctx, g.UID, c.ReceiptHash, c.FinishKeyHash, g.OAuthProject, now); err != nil {
		t.Fatal(err)
	}
	if _, err := r1.ActivateCompletion(ctx, g.UID, c.ReceiptHash, c.FinishKeyHash, g.OAuthProject, now); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("receipt replay: %v", err)
	}
	if got, err := r1.GetGrant(ctx, g.UID, g.ID); err != nil || got.Generation != g.Generation {
		t.Fatalf("grant: %+v %v", got, err)
	}
	foreign := g
	foreign.ID, foreign.UID = "foreign-grant", "bob"
	conflict := logs.Completion{ReceiptHash: serviceHash("foreign-receipt"), FinishKeyHash: serviceHash("foreign-finish"), Grant: foreign, ExpiresAt: now.Add(time.Minute), ActivationEpoch: 2}
	if err := r1.SaveCompletion(ctx, conflict); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.ActivateCompletion(ctx, foreign.UID, conflict.ReceiptHash, conflict.FinishKeyHash, foreign.OAuthProject, now); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("global subject reservation: %v", err)
	}
	conn := logs.Connection{ID: "memory-view", UID: g.UID, GrantID: g.ID, Generation: g.Generation, Project: "my-project", View: "projects/my-project/locations/global/buckets/_Default/views/app", Active: true}
	if err := r1.CreateConnection(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if err := r2.CreateConnection(ctx, conn); !errors.Is(err, logs.ErrConflict) {
		t.Fatalf("duplicate view: %v", err)
	}
	if got, err := r2.GetConnection(ctx, g.UID, conn.ID); err != nil || got.View != conn.View {
		t.Fatalf("view: %+v %v", got, err)
	}
	if listing, err := r1.List(ctx, g.UID); err != nil || len(listing.Grants) != 1 || len(listing.Connections) != 1 {
		t.Fatalf("active index: %+v %v", listing, err)
	}
	lease, release, err := o1.Acquire(ctx, g, &conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := r2.RemoveConnection(ctx, "bob", conn.ID); !errors.Is(err, logs.ErrNotFound) {
		t.Fatalf("foreign remove: %v", err)
	}
	if _, err := r2.BeginDisconnect(ctx, g.UID, g.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o2.Acquire(ctx, g, &conn); !errors.Is(err, logs.ErrExpired) {
		t.Fatalf("new lease after fence: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	revoking, err := r1.GetGrant(ctx, g.UID, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o2.Cleanup(short, revoking); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("live lease: %v", err)
	}
	select {
	case <-lease.Done():
	case <-time.After(time.Second):
		t.Fatal("distributed cancellation")
	}
	release()
	confirmed, err := o2.Cleanup(ctx, revoking)
	if err != nil || !confirmed {
		t.Fatalf("cleanup: %v %v", confirmed, err)
	}
	if err := r1.FinishCleanup(ctx, g.ID, g.Generation, confirmed); err != nil {
		t.Fatal(err)
	}
	if listing, err := r2.List(ctx, g.UID); err != nil || len(listing.Grants) != 0 || len(listing.Connections) != 0 {
		t.Fatalf("retired index: %+v %v", listing, err)
	}
}

func TestMemoryRecoveryKeepsOrphanFencedUntilVerified(t *testing.T) {
	r, _, o, _ := memoryAdapters(t)
	ctx := context.Background()
	g := logs.Grant{ID: "memory-orphan", UID: "alice", OAuthProject: "isolated-oauth", Subject: "orphan-subject", Generation: "orphan-generation", State: logs.Active, Ciphertext: []byte("sealed"), CreatedAt: time.Now()}
	if err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return put(ctx, tx, grantCollection, grantID(g.ID), fromGrant(g))
	}); err != nil {
		t.Fatal(err)
	}
	_, release, err := o.Acquire(ctx, g, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		g.State = logs.Revoking
		return put(ctx, tx, grantCollection, grantID(g.ID), fromGrant(g))
	}); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	if _, err := o.Cleanup(short, g); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("orphan lease was ignored: %v", err)
	}
	verified, err := NewRecoveryOperations(r.db, o.revoker, nil, QuiescenceVerifierFunc(func(_ context.Context, got logs.Grant, evidence []byte) error {
		if got.ID != g.ID || string(evidence) != "stopped" {
			return logs.ErrUnauthorized
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := verified.ReconcileQuiesced(ctx, g, []byte("stopped")); err != nil {
		t.Fatal(err)
	}
	if confirmed, err := o.Cleanup(ctx, g); err != nil || !confirmed {
		t.Fatalf("post-recovery cleanup: %v %v", confirmed, err)
	}
	release()
}
