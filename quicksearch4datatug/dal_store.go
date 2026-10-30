package quicksearch4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
)

// DALStore reuses the host's server-owned database and transaction lifecycle.
type DALStore struct{ DB dal.DB }
type stateEnvelope struct {
	State []byte `json:"state" firestore:"state"`
}

// StateKey is where a scope's state lives: ext/datatug/projectQuickSearch/{key},
// the same document FirestoreStore reads and writes.
func StateKey(key string) *record.Key {
	return record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "datatug"), stateCollection, key)
}

func stateRecord(key string) (record.Record, *stateEnvelope) {
	data := new(stateEnvelope)
	return record.NewRecordWithData(StateKey(key), data), data
}
func (s DALStore) Read(ctx context.Context, key string) (State, error) {
	if s.DB == nil {
		return State{}, ErrUnavailable
	}
	rec, data := stateRecord(key)
	if e := s.DB.Get(ctx, rec); e != nil {
		if record.IsNotFound(e) {
			return State{}, nil
		}
		return State{}, ErrUnavailable
	}
	return decodeState(map[string]any{"state": data.State})
}
func (s DALStore) Update(ctx context.Context, key string, fn func(*State) error) error {
	if s.DB == nil {
		return ErrUnavailable
	}
	return s.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		rec, data := stateRecord(key)
		var st State
		e := tx.Get(ctx, rec)
		exists := e == nil
		if e != nil && !record.IsNotFound(e) {
			return ErrUnavailable
		}
		if exists {
			st, e = decodeState(map[string]any{"state": data.State})
			if e != nil {
				return e
			}
		}
		if e = fn(&st); e != nil {
			return e
		}
		data.State, e = json.Marshal(st)
		if e != nil {
			return ErrUnavailable
		}
		if exists {
			return tx.Set(ctx, rec)
		}
		return tx.Insert(ctx, rec)
	})
}

// UpdateMany reads every record before writing, preserving Firestore transaction ordering.
func (s DALStore) UpdateMany(ctx context.Context, keys []string, fn func(map[string]*State) error) error {
	if s.DB == nil {
		return ErrUnavailable
	}
	return s.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		states := map[string]*State{}
		records := map[string]record.Record{}
		envelopes := map[string]*stateEnvelope{}
		exists := map[string]bool{}
		for _, key := range keys {
			rec, data := stateRecord(key)
			records[key] = rec
			envelopes[key] = data
			st := State{}
			e := tx.Get(ctx, rec)
			exists[key] = e == nil
			if e != nil && !record.IsNotFound(e) {
				return ErrUnavailable
			}
			if e == nil {
				st, e = decodeState(map[string]any{"state": data.State})
				if e != nil {
					return e
				}
			}
			states[key] = &st
		}
		if e := fn(states); e != nil {
			return e
		}
		for _, key := range keys {
			body, e := json.Marshal(states[key])
			if e != nil {
				return ErrUnavailable
			}
			envelopes[key].State = body
			if exists[key] {
				e = tx.Set(ctx, records[key])
			} else {
				e = tx.Insert(ctx, records[key])
			}
			if e != nil {
				return e
			}
		}
		return nil
	})
}
