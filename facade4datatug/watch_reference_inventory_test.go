package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
)

var errUsageReader = errors.New("injected usage reader failure")

type usageReaderFaultTx struct {
	dal.ReadTransaction
	mode   string
	cancel context.CancelFunc
}

func (tx usageReaderFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if tx.mode == "query" && q.(dal.StructuredQuery).From().Base().(dal.CollectionRef).Name() == watchSourceBindings {
		return nil, errUsageReader
	}
	reader, err := tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return nil, err
	}
	return &usageReaderFault{RecordsReader: reader, mode: tx.mode, cancel: tx.cancel}, nil
}

type usageReaderFault struct {
	dal.RecordsReader
	mode   string
	cancel context.CancelFunc
}

func (r *usageReaderFault) Next() (record.Record, error) {
	if r.mode == "next" {
		return nil, errUsageReader
	}
	row, err := r.RecordsReader.Next()
	if r.mode == "cancel during read" && row != nil {
		r.cancel()
	}
	if r.mode == "foreign path" && row != nil {
		row = record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey("foreign-space", "foreign-project", row.Key().Collection(), row.Key().ID.(string)), row.Data())
	}
	return row, err
}
func (r *usageReaderFault) Close() error {
	if err := r.RecordsReader.Close(); err != nil {
		return err
	}
	if r.mode == "close" {
		return errUsageReader
	}
	return nil
}

func TestWatchRetainedManifestInventoryRejectsPartialBoundsAndReaderFailures(t *testing.T) {
	for _, mode := range []string{"document budget", "byte budget", "query", "next", "close", "cancel before read", "cancel during read", "foreign path"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			store := watchManifestTestStore(t, f)
			if _, err := store.PutDefinition(context.Background(), watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "inventory-setup", 0); err != nil {
				t.Fatal(err)
			}
			err := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				budget := projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}
				switch mode {
				case "document budget":
					budget.Documents = 1
				case "byte budget":
					budget.Bytes = 1
				case "cancel before read":
					cancel()
				}
				inventory, err := readRetainedWatchManifests(ctx, usageReaderFaultTx{tx, mode, cancel}, f.scope, &budget)
				if err == nil {
					t.Fatalf("source inventory accepted %s", mode)
				}
				if inventory.Manifests != nil || inventory.Bindings != nil {
					t.Fatalf("partial private inventory returned on %s", mode)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
