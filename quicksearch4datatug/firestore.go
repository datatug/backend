package quicksearch4datatug

import (
	"cloud.google.com/go/firestore"
	"context"
	"encoding/json"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

// FirestoreStore keeps lifecycle authority server-side; it stores no indexed metadata.
type FirestoreStore struct{ Client *firestore.Client }

const stateCollection = "projectQuickSearch"

func (s FirestoreStore) Read(ctx context.Context, key string) (State, error) {
	if s.Client == nil {
		return State{}, ErrUnavailable
	}
	doc, e := s.Client.Doc("ext/datatug").Collection(stateCollection).Doc(key).Get(ctx)
	if grpcstatus.Code(e) == codes.NotFound {
		return State{}, nil
	}
	if e != nil {
		return State{}, ErrUnavailable
	}
	return decodeState(doc.Data())
}
func decodeState(data map[string]any) (State, error) {
	b, ok := data["state"].([]byte)
	if !ok {
		return State{}, ErrUnavailable
	}
	var st State
	if json.Unmarshal(b, &st) != nil {
		return State{}, ErrUnavailable
	}
	return st, nil
}
func (s FirestoreStore) Update(ctx context.Context, key string, fn func(*State) error) error {
	if s.Client == nil {
		return ErrUnavailable
	}
	ref := s.Client.Doc("ext/datatug").Collection(stateCollection).Doc(key)
	return s.Client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		doc, e := tx.Get(ref)
		var st State
		if e == nil {
			st, e = decodeState(doc.Data())
		} else if grpcstatus.Code(e) == codes.NotFound {
			e = nil
		}
		if e != nil {
			return ErrUnavailable
		}
		if e = fn(&st); e != nil {
			return e
		}
		b, e := json.Marshal(st)
		if e != nil {
			return ErrUnavailable
		}
		return tx.Set(ref, map[string]any{"state": b})
	})
}

func (s FirestoreStore) UpdateMany(ctx context.Context, keys []string, fn func(map[string]*State) error) error {
	if s.Client == nil {
		return ErrUnavailable
	}
	return s.Client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		states := map[string]*State{}
		for _, key := range keys {
			doc, e := tx.Get(s.Client.Doc("ext/datatug").Collection(stateCollection).Doc(key))
			st := State{}
			if e == nil {
				st, e = decodeState(doc.Data())
			} else if grpcstatus.Code(e) == codes.NotFound {
				e = nil
			}
			if e != nil {
				return ErrUnavailable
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
			// The identical reference was validated by Get; opaque bytes always encode.
			_ = tx.Set(s.Client.Doc("ext/datatug").Collection(stateCollection).Doc(key), map[string]any{"state": body})
		}
		return nil
	})
}
