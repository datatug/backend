package facade4datatug

import (
	"context"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
)

type visibilityPrototypeTransaction struct {
	dal.ReadTransaction
	t      *testing.T
	parent *record.Key
	reader *lifecycleScriptedRecordsReader
	called bool
}

func (tx *visibilityPrototypeTransaction) ExecuteQueryToRecordsReader(_ context.Context, query dal.Query) (dal.RecordsReader, error) {
	tx.called = true
	structured, ok := query.(dal.StructuredQuery)
	if !ok {
		tx.t.Fatalf("visibility query type=%T", query)
	}
	prototype := structured.IntoRecord()
	if prototype.Key().IDKind != reflect.String || prototype.Key().ID != nil || prototype.Key().Parent() != tx.parent || prototype.Key().Collection() != "queries" {
		tx.t.Fatalf("Firestore needs an incomplete string-key prototype at the exact authorized parent: %+v", prototype.Key())
	}
	if _, ok := prototype.Data().(*map[string]any); !ok {
		tx.t.Fatalf("unexpected visibility row decoder %T", prototype.Data())
	}
	return tx.reader, nil
}

func TestVisibilityQueryDeclaresNativeStringIdentityAndScopedParent(t *testing.T) {
	parent := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "space"), "projects", "project")
	tx := &visibilityPrototypeTransaction{t: t, parent: parent, reader: &lifecycleScriptedRecordsReader{}}
	err := readVisibilityRows(context.Background(), tx, parent, "queries", func(hostedLifecycleRow) error { t.Fatal("empty collection visited a row"); return nil })
	if err != nil || !tx.called || !tx.reader.closed {
		t.Fatalf("native visibility scan not completed/closed: called=%v closed=%v err=%v", tx.called, tx.reader.closed, err)
	}
}
