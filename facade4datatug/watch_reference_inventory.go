package facade4datatug

import (
	"context"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// Private, all-owner source data. These pins include SQL and must never be sent
// as a lifecycle response. The provider joins them to every retained Watch row
// and applies actor-specific visibility separately. There is deliberately no
// Complete bit: manifests alone do not cover old/ordinary/external Watch history.
type retainedWatchManifestInventory struct {
	Manifests map[string]watchSourceManifest
	Bindings  map[string]watchSourceBinding
}

func readRetainedWatchManifests(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, budget *projectUsageReadBudget) (retainedWatchManifestInventory, error) {
	unknown := func() (retainedWatchManifestInventory, error) {
		return retainedWatchManifestInventory{}, datatug.ErrProjectUsageIncomplete
	}
	if scope.Validate() != nil {
		return unknown()
	}
	out := retainedWatchManifestInventory{Manifests: map[string]watchSourceManifest{}, Bindings: map[string]watchSourceBinding{}}
	w := watchManifestWriter{ctx: ctx, tx: tx, scope: scope, pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
	for _, collection := range []string{watchSourceManifests, watchSourceBindings} {
		documents, err := readProjectUsageDocuments(ctx, tx, scope.SpaceID, scope.ProjectID, collection, budget)
		if err != nil {
			return retainedWatchManifestInventory{}, err
		}
		for _, doc := range documents {
			if doc.stored.Revision != 1 {
				return unknown()
			}
			id := doc.stored.ID
			w.loaded[collection+"/"+id] = watchPreparedManifest{doc.record, doc.stored}
			switch collection {
			case watchSourceManifests:
				var value watchSourceManifest
				if apicontract.DecodeStrict(doc.stored.Payload, &value) != nil || value.Scope.Namespace != scope.SpaceID || value.Scope.Project != scope.ProjectID || value.validate(ctx, id) != nil {
					return unknown()
				}
				if _, duplicate := out.Manifests[id]; duplicate {
					return unknown()
				}
				out.Manifests[id] = value
			case watchSourceBindings:
				var value watchSourceBinding
				if apicontract.DecodeStrict(doc.stored.Payload, &value) != nil || value.Scope.Namespace != scope.SpaceID || value.Scope.Project != scope.ProjectID || watchBindingID(value.Scope, value.Kind, value.ID, value.DefinitionVersion) != id {
					return unknown()
				}
				if _, duplicate := out.Bindings[id]; duplicate {
					return unknown()
				}
				out.Bindings[id] = value
			}
		}
	}
	for _, binding := range out.Bindings {
		// Scanned completeness includes both containers: a missing target is
		// unknown, never an implicit empty manifest fetched from today's source.
		if _, exists := out.Manifests[binding.ManifestID]; !exists {
			return unknown()
		}
		if binding.Kind == "run" {
			if _, exists := out.Bindings[watchBindingID(binding.Scope, "definition", binding.WatchID, binding.DefinitionVersion)]; !exists {
				return unknown()
			}
		}
		if _, found, err := w.binding(binding.Scope, binding.Kind, binding.ID, binding.DefinitionVersion); err != nil || !found {
			return unknown()
		}
	}
	if err := ctx.Err(); err != nil {
		return retainedWatchManifestInventory{}, err
	}
	return out, nil
}
