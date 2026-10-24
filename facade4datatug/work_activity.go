package facade4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"io"
	"reflect"
)

type workActivityCursor struct{ Binding, Key string }

// Activity paginates immutable history in newest-first order. New writes do not
// shift earlier pages; the cursor is bound to the actor and exact project/item.
func (s *WorkService) Activity(ctx context.Context, actor, space, project, id, cursor string) (m.WorkActivityPage, error) {
	out := m.WorkActivityPage{Items: []m.WorkActivity{}}
	if s == nil || detectiveScope(actor, space, project) != nil || !detectiveID(id) {
		return out, ErrDetectiveInvalid
	}
	binding := workHash([]string{actor, space, project, id})
	var position workActivityCursor
	if cursor != "" {
		b, e := base64.RawURLEncoding.DecodeString(cursor)
		if e != nil || json.Unmarshal(b, &position) != nil || position.Binding != binding || !detectiveID(position.Key) {
			return out, ErrDetectiveInvalid
		}
	}
	e := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, e := s.access(ctx, tx, actor, space, project); e != nil {
			return e
		}
		if _, e := readWork(ctx, tx, space, project, id); e != nil {
			return e
		}
		builder := dal.From(dal.NewCollectionRef(m.WorkActivityCollection, "", workActivityParent(space, project, id))).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(101)
		if position.Key != "" {
			builder.StartAfter(dal.Cursor(position.Key))
		}
		reader, e := tx.ExecuteQueryToRecordsReader(ctx, builder.SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey(m.WorkActivityCollection, reflect.String, new(m.DetectiveDocument))
		}))
		if e != nil {
			return e
		}
		defer func() { _ = reader.Close() }()
		last := ""
		for {
			r, e := reader.Next()
			if errors.Is(e, dal.ErrNoMoreRecords) || errors.Is(e, io.EOF) {
				return nil
			}
			if e != nil {
				return e
			}
			d, ok := r.Data().(*m.DetectiveDocument)
			key, valid := r.Key().ID.(string)
			if !ok || !valid || d.Validate(space, project, m.WorkActivityCollection, key) != nil {
				return ErrDetectiveUnavailable
			}
			if len(out.Items) == 100 {
				b, _ := json.Marshal(workActivityCursor{binding, last})
				out.NextCursor = base64.RawURLEncoding.EncodeToString(b)
				return nil
			}
			var event m.WorkActivity
			if json.Unmarshal(d.Payload, &event) != nil || event.ItemID != id {
				return ErrDetectiveUnavailable
			}
			out.Items = append(out.Items, event)
			last = key
		}
	})
	return out, e
}
