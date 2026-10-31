package api4datatug

import (
	"encoding/json"
	"net/http"

	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

const maxProjectAssetResponse = 2 << 20

func withGitHubAssetSnapshot(options GitHubProjectRouteOptions, operation func(http.ResponseWriter, *http.Request, *githubstore4datatug.ProjectSnapshot)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("storage") == models4datatug.FirestoreStoreID {
			w.Header().Set("Cache-Control", "no-store")
			sharedProjectError(w, http.StatusNotImplemented, "unsupported_store")
			return
		}
		withGitHubProjectSnapshot(options, operation)(w, r)
	}
}

func writeGitHubAssetSnapshotJSON(w http.ResponseWriter, head string, payload any) {
	encoded, err := json.Marshal(payload)
	if err != nil || len(encoded) > maxProjectAssetResponse {
		sharedProjectError(w, http.StatusUnprocessableEntity, "project_asset_too_large")
		return
	}
	w.Header().Set("X-Datatug-Branch-Head", head)
	w.Header().Set("Access-Control-Expose-Headers", "X-Datatug-Branch-Head")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(encoded, '\n'))
}

func httpGetGitHubAllBoards(options GitHubProjectRouteOptions) http.HandlerFunc {
	return withGitHubAssetSnapshot(options, func(w http.ResponseWriter, r *http.Request, snapshot *githubstore4datatug.ProjectSnapshot) {
		items, err := snapshot.Boards(r.Context())
		if err != nil {
			githubReadError(w, err)
			return
		}
		active := items[:0]
		for _, item := range items {
			if !snapshot.ArchivedItems[datatug.ProjectObjectRef{Kind: "board", ID: item.ID}] {
				active = append(active, item)
			}
		}
		items = active
		writeGitHubAssetSnapshotJSON(w, snapshot.Head, items)
	})
}

func httpGetGitHubBoard(options GitHubProjectRouteOptions) http.HandlerFunc {
	return withGitHubAssetSnapshot(options, func(w http.ResponseWriter, r *http.Request, snapshot *githubstore4datatug.ProjectSnapshot) {
		item, err := snapshot.Board(r.Context(), r.URL.Query().Get("id"))
		if err != nil {
			githubReadError(w, err)
			return
		}
		writeGitHubAssetSnapshotJSON(w, snapshot.Head, item)
	})
}

func httpGetGitHubAllCards(options GitHubProjectRouteOptions) http.HandlerFunc {
	return withGitHubAssetSnapshot(options, func(w http.ResponseWriter, r *http.Request, snapshot *githubstore4datatug.ProjectSnapshot) {
		items, err := snapshot.Cards(r.Context())
		if err != nil {
			githubReadError(w, err)
			return
		}
		active := items[:0]
		for _, item := range items {
			if !snapshot.ArchivedItems[datatug.ProjectObjectRef{Kind: "card", ID: item.ID}] {
				active = append(active, item)
			}
		}
		items = active
		writeGitHubAssetSnapshotJSON(w, snapshot.Head, items)
	})
}

func httpGetGitHubCard(options GitHubProjectRouteOptions) http.HandlerFunc {
	return withGitHubAssetSnapshot(options, func(w http.ResponseWriter, r *http.Request, snapshot *githubstore4datatug.ProjectSnapshot) {
		item, err := snapshot.Card(r.Context(), r.URL.Query().Get("id"))
		if err != nil {
			githubReadError(w, err)
			return
		}
		writeGitHubAssetSnapshotJSON(w, snapshot.Head, item)
	})
}

func httpGetGitHubAllEntities(options GitHubProjectRouteOptions) http.HandlerFunc {
	return withGitHubAssetSnapshot(options, func(w http.ResponseWriter, r *http.Request, snapshot *githubstore4datatug.ProjectSnapshot) {
		items, err := snapshot.Entities(r.Context())
		if err != nil {
			githubReadError(w, err)
			return
		}
		active := items[:0]
		for _, item := range items {
			if !snapshot.ArchivedItems[datatug.ProjectObjectRef{Kind: "entity", ID: item.ID}] {
				active = append(active, item)
			}
		}
		items = active
		writeGitHubAssetSnapshotJSON(w, snapshot.Head, items)
	})
}

func httpGetGitHubEntity(options GitHubProjectRouteOptions) http.HandlerFunc {
	return withGitHubAssetSnapshot(options, func(w http.ResponseWriter, r *http.Request, snapshot *githubstore4datatug.ProjectSnapshot) {
		item, err := snapshot.Entity(r.Context(), r.URL.Query().Get("id"))
		if err != nil {
			githubReadError(w, err)
			return
		}
		writeGitHubAssetSnapshotJSON(w, snapshot.Head, item)
	})
}

func httpGetGitHubAllEnvironments(options GitHubProjectRouteOptions) http.HandlerFunc {
	return withGitHubAssetSnapshot(options, func(w http.ResponseWriter, r *http.Request, snapshot *githubstore4datatug.ProjectSnapshot) {
		items, err := snapshot.SafeEnvironments(r.Context())
		if err != nil {
			githubReadError(w, err)
			return
		}
		active := items[:0]
		for _, item := range items {
			if !snapshot.ArchivedItems[datatug.ProjectObjectRef{Kind: "environment", ID: item.ID}] {
				active = append(active, item)
			}
		}
		items = active
		writeGitHubAssetSnapshotJSON(w, snapshot.Head, items)
	})
}
