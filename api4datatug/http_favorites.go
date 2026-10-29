package api4datatug

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type favoritesRequest struct {
	ExpectedActor string            `json:"expectedActor"`
	Project       m.FavoriteProject `json:"project"`
	Type          string            `json:"type"`
	ID            string            `json:"id"`
	Selected      *bool             `json:"selected"`
}

func (v *favoritesRequest) Validate() error {
	if v.ExpectedActor == "" {
		return errors.New("expectedActor is required")
	}
	return v.Project.Validate()
}
func httpFavorites(write bool, admission ...facade4datatug.FavoriteTargetAdmission) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		var request favoritesRequest
		ctx, err := verifyAuthenticatedRequestAndDecodeBody(w, r, verify.DefaultJsonWithAuthRequired, &request)
		if err != nil {
			return
		}
		actor := ctx.User().GetUserID()
		if actor == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if request.ExpectedActor != actor {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "actor_changed"})
			return
		}
		item := m.Favorite{Type: request.Type, ID: request.ID}
		if write && (request.Selected == nil || item.Validate() != nil) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		db, err := facade.GetSneatDB(ctx)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		f := facade4datatug.NewFacade(db, nil)
		if len(admission) == 1 {
			f = f.WithFavoriteTargetAdmission(admission[0])
		}
		var items []m.Favorite
		if write {
			items, err = f.SetFavorite(ctx, actor, request.Project, item, *request.Selected)
		} else {
			items, err = f.ReadFavorites(ctx, actor, request.Project)
		}
		if errors.Is(err, facade4datatug.ErrFavoriteLimit) {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "favorites_limit"})
			return
		}
		if err != nil {
			if errors.Is(err, facade4datatug.ErrFavoriteTargetUnavailable) {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": "favorite_target_unavailable"})
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	}
}
