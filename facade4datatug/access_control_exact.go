package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

// Only this bounded header is read locally. Core's closed decoder validates the
// ENTIRE policy first; Backend neither evaluates policies nor discovers native
// identity from this document.
type accessExactHeader struct {
	Version         int                      `json:"version"`
	Connection      dataaccess.ConnectionRef `json:"connection"`
	Generation      int64                    `json:"generation"`
	NativeNamespace string                   `json:"nativeNamespace"`
	Objects         []dataaccess.ObjectRef   `json:"objects"`
}

func exactObjectsCopy(objects []dataaccess.ObjectRef) []dataaccess.ObjectRef {
	result := slices.Clone(objects)
	slices.SortFunc(result, func(a, b dataaccess.ObjectRef) int {
		if n := strings.Compare(a.Namespace, b.Namespace); n != 0 {
			return n
		}
		return strings.Compare(a.Name, b.Name)
	})
	return result
}

func snapshotExactReadBindings(values []AccessExactReadBinding) (map[AccessConnectionScope]AccessExactReadBinding, error) {
	result := make(map[AccessConnectionScope]AccessExactReadBinding, len(values))
	for _, value := range values {
		if !accessScopeValid(value.Scope) || value.WriterRevision < 1 || value.Connection.LocalAuthorityID != "" || value.Connection.Space != value.Scope.SpaceID || value.Connection.ID != models4datatug.AccessProtectionID(value.Scope.ProjectID, value.Scope.ConnectionID) {
			return nil, ErrAccessControlInvalid
		}
		if _, exists := result[value.Scope]; exists {
			return nil, ErrAccessControlInvalid
		}
		// Validate the host's complete inventory with the same closed Core codec.
		doc := struct {
			accessExactHeader
			Standing    []any                  `json:"standing"`
			Requestable []dataaccess.ObjectRef `json:"requestable"`
			Denials     []any                  `json:"denials"`
		}{accessExactHeader: accessExactHeader{Version: 1, Connection: value.Connection, Generation: 1, NativeNamespace: value.NativeNamespace, Objects: value.Objects}, Standing: []any{}, Requestable: []dataaccess.ObjectRef{}, Denials: []any{}}
		data, _ := json.Marshal(doc) // Closed scalars/slices have no fallible marshal hooks.
		if _, err := dataaccess.DecodeExactReadSnapshot(data); err != nil {
			return nil, ErrAccessControlInvalid
		}
		value.Objects = exactObjectsCopy(value.Objects)
		result[value.Scope] = value
	}
	return result, nil
}

func (s *AccessControlService) exactReadSnapshot(scope AccessConnectionScope, connection dataaccess.ConnectionRef, stored *models4datatug.AccessProtection) (*dataaccess.ExactReadSnapshot, error) {
	capsule := stored.ExactRead
	if stored.Protection.ReadPosture != dataaccess.ReadExact {
		if capsule != nil || (stored.Protection.ReadPosture != dataaccess.ReadAll && stored.Protection.ReadPosture != dataaccess.ReadNone) {
			return nil, ErrAccessControlDenied
		}
		return nil, nil
	}
	binding, enabled := s.exactBindings[scope]
	if !enabled || capsule == nil || capsule.Version != 1 || capsule.Generation < 1 || capsule.CoarseRevision != stored.Protection.Revision || capsule.WriterRevision != binding.WriterRevision || connection != binding.Connection || capsule.SnapshotJSON == nil {
		return nil, ErrAccessControlDenied
	}
	snapshot, err := dataaccess.DecodeExactReadSnapshot([]byte(*capsule.SnapshotJSON))
	if err != nil {
		return nil, ErrAccessControlDenied
	}
	var header accessExactHeader
	if json.Unmarshal([]byte(*capsule.SnapshotJSON), &header) != nil || header.Generation != capsule.Generation || header.Connection != connection || header.NativeNamespace != binding.NativeNamespace || !slices.Equal(exactObjectsCopy(header.Objects), binding.Objects) {
		return nil, ErrAccessControlDenied
	}
	return snapshot, nil
}

