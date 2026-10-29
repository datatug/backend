package facade4datatug

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// Callers authorize the source and this exact Space/project before resolving
// requests. Hosted query/assets share that project read authority. No request
// changes scope, resolves a URL by equality, or grants execution authority.
// Unknown contracts remain explicit; this is not a project completeness claim.
func resolveHostedDefinitionReferences(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, requests []datatug.ProjectDefinitionDependency) ([]datatug.ProjectObjectRef, bool, error) {
	if !validHostedLifecycleScope(scope) || len(requests) > 10000 {
		return nil, false, datatug.ErrProjectUsageIncomplete
	}
	refs := map[datatug.ProjectObjectRef]bool{}
	complete := true
	for _, request := range requests {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		var target datatug.ProjectObjectRef
		switch request.Kind {
		case "query":
			folder, id, err := splitDetectiveQueryID(request.ID)
			if err != nil {
				return nil, false, datatug.ErrProjectUsageIncomplete
			}
			r, value := models4datatug.NewSharedProjectQueryRecord(scope.SpaceID, scope.Project, folder, id)
			if err = tx.Get(ctx, r); err != nil {
				if record.IsNotFound(err) {
					complete = false
					continue
				}
				return nil, false, err
			}
			if value.Validate() != nil || value.Query.ValidateCreationMetadata() != nil || value.SpaceID != scope.SpaceID || value.ProjectID != scope.Project || value.FolderPath != folder || value.QueryID != id {
				return nil, false, datatug.ErrProjectUsageIncomplete
			}
			target = datatug.ProjectObjectRef{Kind: "query", ID: id}
			if folder != datatug.RootSharedFolderName {
				target.ID = folder + "/" + id
			}
		case "card", "entity-field":
			kind, id := "card", request.ID
			if request.Kind == "entity-field" {
				if request.EntityField.Validate() != nil {
					return nil, false, datatug.ErrProjectUsageIncomplete
				}
				kind, id = "entity", request.EntityField.Entity
			}
			loaded, err := loadHostedProjectAsset(ctx, tx, scope.SpaceID, scope.Project, kind, id)
			if err != nil {
				if record.IsNotFound(err) {
					complete = false
					continue
				}
				return nil, false, err
			}
			if request.Kind == "entity-field" {
				found := false
				for _, field := range loaded.entity.Fields {
					found = found || field.ID == request.EntityField.Field
				}
				if !found {
					complete = false
					continue
				}
			}
			target = datatug.ProjectObjectRef{Kind: kind, ID: id}
		default:
			// Connection/source aliases, physical mappings, scoped Meanings and
			// external source contracts require their own provider resolvers.
			complete = false
			continue
		}
		if target.Validate() != nil {
			return nil, false, datatug.ErrProjectUsageIncomplete
		}
		refs[target] = true
	}
	out := make([]datatug.ProjectObjectRef, 0, len(refs))
	for ref := range refs {
		out = append(out, ref)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Kind < out[j].Kind || out[i].Kind == out[j].Kind && out[i].ID < out[j].ID
	})
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	return out, complete, nil
}

func projectDefinitionRequests(value any) ([]datatug.ProjectDefinitionDependency, error) {
	switch value := value.(type) {
	case *datatug.QueryDefWithFolderPath:
		return datatug.ProjectQueryDependencies(*value)
	case *datatug.Board:
		return datatug.ProjectBoardDependencies(*value)
	case *datatug.Card:
		return datatug.ProjectCardDependencies(*value)
	case *datatug.Entity:
		return datatug.ProjectEntityDependencies(*value)
	default:
		return nil, datatug.ErrProjectUsageIncomplete
	}
}

// The fallback preserves existing supported saves before any archive is present.
// Once archived state exists, an unresolved request disables the save rather
// than treating missing source knowledge as proof of no references.
func prepareProjectDefinitionWrite(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, source datatug.ProjectObjectRef, value any, at time.Time) (func() error, error) {
	return prepareProjectDefinitionWriteWithResolver(ctx, tx, scope, source, value, at, resolveHostedDefinitionReferences)
}

type hostedDefinitionResolver func(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope, []datatug.ProjectDefinitionDependency) ([]datatug.ProjectObjectRef, bool, error)

func (s *SharedProjectService) prepareDefinitionWrite(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, source datatug.ProjectObjectRef, value any, at time.Time) (func() error, error) {
	resolver := hostedDefinitionResolver(resolveHostedDefinitionReferences)
	if s.hostedLifecycle != nil {
		resolver = s.hostedLifecycle.resolveDefinitionReferences
	}
	return prepareProjectDefinitionWriteWithResolver(ctx, tx, scope, source, value, at, resolver)
}
func prepareProjectDefinitionWriteWithResolver(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, source datatug.ProjectObjectRef, value any, at time.Time, resolve hostedDefinitionResolver) (func() error, error) {
	requests, err := projectDefinitionRequests(value)
	if err != nil {
		return prepareFailedDefinitionWrite(ctx, tx, scope, at, err)
	}
	targets, complete, err := resolve(ctx, tx, scope, requests)
	if err != nil {
		return nil, err
	}
	if !complete {
		return prepareUnprojectedProjectWrite(ctx, tx, scope, at)
	}
	return PrepareProjectReferenceWrite(ctx, tx, scope, source, targets, at)
}

// Unsupported source contracts downgrade through the existing unknown writer
// fence. Other extractor failures retain their original refusal semantics.
func prepareFailedDefinitionWrite(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, at time.Time, err error) (func() error, error) {
	if errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		return prepareUnprojectedProjectWrite(ctx, tx, scope, at)
	}
	return nil, err
}
