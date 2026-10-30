package facade4datatug

import (
	"context"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// The host joins all raw coordinator tables to immutable source versions. These
// private payloads may contain inputs/SQL. This result is never an API response
// and deliberately carries no project-wide completeness certificate.
type retainedWatchSources struct {
	Sources   []watch.CloudRetainedSource
	Manifests retainedWatchManifestInventory
	// SourcePins maps collection/physical record ID to its admitted semantic pin.
	// All manifests/bindings remain retained even after coordinator rows expire.
	SourcePins map[string]string
}

func readRetainedWatchSources(ctx context.Context, tx dal.ReadTransaction, store *watch.Store, scope WatchCloudScope, budget *projectUsageReadBudget) (retainedWatchSources, error) {
	empty := retainedWatchSources{}
	if store == nil || scope.Validate() != nil || budget == nil || budget.Documents < 0 || budget.Bytes < 0 {
		return empty, datatug.ErrProjectUsageIncomplete
	}
	manifests, err := readRetainedWatchManifests(ctx, tx, scope, budget)
	if err != nil {
		return empty, err
	}
	// The raw reader requires a positive limit. A zero remaining budget still
	// permits proving an empty coordinator; any returned document is refused.
	raw, err := store.RetainedProjectInventoryInTransaction(ctx, tx, watch.CloudRetainedInventoryLimits{MaxDocuments: max(1, budget.Documents), MaxBytes: max(1, budget.Bytes)})
	if err != nil {
		return empty, err
	}
	if raw.Namespace != scope.SpaceID || raw.Project != scope.ProjectID || len(raw.Documents) > budget.Documents {
		return empty, datatug.ErrProjectUsageIncomplete
	}
	return projectRetainedWatchInventory(ctx, raw, manifests, budget)
}

// Keep the complete typed join a defensive owner boundary: future projector
// changes cannot turn malformed or ambiguous rows into empty source knowledge.
func joinRetainedWatchSources(ctx context.Context, sources []watch.CloudRetainedSource, manifests retainedWatchManifestInventory) (retainedWatchSources, error) {
	empty := retainedWatchSources{}
	current := map[string]watch.Definition{}
	runBindings := map[string]watchSourceBinding{}
	events := map[string]watch.CloudRetainedSource{}
	deliveries := map[string]watch.CloudRetainedSource{}
	identity := func(scope watch.Scope, id string) string {
		return projectLifecycleHash(struct {
			Scope watch.Scope
			ID    string
		}{scope, id})
	}
	for _, binding := range manifests.Bindings {
		if binding.Kind == "run" {
			key := identity(binding.Scope, binding.ID)
			if _, duplicate := runBindings[key]; duplicate {
				return empty, datatug.ErrProjectUsageIncomplete
			}
			runBindings[key] = binding
		}
	}
	for _, source := range sources {
		if source.Collection == watch.CloudDefinitionCollection {
			key := identity(source.Scope, source.WatchID)
			if source.Definition == nil {
				return empty, datatug.ErrProjectUsageIncomplete
			}
			if _, duplicate := current[key]; duplicate {
				return empty, datatug.ErrProjectUsageIncomplete
			}
			current[key] = *source.Definition
		}
		if source.Event != nil {
			events[identity(source.Scope, source.EventID)] = source
		}
		if source.DeliveryID != "" && source.RunID != "" {
			deliveries[identity(source.Scope, source.DeliveryID)] = source
		}
	}
	out := retainedWatchSources{Sources: sources, Manifests: manifests, SourcePins: map[string]string{}}
	for i, source := range sources {
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		var binding watchSourceBinding
		found := false
		if source.DeliveryID != "" && source.RunID == "" {
			delivery, exists := deliveries[identity(source.Scope, source.DeliveryID)]
			if !exists || source.Owner == "" || source.Owner != delivery.Owner {
				return empty, datatug.ErrProjectUsageIncomplete
			}
			source.WatchID, source.RunID, source.EventID = delivery.WatchID, delivery.RunID, delivery.EventID
		}
		if source.Definition != nil {
			binding, found = manifests.Bindings[watchBindingID(source.Scope, "definition", source.WatchID, source.Definition.Version)]
			if !found || !binding.matchesDefinition(*source.Definition) {
				return empty, datatug.ErrProjectUsageIncomplete
			}
		}
		if source.RunID != "" {
			var runFound bool
			binding, runFound = runBindings[identity(source.Scope, source.RunID)]
			if !runFound || source.WatchID != "" && binding.WatchID != source.WatchID || source.Run != nil && binding.DefinitionVersion != source.Run.DefinitionVersion {
				return empty, datatug.ErrProjectUsageIncomplete
			}
			found = true
		}
		if source.Event != nil {
			definition := manifests.Bindings[watchBindingID(binding.Scope, "definition", binding.WatchID, binding.DefinitionVersion)].Definition
			if !found || definition == nil || source.Event.DefinitionVersion != binding.DefinitionVersion || source.Event.Owner != binding.Owner || source.Event.CheckID != definition.CheckID || source.Event.CheckVersion != definition.CheckVersion {
				return empty, datatug.ErrProjectUsageIncomplete
			}
		}
		if source.EventID != "" {
			event, exists := events[identity(source.Scope, source.EventID)]
			// LastRunID advances on each evaluation; LastEventID only advances
			// on a transition. Observation pointers have independent run IDs.
			if !exists || source.WatchID != "" && event.WatchID != source.WatchID || source.Observation == nil && source.RunID != "" && event.RunID != source.RunID {
				return empty, datatug.ErrProjectUsageIncomplete
			}
		}
		watchID := source.WatchID
		if found {
			watchID = binding.WatchID
		}
		if watchID != "" {
			definition, exists := current[identity(source.Scope, watchID)]
			if !exists || found && (binding.Owner != definition.Owner || binding.DefinitionVersion > definition.Version) {
				return empty, datatug.ErrProjectUsageIncomplete
			}
			if source.Observation != nil && definition.Lifecycle == "deleted" {
				out.Sources[i].Active = false
			}
		}
		if found {
			out.SourcePins[source.Collection+"/"+source.RecordID] = binding.ManifestID
		}
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return out, nil
}

func chargeRetainedWatchDocuments(documents []watch.CloudRetainedDocument, budget *projectUsageReadBudget) error {
	for _, document := range documents {
		cost := len(document.Payload) + len(document.ID) + len(document.Environment) + len(document.Owner) + len(document.WatchID) + len(document.Collection) + 64
		if cost > budget.Bytes {
			return datatug.ErrProjectUsageIncomplete
		}
		budget.Bytes -= cost
	}
	budget.Documents -= len(documents)
	return nil
}

// Raw provider accounting, typed decoding and immutable joins form one private
// boundary. Any intermediate failure returns the same zero inventory.
func projectRetainedWatchInventory(ctx context.Context, raw watch.CloudRetainedInventory, manifests retainedWatchManifestInventory, budget *projectUsageReadBudget) (retainedWatchSources, error) {
	empty := retainedWatchSources{}
	if err := chargeRetainedWatchDocuments(raw.Documents, budget); err != nil {
		return empty, err
	}
	sources, err := watch.ProjectCloudRetainedSources(ctx, raw)
	if err != nil {
		return empty, err
	}
	return joinRetainedWatchSources(ctx, sources, manifests)
}
