package api4datatug

import (
	"github.com/datatug/backend/facade4datatug"
	"net/http"
)

func executeAccessDecisionActivation(service AccessDecisionActivationService, r *http.Request, actor facade4datatug.AccessActor, read bool) (any, error) {
	if read {
		q, err := strictActivityQuery(r, "spaceID")
		if err != nil || len(q) != 1 || !singleQueryValue(q, "spaceID") || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			return nil, facade4datatug.ErrAccessControlInvalid
		}
		return service.ReadAccessDecisionActivation(r.Context(), actor, q.Get("spaceID"))
	}
	var wire struct {
		SpaceID          string `json:"spaceID"`
		Enabled          *bool  `json:"enabled"`
		ExpectedRevision *int64 `json:"expectedRevision"`
	}
	if err := accessControlBody(r, &wire); err != nil {
		return nil, err
	}
	if wire.Enabled == nil || wire.ExpectedRevision == nil {
		return nil, facade4datatug.ErrAccessControlInvalid
	}
	return service.SetAccessDecisionActivation(r.Context(), actor, facade4datatug.AccessDecisionActivationCommand{SpaceID: wire.SpaceID, Enabled: *wire.Enabled, ExpectedRevision: *wire.ExpectedRevision})
}
