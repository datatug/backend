package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"io"
	"reflect"
	"time"
)

// reserveItems is serialized by the capacity document and committed with items.
// Existing records are counted once when adopting an existing deployment.
func (u *workUnit) reserveItems(ctx context.Context, count int) error {
	r, d, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, m.WorkControlCollection, "capacity")
	if e != nil {
		return e
	}
	state := struct {
		Count int `json:"count"`
	}{}
	if r.Exists() {
		if json.Unmarshal(d.Payload, &state) != nil {
			return ErrDetectiveUnavailable
		}
	} else {
		if e = listDetectiveDocuments(ctx, u.tx, u.space, u.project, m.WorkItemsCollection, "", 5001, func([]byte) error { state.Count++; return nil }); e != nil {
			return e
		}
	}
	if count < 0 || state.Count+count > 5000 {
		return ErrDetectiveCapacity
	}
	state.Count += count
	return u.put(ctx, m.WorkControlCollection, "capacity", d.Revision+1, state)
}

func workActivityParent(space, project, item string) *record.Key {
	return m.NewDetectiveDocumentKey(space, project, m.WorkItemsCollection, item)
}

func listWorkRelated(ctx context.Context, tx dal.ReadTransaction, space, project, collection, item string, limit int, decode func([]byte) error) error {
	parent := m.NewDetectiveDocumentKey(space, project, collection, "anchor").Parent()
	if collection == m.WorkActivityCollection {
		parent = workActivityParent(space, project, item)
	}
	builder := dal.From(dal.NewCollectionRef(collection, "", parent)).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(limit)
	if collection != m.WorkActivityCollection {
		builder.WhereArrayContains("workSubjects", item)
	}
	query := builder.SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(collection, reflect.String, new(m.DetectiveDocument))
	})
	reader, e := tx.ExecuteQueryToRecordsReader(ctx, query)
	if e != nil {
		return e
	}
	defer func() { _ = reader.Close() }()
	for {
		r, e := reader.Next()
		if errors.Is(e, dal.ErrNoMoreRecords) || errors.Is(e, io.EOF) {
			return nil
		}
		if e != nil {
			return e
		}
		d, ok := r.Data().(*m.DetectiveDocument)
		id, valid := r.Key().ID.(string)
		if !ok || !valid || d.Validate(space, project, collection, id) != nil {
			return ErrDetectiveUnavailable
		}
		if e = decode(d.Payload); e != nil {
			return e
		}
	}
}

func (u *workUnit) putActivity(ctx context.Context, event m.WorkActivity) error {
	id := fmt.Sprintf("%020d", int64(9223372036854775807)-event.Version)
	d := new(m.DetectiveDocument)
	r := record.NewRecordWithData(record.NewKeyWithParentAndID(workActivityParent(u.space, u.project, event.ItemID), m.WorkActivityCollection, id), d)
	if e := u.tx.Get(ctx, r); e != nil && !record.IsNotFound(e) {
		return e
	}
	if r.Exists() {
		return ErrDetectiveConflict
	}
	if e := prepareDetectiveDocument(d, u.space, u.project, m.WorkActivityCollection, id, 1, event, u.at, time.Time{}); e != nil {
		return e
	}
	u.writes = append(u.writes, workWrite{r})
	return nil
}

// These limits bound each detail response; a full project cannot become unreadable
// after a successful write. The graph control document fences competing writers.
func (u *workUnit) reserveRelated(ctx context.Context, collection string, ids ...string) error {
	limit := 200
	if collection == "workProposals" {
		limit = 100
	}
	for _, id := range ids {
		n := 0
		if e := listWorkRelated(ctx, u.tx, u.space, u.project, collection, id, limit, func([]byte) error { n++; return nil }); e != nil {
			return e
		}
		if n >= limit {
			return ErrDetectiveCapacity
		}
	}
	return u.bumpGraph(ctx)
}
func (u *workUnit) bumpGraph(ctx context.Context) error {
	r, d, e := readDetectiveDocument(ctx, u.tx, u.space, u.project, m.WorkControlCollection, "graph")
	if e != nil {
		return e
	}
	v := int64(1)
	if r.Exists() {
		v = d.Revision + 1
	}
	return u.put(ctx, m.WorkControlCollection, "graph", v, struct {
		Generation int64 `json:"generation"`
	}{v})
}
