package quicksearch4datatug

import "context"

type PreviewRequest struct {
	EnvironmentID string `json:"environmentId,omitempty"`
}
type MetadataSnapshot struct {
	Documents      []Document `json:"documents"`
	SourceCoverage []Coverage `json:"sourceCoverage"`
}

// MetadataAuthority reads current canonical metadata without changing index state.
type MetadataAuthority interface {
	ReadMetadata(context.Context, string, Access, string) (MetadataSnapshot, error)
}

func (s *Service) Preview(ctx context.Context, actor string, scope Scope, request PreviewRequest) (MetadataSnapshot, error) {
	if actor == "" {
		return MetadataSnapshot{}, ErrDenied
	}
	if !validText(request.EnvironmentID, 256, false) {
		return MetadataSnapshot{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	a, e := s.resolveSource(ctx, actor, scope, false, true)
	if e != nil {
		return MetadataSnapshot{}, e
	}
	reader, ok := s.authority.(MetadataAuthority)
	if !ok {
		return MetadataSnapshot{}, ErrUnavailable
	}
	result, e := reader.ReadMetadata(ctx, actor, a, request.EnvironmentID)
	if e != nil {
		return MetadataSnapshot{}, e
	}
	if (Snapshot{Documents: result.Documents, SourceCoverage: result.SourceCoverage}).Validate() != nil {
		return MetadataSnapshot{}, ErrUnavailable
	}
	final, e := s.resolveSource(ctx, actor, scope, false, true)
	if e != nil {
		return MetadataSnapshot{}, e
	}
	if final.Scope.Key() != a.Scope.Key() || final.Audience != a.Audience {
		return MetadataSnapshot{}, ErrDenied
	}
	return result, nil
}
