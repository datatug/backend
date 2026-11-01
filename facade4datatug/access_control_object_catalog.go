package facade4datatug

import (
	"context"
	"slices"

	"github.com/datatug/datatug-core/pkg/dataaccess"
)

func (s *AccessControlService) accessObjectScopes(ctx context.Context, scope AccessConnectionScope, current dataaccess.ConnectionRef) ([]dataaccess.GrantScope, error) {
	if sharedProjectPortAbsent(s.options.Objects) {
		return nil, nil
	}
	descriptor, err := s.options.Objects.ResolveAccessObjectCatalog(ctx, scope, current)
	if err != nil {
		return nil, ErrAccessControlUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if descriptor.Connection != current {
		return nil, ErrAccessControlDenied
	}
	// Bound presentation metadata before copying it. This is not a Core policy
	// or native capability limit; Core still defines every exact scope below.
	if len(descriptor.Objects) == 0 || len(descriptor.Objects) > 128 {
		return nil, ErrAccessControlUnavailable
	}
	objects := slices.Clone(descriptor.Objects)
	exact := dataaccess.GrantScope{Connection: current.ID, Objects: objects, Requires: []string{dataaccess.ObjectsExact}}
	if exact.ValidateMVP([]dataaccess.Permission{dataaccess.DataRead}) != nil {
		return nil, ErrAccessControlUnavailable
	}
	result := make([]dataaccess.GrantScope, len(objects))
	for i, object := range objects {
		result[i] = dataaccess.GrantScope{Connection: current.ID, Objects: []dataaccess.ObjectRef{object}, Requires: []string{dataaccess.ObjectsExact}}
	}
	return result, nil
}
