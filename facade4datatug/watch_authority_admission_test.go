package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-cli/pkg/watch"
)

type watchAuthorityQueryTx struct {
	dal.ReadTransaction
	reader dal.RecordsReader
	err    error
}

func (tx watchAuthorityQueryTx) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return tx.reader, tx.err
}
func TestWatchAuthorityAdmissionCountsEveryReadSurface(t *testing.T) {
	ctx := context.Background()
	raw := &watchCountingReadTx{}
	bounded := watchBoundReads(ctx, raw, 2, false)
	if watchBoundReads(ctx, bounded, 1, true) != bounded {
		t.Fatal("nested wrapper reset budget")
	}
	rows := []record.Record{record.NewRecordWithData(record.NewKeyWithID("x", "a"), map[string]any{})}
	if e := bounded.GetMulti(ctx, rows); e != nil {
		t.Fatal(e)
	}
	if yes, e := bounded.Exists(ctx, rows[0].Key()); e != nil || !yes {
		t.Fatal(yes, e)
	}
	tx := bounded.(*watchAdmissionTx)
	requireWatchAuthorityError(t, tx.charge(-1), watch.ErrCapacity)
	if _, e := bounded.ExecuteQueryToRecordsReader(ctx, nil); !errors.Is(e, watch.ErrCapacity) {
		t.Fatal(e)
	}
	if _, e := bounded.ExecuteQueryToRecordsetReader(ctx, nil); !errors.Is(e, dal.ErrNotSupported) {
		t.Fatal(e)
	}
	source := watchBoundReads(ctx, raw, 0, true)
	requireWatchAuthorityError(t, source.GetMulti(ctx, rows), errWatchSourceBudget)
	for _, mode := range []string{"query-error", "row-budget", "success"} {
		t.Run(mode, func(t *testing.T) {
			query := watchAuthorityQueryTx{reader: dal.NewRecordsReader(rows)}
			if mode == "query-error" {
				query.err = errWatchAuthority
			}
			max := 2
			if mode == "row-budget" {
				max = 1
			}
			r, e := watchBoundReads(newWatchAdmissionContext(ctx), query, max, false).ExecuteQueryToRecordsReader(ctx, nil)
			if mode == "query-error" {
				requireWatchAuthorityError(t, e, errWatchAuthority)
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			row, e := r.Next()
			if mode == "row-budget" {
				requireWatchAuthorityError(t, e, watch.ErrCapacity)
			} else if e != nil || row.Key().ID != "a" {
				t.Fatal(row, e)
			}
			if e = r.Close(); e != nil {
				t.Fatal(e)
			}
		})
	}
}