// SetExactAccessProtection is a dormant host-only owner transition, not mounted
// on an HTTP route. snapshotJSON MUST come from independently qualified complete
// host policy/source facts; a client payload is never such proof. Host capability
// installation requires a REAL older-writer
// deployment/credential floor; WriterRevision/CAS do not establish that floor.
// command selects exact-v1 or explicitly exits to legacy all/none. Private-only
// policy updates preserve the public coarse revision and advance generation.
func (s *AccessControlService) SetExactAccessProtection(ctx context.Context, actor AccessActor, command AccessProtectionCommand, expectedGeneration int64, snapshotJSON string) (AccessProtectionView, error) {
	return s.setAccessProtection(ctx, actor, command, &accessExactTransition{expectedGeneration: expectedGeneration, snapshotJSON: snapshotJSON})
}

type accessExactTransition struct {
	expectedGeneration int64
	snapshotJSON       string
}

func (s *AccessControlService) transitionExactRead(command AccessProtectionCommand, connection dataaccess.ConnectionRef, prior, next *models4datatug.AccessProtection, transition *accessExactTransition) error {
	binding, enabled := s.exactBindings[command.AccessConnectionScope]
	if !enabled || connection != binding.Connection || transition.expectedGeneration < 0 {
		return ErrAccessControlDenied
	}
	var generation int64
	if prior != nil {
		if _, err := s.exactReadSnapshot(command.AccessConnectionScope, connection, prior); err != nil {
			return err
		}
		if prior.ExactRead != nil {
			generation = prior.ExactRead.Generation
		}
	}
	if generation != transition.expectedGeneration {
		return ErrAccessControlConflict
	}
	if command.ReadPosture != dataaccess.ReadExact {
		if transition.snapshotJSON != "" {
			return ErrAccessControlInvalid
		}
		return nil
	}
	if generation == int64(^uint64(0)>>1) {
		return ErrAccessControlDenied
	}
	payload := transition.snapshotJSON
	next.ExactRead = &models4datatug.AccessExactReadPolicy{Version: 1, Generation: generation + 1, CoarseRevision: next.Protection.Revision, WriterRevision: binding.WriterRevision, SnapshotJSON: &payload}
	// No public generation/hash/denied names enter the authority projection.
	if prior != nil && prior.Protection.ReadPosture == dataaccess.ReadExact {
		current := prior.Protection
		current.Revision = next.Protection.Revision
		if accessSameCoarseProtection(current, next.Protection) && reflect.DeepEqual(prior.Delegations, next.Delegations) && prior.AllowSelfApproval == next.AllowSelfApproval {
			next.Protection.Revision = prior.Protection.Revision
			next.ExactRead.CoarseRevision = prior.Protection.Revision
		}
	}
	_, err := s.exactReadSnapshot(command.AccessConnectionScope, connection, next)
	return err
}

func accessSameCoarseProtection(a, b models4datatug.AccessProtectionData) bool {
	// Both sides are validated closed storage scalars/maps, with no marshal hooks.
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

// exactRequestEligible checks only syntax and the explicitly disclosed request
// catalog. It does not evaluate native permissions or mandatory denials: Core
// remains their evaluator. Nil is the validated legacy protection path.
func exactRequestEligible(snapshot *dataaccess.ExactReadSnapshot, scope dataaccess.GrantScope, permissions []dataaccess.Permission) error {
	if snapshot == nil {
		return nil
	}
	if scope.ValidateMVP(permissions) != nil || len(scope.Objects) == 0 || len(scope.Requires) != 1 || scope.Requires[0] != dataaccess.ObjectsExact || scope.Schemas != nil || scope.Exclude != nil || scope.Records != nil || scope.Fields != nil || scope.Request != nil {
		return ErrAccessControlDenied
	}
	requestable := snapshot.RequestableObjects()
	for _, object := range scope.Objects {
		if object.Namespace == "" || object.Name == "" || !slices.Contains(requestable, object) {
			return ErrAccessControlDenied
		}
	}
	return nil
}
