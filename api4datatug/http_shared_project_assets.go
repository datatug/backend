package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type SharedProjectAssetRouteOptions struct {
	Service SharedProjectAssetRouteService
}
type SharedProjectAssetRouteService interface {
	ReadProjectBoard(context.Context, string, string, string, string, string) (dto.SaveBoardResponse, error)
	ListProjectBoards(context.Context, string, string, string, string) ([]datatug.ProjBoardBrief, error)
	ReadProjectEntity(context.Context, string, string, string, string, string) (dto.SaveEntityResponse, error)
	ListProjectEntities(context.Context, string, string, string, string) ([]datatug.ProjEntityBrief, error)
	ReadProjectCard(context.Context, string, string, string, string, string) (dto.SaveCardResponse, error)
	ListProjectCards(context.Context, string, string, string, string) ([]datatug.CardBrief, error)
	SaveProjectCard(context.Context, string, string, dto.SaveCardRequest) (dto.SaveCardResponse, error)
	SaveProjectBoard(context.Context, string, string, dto.SaveBoardRequest) (dto.SaveBoardResponse, error)
	SaveProjectEntity(context.Context, string, string, dto.SaveEntityRequest) (dto.SaveEntityResponse, error)
}
type sharedBoardSaveRequest struct {
	SpaceID string `json:"spaceID"`
	dto.SaveBoardRequest
}
type sharedCardSaveRequest struct {
	SpaceID string `json:"spaceID"`
	dto.SaveCardRequest
}
type sharedEntitySaveRequest struct {
	SpaceID string `json:"spaceID"`
	dto.SaveEntityRequest
}

// sharedAssetRead dispatches only Firestore. GitHub's public read contract is
// untouched. Conditional responses occur only after the serving facade has
// recursively proved current reference/source admission in its transaction.
func sharedAssetRead(options SharedProjectAssetRouteOptions, kind string, list bool, fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("storage") != models4datatug.FirestoreStoreID {
			fallback(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store, no-transform")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		allowed := []string{"storage", "spaceID", "project", "environment"}
		if !list {
			allowed = append(allowed, "id")
		}
		q, err := sharedProjectQueryScope(r, allowed...)
		if err != nil || !singleQueryValue(q, "environment") || models4datatug.ValidateSharedProjectIdentifier(q.Get("environment")) != nil || !list && !singleQueryValue(q, "id") {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		ctx, ok := assetVerifiedActor(w, r, verify.NoContentAuthRequired)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		var body any
		revision := ""
		switch kind {
		case "board":
			if list {
				body, err = options.Service.ListProjectBoards(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"))
			} else {
				var result dto.SaveBoardResponse
				result, err = options.Service.ReadProjectBoard(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"), q.Get("id"))
				body, revision = result.Board, result.Revision
			}
		case "card":
			if list {
				body, err = options.Service.ListProjectCards(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"))
			} else {
				var result dto.SaveCardResponse
				result, err = options.Service.ReadProjectCard(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"), q.Get("id"))
				body, revision = result.Card, result.Revision
			}
		default:
			if list {
				body, err = options.Service.ListProjectEntities(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"))
			} else {
				if source, ok := options.Service.(interface {
					ReadProjectEntityDefinition(context.Context, string, string, string, string, string) (facade4datatug.ProjectEntityDefinition, error)
				}); ok {
					var result facade4datatug.ProjectEntityDefinition
					result, err = source.ReadProjectEntityDefinition(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"), q.Get("id"))
					body, revision = result.Entity, result.Revision
				} else {
					var result dto.SaveEntityResponse
					result, err = options.Service.ReadProjectEntity(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"), q.Get("id"))
					body, revision = result.Entity, result.Revision
				}
			}
		}
		if err != nil {
			assetHTTPError(w, err)
			return
		}
		encoded, err := json.Marshal(body)
		if err != nil || len(encoded) > maxProjectAssetResponse {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveCapacity)
			return
		}
		if revision != "" {
			w.Header().Set("ETag", `"`+revision+`"`)
			w.Header().Set("X-Datatug-Asset-Revision", revision)
			w.Header().Set("Access-Control-Expose-Headers", "ETag, X-Datatug-Asset-Revision")
			if r.Header.Get("If-None-Match") == `"`+revision+`"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(append(encoded, '\n'))
	}
}
func assetVerifiedActor(w http.ResponseWriter, r *http.Request, options verify.RequestOptions) (facade.ContextWithUser, bool) {
	ctx, err := verifyAuthenticatedRequest(w, r, options)
	if err != nil {
		return nil, false
	}
	return ctx, true
}
func assetHTTPError(w http.ResponseWriter, err error) {
	if errors.Is(err, facade4datatug.ErrProjectAssetReadOnly) {
		sharedProjectError(w, http.StatusConflict, "asset_read_only")
		return
	}
	if errors.Is(err, dto.ErrAssetRevisionConflict) || errors.Is(err, dto.ErrOperationConflict) {
		sharedProjectError(w, http.StatusConflict, "conflict")
		return
	}
	detectiveHTTPError(w, err)
}
func httpPostSharedProjectAsset(options SharedProjectAssetRouteOptions, kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-transform")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		if len(r.URL.Query()) != 0 {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		mediaType, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mediaErr != nil || mediaType != "application/json" {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		ctx, ok := assetVerifiedActor(w, r, verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(256<<10)))
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		body, err := io.ReadAll(r.Body)
		if err != nil || validateUniqueJSONMembers(body) != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}

		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		decoder.UseNumber()
		switch kind {
		case "board":
			var request sharedBoardSaveRequest
			if decoder.Decode(&request) != nil || ensureJSONEnd(decoder) != nil {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			result, err := options.Service.SaveProjectBoard(ctx, actor, request.SpaceID, request.SaveBoardRequest)
			if err != nil {
				assetHTTPError(w, err)
				return
			}
			writeGitHubJSON(w, http.StatusOK, result)
		case "card":
			var request sharedCardSaveRequest
			if decoder.Decode(&request) != nil || ensureJSONEnd(decoder) != nil {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			result, err := options.Service.SaveProjectCard(ctx, actor, request.SpaceID, request.SaveCardRequest)
			if err != nil {
				assetHTTPError(w, err)
				return
			}
			writeGitHubJSON(w, http.StatusOK, result)
		default:
			var request sharedEntitySaveRequest
			if decoder.Decode(&request) != nil || ensureJSONEnd(decoder) != nil {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			result, err := options.Service.SaveProjectEntity(ctx, actor, request.SpaceID, request.SaveEntityRequest)
			if err != nil {
				assetHTTPError(w, err)
				return
			}
			writeGitHubJSON(w, http.StatusOK, result)
		}
	}
}
