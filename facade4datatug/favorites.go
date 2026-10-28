package facade4datatug

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

const MaxProjectFavorites = 500

var ErrFavoriteLimit = errors.New("project favorites limit reached")

func (f Facade) ReadFavorites(ctx context.Context, actor string, project m.FavoriteProject) ([]m.Favorite, error) {
	if actor == "" {
		return nil, errors.New("favorites require an authenticated user")
	}
	if err := project.Validate(); err != nil {
		return nil, err
	}
	r, data := m.NewFavoritesRecord(actor, project)
	if err := f.db.Get(ctx, r); err != nil && !record.IsNotFound(err) {
		return nil, err
	}
	return favoriteItems(data), nil
}
func favoriteItems(data *m.Favorites) []m.Favorite {
	items := make([]m.Favorite, 0, len(data.Items))
	for _, item := range data.Items {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Type != items[j].Type {
			return items[i].Type < items[j].Type
		}
		return items[i].ID < items[j].ID
	})
	return items
}

// SetFavorite is idempotent and derives the only writable user path from the
// verified actor. It stores no target content and confers no target permission.
func (f Facade) SetFavorite(ctx context.Context, actor string, project m.FavoriteProject, item m.Favorite, selected bool) ([]m.Favorite, error) {
	if actor == "" {
		return nil, errors.New("favorites require an authenticated user")
	}
	if err := project.Validate(); err != nil {
		return nil, err
	}
	if err := item.Validate(); err != nil {
		return nil, err
	}
	var result []m.Favorite
	err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, data := m.NewFavoritesRecord(actor, project)
		err := tx.Get(ctx, r)
		missing := record.IsNotFound(err)
		if err != nil && !missing {
			return err
		}
		if data.Items == nil {
			data.Items = map[string]m.Favorite{}
		}
		key := item.Key()
		if selected {
			if _, exists := data.Items[key]; !exists {
				if len(data.Items) >= MaxProjectFavorites {
					return ErrFavoriteLimit
				}
				item.CreatedAt = time.Now().UTC()
				data.Items[key] = item
			}
		} else {
			delete(data.Items, key)
		}
		result = favoriteItems(data)
		if missing && !selected {
			return nil
		}
		return tx.Set(ctx, r)
	})
	return result, err
}
