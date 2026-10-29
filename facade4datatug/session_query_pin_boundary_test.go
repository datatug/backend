package facade4datatug

import (
	"context"
	"math"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

type sessionAcceptedQueryReadTx struct {
	dal.ReadTransaction
	mode string
	t    *testing.T
}

func (tx sessionAcceptedQueryReadTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.ReadTransaction.Get(ctx, r); err != nil {
		return err
	}
	if q, ok := r.Data().(*m.SharedProjectQuery); ok {
		if tx.mode == "foreign query" {
			q.SpaceID = "foreign"
		} else {
			q.Query.Parameters = datatug.Parameters{{ID: "native_number", Type: "number", DefaultValue: math.NaN()}}
			q.Revision = ""
			if e := q.Validate(); e != nil {
				tx.t.Fatal("native NaN fixture must reach encoding boundary after existing schema checks", e)
			}
		}
	}
	return nil
}
func TestSessionAcceptedQueryBoundaryRejectsNativeEncodingAndIdentityCorruption(t *testing.T) {
	f := newHostedSessionFixture(t)
	_, q, _, _, _ := sessionPinFixtureQuery(t, f)
	id := q.FolderPath + "/" + q.QueryID
	for _, mode := range []string{"invalid query selector", "foreign query", "native NaN"} {
		t.Run(mode, func(t *testing.T) {
			if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				selected := id
				if mode == "invalid query selector" {
					selected = "../outside"
				} else {
					tx = sessionAcceptedQueryReadTx{tx, mode, t}
				}
				if pin, e := f.detective.captureSessionAcceptedQuery(ctx, tx, f.scope, "demo", selected, sharedProjectQueryAccess{Demo: true}); e == nil || pin.QueryID != "" {
					t.Fatal("unverified native query pin returned", pin, e)
				}
				return nil
			}); e != nil {
				t.Fatal(e)
			}
		})
	}
	for _, action := range []detective.ActionRequest{{Type: "future", Project: "project"}, {Type: "run-check", Project: "project", CheckID: "check", Environment: "demo"}} {
		if binding, e := bindSessionPinOperation("", "actor", action); e == nil || binding.PayloadDigest != "" {
			t.Fatal("invalid native operation binding returned", binding, e)
		}
	}
}

type sessionPinCancelDB struct {
	dal.DB
	cancel context.CancelFunc
}
type sessionPinCancelTx struct {
	dal.ReadTransaction
	cancel context.CancelFunc
	reads  map[string]int
}

func (db sessionPinCancelDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, sessionPinCancelTx{tx, db.cancel, map[string]int{}})
	}, options...)
}
func (tx sessionPinCancelTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.ReadTransaction.Get(ctx, r); err != nil {
		return err
	}
	if r.Key().Collection() == m.SharedProjectQueriesCollection {
		key := r.Key().String()
		tx.reads[key]++
		if tx.reads[key] > 1 {
			tx.cancel()
		}
	}
	return nil
}
func TestSessionPinFinalCanonicalAndOperationBindingFailuresReturnZero(t *testing.T) {
	for _, mode := range []string{"cancel after capture", "invalid context identity"} {
		t.Run(mode, func(t *testing.T) {
			f := newHostedSessionFixture(t)
			repo, err := SessionNativeRepository(f.bridge.options.Mounted, f.scope)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, f.request.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			if mode == "cancel after capture" {
				f.detective.project.db = sessionPinCancelDB{f.db, cancel}
			} else {
				f.request.ExpectedContextSetID = "../outside"
				snapshot.ContextSet.ID = f.request.ExpectedContextSetID
			}
			pin, linked, _, err := f.detective.captureSessionPin(ctx, "actor", f.scope, f.request, snapshot, repo.NativeNamespace())
			if err == nil || pin.Reference.SessionID != "" || linked != nil {
				t.Fatal("failed canonical/binding capture returned private pin", pin, err)
			}
		})
	}
	if binding, err := bindSessionPinOperation("project", "actor", detective.ActionRequest{ExpectedDefinitionDigest: "digest-without-reference"}); err == nil || binding.PayloadDigest != "" {
		t.Fatal("invalid reference/digest binding admitted", binding, err)
	}
}
