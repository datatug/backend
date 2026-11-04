package facade4datatug

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

const MaxProjectFavorites = 500

var ErrFavoriteLimit = errors.New("project favorites limit reached")
var ErrFavoriteTargetUnavailable = errors.New("favorite target access could not be verified")

// Admission proves current read access and exact target existence. All reads
// occur before any write; the returned write-only closure participates in the
// same transaction. GitHub providers cannot certify project lifecycle coverage
// until they also fence external repository writers.
type FavoriteTargetAdmission func(context.Context, dal.ReadwriteTransaction, string, m.FavoriteProject, m.Favorite) (func() error, error)

func (f Facade) WithFavoriteTargetAdmission(admit FavoriteTargetAdmission) Facade {
	f.favoriteTargets = admit
	return f
}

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
	if data.Project != project || data.ValidateReferenceIndex() != nil {
		return nil, ErrFavoriteTargetUnavailable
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
// verified actor. Adding requires target authority; removal of an existing
// private reference remains possible after that authority is lost.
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
		if data.Project != project || data.ValidateReferenceIndex() != nil {
			return ErrFavoriteTargetUnavailable
		}
		if data.Items == nil {
			data.Items = map[string]m.Favorite{}
		}
		key := item.Key()
		_, exists := data.Items[key]
		if exists == selected {
			result = favoriteItems(data)
			return nil // no new reference, index write or generation on replay
		}
		var commit func() error
		if selected {
			if len(data.Items) >= MaxProjectFavorites {
				return ErrFavoriteLimit
			}
			if f.favoriteTargets == nil {
				return ErrFavoriteTargetUnavailable
			}
			commit, err = f.favoriteTargets(ctx, tx, actor, project, item)
			if err != nil || commit == nil {
				if err != nil {
					return err
				}
				return ErrFavoriteTargetUnavailable
			}
			item.CreatedAt = dal.NormalizeTime(time.Now().UTC())
			data.Items[key] = item
		} else {
			// The exact existing owner-only document proves the removed reference.
			// This decreases dependencies and needs no target read permission.
			if project.StoreID == m.FirestoreStoreID {
				scope, scopeErr := favoriteHostedScope(actor, project)
				if scopeErr != nil {
					return scopeErr
				}
				commit, err = prepareReferencePreservingProjectWrite(ctx, tx, scope, time.Now().UTC())
				if err != nil {
					return err
				}
			}
			delete(data.Items, key)
		}
		data.RefreshReferenceIndex()
		result = favoriteItems(data)
		if err = tx.Set(ctx, r); err != nil {
			return err
		}
		if commit != nil {
			return commit()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, err
}

func favoriteHostedScope(actor string, project m.FavoriteProject) (datatug.ProjectLifecycleScope, error) {
	scope := datatug.ProjectLifecycleScope{ActorID: actor, Storage: project.StoreID, SpaceID: project.SpaceID, Project: project.ProjectID}
	if !validHostedLifecycleScope(scope) || project.Branch != "" {
		return scope, ErrFavoriteTargetUnavailable
	}
	return scope, nil
}
