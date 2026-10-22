package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"strings"
)

func criterionDefinition(ctx context.Context, root string, catalog detective.Catalog, queries map[string]models4datatug.DetectiveAcceptedQuery) (sessioncontext.DetectiveCheckDefinitionPin, string, error) {
	if err := rejectCheckComparisonQueries(queries); err != nil {
		return sessioncontext.DetectiveCheckDefinitionPin{}, "", err
	}
	definition := sessioncontext.DetectiveCheckDefinitionPin{SchemaVersion: 1, Check: catalog.Checks[root]}
	used := map[string]bool{}
	for id, check := range catalog.Checks {
		if id != root {
			definition.Dependencies = append(definition.Dependencies, check)
		}
		for _, step := range check.Steps {
			if step.Kind == "query" {
				used[step.QueryID] = true
			}
		}
	}
	for _, v := range catalog.Validators {
		definition.PublishedValidators = append(definition.PublishedValidators, v)
	}
	for _, v := range catalog.QueryValidators {
		definition.QueryValidators = append(definition.QueryValidators, v)
	}
	for id := range used {
		q, ok := queries[id]
		if !ok || q.Revision == "" || len(q.JSON) == 0 {
			return definition, "", ErrDetectiveUnavailable
		}
		definition.Queries = append(definition.Queries, sessioncontext.DetectiveAcceptedQueryPin{QueryID: id, Revision: q.Revision, DefinitionJSON: q.JSON})
	}
	canonical, digest, err := sessioncontext.CanonicalDetectiveDefinition(ctx, definition)
	if err != nil {
		return canonical, "", ErrDetectiveUnavailable
	}
	return canonical, digest, nil
}
func (s *DetectiveService) admitCriterionDefinition(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, checkID string, pin *models4datatug.ShippingSourcePin) (sessioncontext.DetectiveCheckDefinitionPin, string, error) {
	var zero sessioncontext.DetectiveCheckDefinitionPin
	access, err := s.detectiveExecutionAccess(ctx, tx, scope.actor, scope.space, scope.project)
	if err != nil {
		return zero, "", err
	}
	// Both current-contact access readers already refuse !CanRun.
	catalog, err := detective.LoadCatalog(ctx, checkID, "", detectiveCatalogReader{tx: tx, space: scope.space, project: scope.project})
	if err != nil {
		return zero, "", detectorError(err)
	}
	queries := map[string]models4datatug.DetectiveAcceptedQuery{}
	for _, check := range catalog.Checks {
		for _, step := range check.Steps {
			if step.Kind != "query" {
				continue
			}
			if _, ok := queries[step.QueryID]; ok {
				continue
			}
			// LoadCatalog's QueryExists already checked this exact immutable ref.
			folder, id := "~", step.QueryID
			if at := strings.LastIndexByte(id, '/'); at >= 0 {
				folder, id = id[:at], id[at+1:]
			}
			r, q := models4datatug.NewSharedProjectQueryRecord(scope.space, scope.project, folder, id)
			if err = tx.Get(ctx, r); err != nil {
				return zero, "", err
			}
			if q.Query.Comparison != nil || q.Validate() != nil || q.SpaceID != scope.space || q.ProjectID != scope.project || q.Revision != models4datatug.SharedProjectQueryRevision(q.Query) {
				return zero, "", ErrDetectiveUnavailable
			}
			raw, err := json.Marshal(q.Query)
			if err != nil {
				return zero, "", err
			}
			admitted, err := s.admitExecutionSource(ctx, tx, scope.space, scope.project, scope.environment, raw, access, pin)
			if err != nil {
				return zero, "", err
			}
			if admitted == nil {
				return zero, "", ErrDetectiveInvalid
			}
			queries[step.QueryID] = models4datatug.DetectiveAcceptedQuery{Revision: q.Revision, JSON: raw, SourcePin: admitted}
		}
	}
	// A valid nonempty acyclic Check closure has a query at each leaf.
	return criterionDefinition(ctx, checkID, catalog, queries)
}
