package facade4datatug

import "github.com/datatug/datatug-core/pkg/datatug"

func meaningDiscoveryRef(identity datatug.MeaningIdentity) datatug.ProjectObjectRef {
	return datatug.ProjectObjectRef{Kind: "meaning", ID: identity.DocumentID + "/" + identity.ConceptID}
}

// ProjectMeaningDiscoveryProjection is a display-only projection of an already
// authorized full catalog. It grants no access and preserves its reference and
// mutation revision, which is not an active-view cache key. Callers must
// provide authoritative archive state; retained references remain unfiltered.
func ProjectMeaningDiscoveryProjection(full datatug.ProjectMeaningsCatalog, archived map[datatug.ProjectObjectRef]bool) datatug.ProjectMeaningsCatalog {
	out := full
	out.Entities = make([]datatug.MeaningEntity, 0, len(full.Entities))
	for _, entity := range full.Entities {
		if archived[meaningDiscoveryRef(entity.MeaningIdentity)] {
			continue
		}

		hiddenQuery := false
		if entity.Origin == "query" {
			for _, resource := range entity.Resources {
				if resource.Kind == "query" && archived[datatug.ProjectObjectRef{Kind: "query", ID: resource.ID}] {
					hiddenQuery = true
					break
				}
			}
		}
		if hiddenQuery {
			continue
		}
		entity.Resources = meaningDiscoveryResources(entity.Resources, archived)
		fields := make([]datatug.MeaningField, 0, len(entity.Fields))
		for _, field := range entity.Fields {
			if !archived[meaningDiscoveryRef(field.MeaningIdentity)] {
				field.Resources = meaningDiscoveryResources(field.Resources, archived)
				fields = append(fields, field)
			}
		}
		entity.Fields = fields
		out.Entities = append(out.Entities, entity)
	}
	return out
}

// Archive affects discovery only; retained catalogs still contain every reference.
func meaningDiscoveryResources(resources []datatug.MeaningResource, archived map[datatug.ProjectObjectRef]bool) []datatug.MeaningResource {
	out := make([]datatug.MeaningResource, 0, len(resources))
	for _, resource := range resources {
		if !archived[datatug.ProjectObjectRef{Kind: resource.Kind, ID: resource.ID}] {
			out = append(out, resource)
		}
	}
	return out
}
