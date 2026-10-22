package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"time"
)

func (s *DetectiveService) prepareRootAcceptance(ctx context.Context, tx dal.ReadTransaction, actor string, request HostedDetectiveAction, catalog detective.Catalog, queries map[string]models4datatug.DetectiveAcceptedQuery, inputs map[string]detective.InputValue, pin *models4datatug.ShippingSourcePin, manifest *models4datatug.ShippingAppliedManifest, caseRefs []string, at time.Time) (*models4datatug.DetectiveRootAcceptance, []criterionFenceWrite, error) {
	definition, digest, err := criterionDefinition(ctx, request.CheckID, catalog, queries)
	if err != nil {
		return nil, nil, err
	}
	root := models4datatug.DetectiveRootAcceptance{Version: 1, CheckID: request.CheckID, Environment: request.Environment, Source: pin, Inputs: inputs, Associations: []models4datatug.IncidentNativeAssociation{}, Definition: definition, DefinitionDigest: digest, ServerStartedAt: at}
	refs := append([]string(nil), caseRefs...)
	if manifest != nil {
		refs = append(refs, manifest.IncidentRef)
		root.ManifestRef = manifest.Ref
	}
	seen := map[string]bool{}
	for _, value := range refs {
		if seen[value] {
			continue
		}
		seen[value] = true
		ref, e := incidents.ParseIncidentRef(value)
		if e != nil || ref.StoreID != hostedIncidentStoreID(s.incidentStoreID, request.SpaceID, request.Project) {
			return nil, nil, ErrDetectiveUnavailable
		}
		var incident incidents.Incident
		if e = readDetectiveTyped(ctx, tx, request.SpaceID, request.Project, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID, &incident); e != nil {
			return nil, nil, e
		}
		if incident.Validate() != nil || incident.Ref != ref {
			return nil, nil, ErrDetectiveUnavailable
		}
		if !incidentBelongsToProject(incident, hostedIncidentProject(request.SpaceID, request.Project, request.Environment)) {
			continue
		}
		root.Associations = append(root.Associations, models4datatug.IncidentNativeAssociation{SpaceID: request.SpaceID, ProjectID: request.Project, IncidentRef: value})
	}
	// Detach caller-owned maps/values before the durable acceptance and execution
	// phases. This also enforces the owning private-document capacity bound.
	raw, err := detectiveJSON(root)
	if err != nil {
		return nil, nil, err
	}
	var owned models4datatug.DetectiveRootAcceptance
	if strictAssetDecode(raw, &owned) != nil {
		return nil, nil, ErrDetectiveInvalid
	}
	writes, err := s.stageCriterionRoot(ctx, tx, hostedIncidentScope{actor, request.SpaceID, request.Project, request.Environment}, &owned, at)
	if err != nil {
		return nil, nil, err
	}
	if _, err = detectiveJSON(owned); err != nil {
		return nil, nil, err
	}
	return &owned, writes, nil
}
