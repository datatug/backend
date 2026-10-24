package api4datatug

import (
	"context"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/extension"
	"github.com/strongo/aichat/ai"
	"net/http"
	"strings"
)

type PostmortemRouteOptions struct {
	Service    *facade4datatug.PostmortemService
	AIProvider func(context.Context, *http.Request) (ai.LLMProvider, error)
}

func registerPostmortemRoutes(handle extension.HTTPHandleFunc, o PostmortemRouteOptions) {
	for _, mode := range []string{"item", "evidence", "revisions", "shared"} {
		handle(http.MethodGet, "/v0/datatug/postmortems/"+mode, postmortemHandler(o, mode))
	}
	for _, mode := range []string{"actions", "generate"} {
		handle(http.MethodPost, "/v0/datatug/postmortems/"+mode, postmortemHandler(o, mode))
	}
}
func postmortemHandler(o PostmortemRouteOptions, mode string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, private")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if o.Service == nil {
			workError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		if mode == "shared" {
			if r.URL.RawQuery != "" {
				workError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			raw := r.Header.Get("Authorization")
			if !strings.HasPrefix(raw, "Bearer ") {
				workError(w, facade4datatug.ErrWorkNotFound)
				return
			}
			result, e := o.Service.Shared(r.Context(), strings.TrimPrefix(raw, "Bearer "))
			if e != nil {
				workError(w, e)
				return
			}
			writeGitHubJSON(w, http.StatusOK, result)
			return
		}
		if r.Method == http.MethodPost && r.URL.RawQuery != "" {
			workError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		var request m.PostmortemAction
		var result any
		var e error
		if mode == "actions" || mode == "generate" {
			ctx, ok := detectivePostBody(w, r, &request)
			if !ok {
				return
			}
			actor, err := verifiedFirebaseUID(ctx)
			if err != nil {
				workError(w, facade4datatug.ErrDetectiveUnauthorized)
				return
			}
			if mode == "generate" {
				if o.AIProvider == nil {
					workError(w, facade4datatug.ErrDetectiveUnavailable)
					return
				}
				provider, err := o.AIProvider(ctx, r)
				if err != nil {
					workError(w, err)
					return
				}
				candidate, err := o.Service.Generate(ctx, actor, request, provider)
				e = err
				result = map[string]any{"candidate": candidate}
			} else {
				result, e = o.Service.Action(ctx, actor, request)
			}
		} else {
			ctx, err := verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
			if err != nil {
				return
			}
			actor, err := verifiedFirebaseUID(ctx)
			if err != nil {
				workError(w, facade4datatug.ErrDetectiveUnauthorized)
				return
			}
			q := r.URL.Query()
			if !workQuery(q, "item") {
				workError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			switch mode {
			case "item":
				result, e = o.Service.Get(ctx, actor, q.Get("spaceID"), q.Get("projectID"), q.Get("id"))
			case "evidence":
				ev, err := o.Service.Evidence(ctx, actor, q.Get("spaceID"), q.Get("projectID"), q.Get("id"))
				e = err
				result = map[string]any{"evidence": ev}
			case "revisions":
				result, e = o.Service.Revisions(ctx, actor, q.Get("spaceID"), q.Get("projectID"), q.Get("id"))
			}
		}
		if e != nil {
			workError(w, e)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}
