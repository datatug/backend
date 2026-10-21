package quicksearch4datatug

import (
	pb "cloud.google.com/go/firestore/apiv1/firestorepb"
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"testing"
	"time"
)

func exerciseAtomicLifecycleStore(t *testing.T, store Store, tx TransactionalStore) {
	t.Helper()
	ctx := context.Background()
	keys := []string{"catalogue", "scope"}
	if e := tx.UpdateMany(ctx, keys, func(states map[string]*State) error {
		states["catalogue"].CleanupEpoch = 1
		states["scope"].ConsentVersion = ConsentVersion
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if e := tx.UpdateMany(ctx, keys, func(states map[string]*State) error {
		if states["catalogue"].CleanupEpoch != 1 || states["scope"].ConsentVersion != ConsentVersion {
			t.Fatal("atomic pair not persisted")
		}
		states["catalogue"].CleanupEpoch = 2
		states["scope"].ConsentVersion = ""
		return ErrConflict
	}); e != ErrConflict {
		t.Fatal(e)
	}
	for _, key := range keys {
		st, e := store.Read(ctx, key)
		if e != nil || key == "catalogue" && st.CleanupEpoch != 1 || key == "scope" && st.ConsentVersion != ConsentVersion {
			t.Fatal("failed CAS partially committed", key, st, e)
		}
	}
	if e := tx.UpdateMany(ctx, keys, func(states map[string]*State) error {
		states["catalogue"].CleanupEpoch++
		states["scope"].ConsentVersion = ""
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if e := tx.UpdateMany(ctx, keys, func(states map[string]*State) error {
		states["scope"].ConsentAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		return nil
	}); e != ErrUnavailable {
		t.Fatal(e)
	}
}
func TestQuickSearchAtomicDALStatePairsAndFailures(t *testing.T) {
	ctx := context.Background()
	noop := func(map[string]*State) error { return nil }
	if e := (DALStore{}).UpdateMany(ctx, []string{"key"}, noop); e != ErrUnavailable {
		t.Fatal(e)
	}
	db := sneatcoretesting.NewMemoryDB()
	store := DALStore{DB: db}
	exerciseAtomicLifecycleStore(t, store, store)
	denied := DALStore{DB: deniedStateDB{db}}
	if e := denied.UpdateMany(ctx, []string{"key"}, noop); e != ErrUnavailable {
		t.Fatal(e)
	}
	rec, data := stateRecord("corrupt")
	data.State = []byte("broken")
	if e := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Insert(ctx, rec) }); e != nil {
		t.Fatal(e)
	}
	if e := store.UpdateMany(ctx, []string{"corrupt"}, noop); e != ErrUnavailable {
		t.Fatal(e)
	}
	failed := DALStore{DB: failPairWriteDB{db}}
	if e := failed.UpdateMany(ctx, []string{"catalogue"}, noop); e == nil {
		t.Fatal("write error lost")
	}
}

type failPairWriteDB struct{ dal.DB }

func (db failPairWriteDB) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return fn(ctx, failPairWriteTx{tx}) }, options...)
}

type failPairWriteTx struct{ dal.ReadwriteTransaction }

func (failPairWriteTx) Set(context.Context, record.Record) error {
	return errors.New("write unavailable")
}
func TestQuickSearchAtomicNativeFirestorePairsAndFailures(t *testing.T) {
	ctx := context.Background()
	noop := func(map[string]*State) error { return nil }
	if e := (FirestoreStore{}).UpdateMany(ctx, []string{"key"}, noop); e != ErrUnavailable {
		t.Fatal(e)
	}
	store, server := firestoreFixture(t)
	exerciseAtomicLifecycleStore(t, store, store)
	server.mu.Lock()
	for _, doc := range server.docs {
		doc.Fields["state"] = &pb.Value{ValueType: &pb.Value_BytesValue{BytesValue: []byte("broken")}}
	}
	server.mu.Unlock()
	if e := store.UpdateMany(ctx, []string{"catalogue"}, noop); e != ErrUnavailable {
		t.Fatal(e)
	}
	server.mu.Lock()
	server.readErr = grpcstatus.Error(codes.PermissionDenied, "denied")
	server.mu.Unlock()
	if e := store.UpdateMany(ctx, []string{"catalogue"}, noop); e != ErrUnavailable {
		t.Fatal(e)
	}
}
