package api4datatug

import (
	"net/http"
	"strconv"

	"github.com/datatug/backend/facade4datatug"
)

func httpGetDetectiveIncidentEvents(options DetectiveRouteOptions) http.HandlerFunc {
	return withDetectiveRead(options, []string{"storage", "spaceID", "project", "environment", "incidentRef", "afterSeq", "limit"}, func(w http.ResponseWriter, r *http.Request, actor, space, project string) {
		q := r.URL.Query()
		for _, key := range []string{"environment", "incidentRef"} {
			if !singleQueryValue(q, key) {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
		}
		var after uint64
		var limit int
		var err error
		if q.Has("afterSeq") {
			if !singleQueryValue(q, "afterSeq") {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			after, err = strconv.ParseUint(q.Get("afterSeq"), 10, 64)
			if err != nil {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
		}
		if q.Has("limit") {
			if !singleQueryValue(q, "limit") {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			limit, err = strconv.Atoi(q.Get("limit"))
			if err != nil || limit < 1 || limit > 100 {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
		}
		result, err := options.Service.IncidentEvents(r.Context(), actor, space, project, q.Get("environment"), q.Get("incidentRef"), after, limit)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}
