package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo/tugql"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// Only the existing environment provider's exact physical source contract can
// establish external federation identity. Database/collection strings are never
// reinterpreted as project definition IDs. Every immutable receipt body resolves
// independently; today's replacement query cannot stand in for an old source.
func (p *hostedProjectLifecycleInventory) resolveDefinitionReferences(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, requests []datatug.ProjectDefinitionDependency) ([]datatug.ProjectObjectRef, bool, error) {
	remaining := make([]datatug.ProjectDefinitionDependency, 0, len(requests))
	complete := true
	federations := []datatug.QueryFederation{}
	for _, request := range requests {
		if request.Kind == "query-source" {
			continue
		}
		if request.Kind != "federation" {
			remaining = append(remaining, request)
			continue
		}
		known, err := p.proveExternalFederation(ctx, tx, scope, request)
		if err != nil {
			return nil, false, err
		}
		complete = complete && known
		if known {
			var federation datatug.QueryFederation
			_ = strictAssetDecode(request.Data, &federation)
			federations = append(federations, federation)
		}
	}
	for _, request := range requests {
		if request.Kind == "query-source" {
			complete = complete && proveExternalTugQL(request, federations)
		}
	}
	refs, known, err := resolveHostedDefinitionReferences(ctx, tx, scope, remaining)
	return refs, complete && known, err
}

func proveExternalTugQL(request datatug.ProjectDefinitionDependency, federations []datatug.QueryFederation) bool {
	var source struct {
		Type           datatug.QueryType
		StructuredBody bool
		Text           string
	}
	if strictAssetDecode(request.Data, &source) != nil || source.Type != datatug.QueryTypeTugQL || !source.StructuredBody || len(source.Text) > maxHostedQueryBytes {
		return false
	}
	parsed, err := tugql.Deserialize([]byte(source.Text))
	if err != nil || parsed.Limit() < 1 || parsed.Limit() > maxHostedRows || dal.HasSubquery(parsed) || dal.ValidateQueryScope(parsed) != nil {
		return false
	}
	for _, federation := range federations {
		declared := map[string]bool{}
		valid := true
		for _, table := range federation.Tables {
			key := table.Database + "/" + table.Name
			if table.Schema != "" || declared[key] {
				valid = false
				break
			}
			declared[key] = true
		}
		seen := map[string]bool{}
		if valid && admittedOVDBFrom(parsed.From(), declared, seen) == nil && len(seen) == len(declared) {
			return true
		}
	}
	return false
}
func (p *hostedProjectLifecycleInventory) proveExternalFederation(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, request datatug.ProjectDefinitionDependency) (bool, error) {
	if p.detective == nil || sharedProjectPortAbsent(p.detective.paidEnvironments) {
		return false, nil
	}
	var federation datatug.QueryFederation
	if strictAssetDecode(request.Data, &federation) != nil || len(federation.Tables) == 0 || len(federation.Tables) > 100 || len(federation.Lookups) != 0 || len(federation.IngitdbSources) != 0 || federation.ExpectedServerIdentity != nil {
		return false, nil
	}
	bindings, err := p.detective.paidEnvironments.ReadProjectEnvironments(ctx, tx, scope.SpaceID, scope.Project)
	if err != nil {
		return false, err
	}
	if len(bindings) > 100 {
		return false, datatug.ErrProjectUsageIncomplete
	}
	seen := map[string]bool{}
	remaining := 16 << 20
	matched := false
	// The closed federation admitted above contains only strings/tables; optional
	// source unions are absent, so this local value has no error-capable fields.
	body, _ := json.Marshal(datatug.QueryDefWithFolderPath{QueryDef: datatug.QueryDef{Federation: &federation}})
	for _, binding := range bindings {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if binding.SpaceID != scope.SpaceID || binding.ProjectID != scope.Project || !detectiveID(binding.Name) || seen[binding.Name] || len(binding.Sources) > 100 || validateHostedSourceBindings(binding.Sources) != nil {
			return false, datatug.ErrProjectUsageIncomplete
		}
		seen[binding.Name] = true
		for _, source := range binding.Sources {
			cost := len(source.Origin) + len(source.Database) + len(source.Collection) + 64
			if cost > remaining {
				return false, datatug.ErrProjectUsageIncomplete
			}
			remaining -= cost
		}
		// All tables must be admitted by ONE environment, never a union of unrelated
		// environment bindings. This grants no execution permission or credentials.
		access := sharedProjectQueryAccess{EnvironmentSources: map[string][]HostedProjectSourceBinding{binding.Name: binding.Sources}}
		if admittedHostedQuerySource(access, binding.Name, body) == nil {
			matched = true
		}
	}
	return matched, ctx.Err()
}
