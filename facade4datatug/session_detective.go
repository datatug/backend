package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"

	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// SessionOperationScope is public routing metadata. It grants no content or
// execution authority. Storage/Project name the source; the remaining identity
// is the private operational namespace fixed by the mounted host.
type SessionOperationScope struct {
	Storage     string `json:"storage"`
	Project     string `json:"project"`
	SpaceID     string `json:"spaceID,omitempty"`
	DatabaseID  string `json:"databaseId"`
	ProjectID   string `json:"projectId"`
	NamespaceID string `json:"namespaceId"`
}

type SessionDetectiveBinding struct {
	InputName  string `json:"inputName"`
	EntryID    string `json:"entryId"`
	RevisionID string `json:"revisionId"`
}

type SessionDetectiveRequest struct {
	OpID                 string                          `json:"operationId"`
	SessionID            string                          `json:"sessionId"`
	ExpectedVersion      int64                           `json:"expectedVersion"`
	ExpectedContextSetID string                          `json:"expectedContextSetId"`
	Scope                sessioncontext.Scope            `json:"scope"`
	CheckID              string                          `json:"checkId"`
	CaseID               string                          `json:"caseId,omitempty"`
	Attachments          []sessioncontext.EntryRef       `json:"attachments,omitempty"`
	Bindings             []SessionDetectiveBinding       `json:"bindings,omitempty"`
	Inputs               map[string]detective.InputValue `json:"inputs,omitempty"`
}

type SessionDetectiveStatus struct {
	OperationID    string                                 `json:"operationId"`
	Status         sessioncontext.AcceptedDetectiveStatus `json:"status"`
	OperationScope SessionOperationScope                  `json:"operationScope"`
}

// HostedSessionDetectiveOptions is supplied by trusted composition only.
// Enabled remains false until local and hosted execution/recovery are proved.
type HostedSessionDetectiveOptions struct {
	Mounted          sessioncontext.MountedDatabase
	Detective        *DetectiveService
	ActiveAccount    func(context.Context, string) error
	AuthorizeContent func(context.Context, string, SessionOperationScope, *sessioncontext.Scope) error
	Enabled          bool
}

type HostedSessionDetectiveService struct{ options HostedSessionDetectiveOptions }

func NewHostedSessionDetectiveService(options HostedSessionDetectiveOptions) (*HostedSessionDetectiveService, error) {
	if options.Mounted == nil || options.Mounted.DB() == nil || options.Detective == nil || options.ActiveAccount == nil || options.AuthorizeContent == nil {
		return nil, ErrDetectiveUnavailable
	}
	return &HostedSessionDetectiveService{options}, nil
}
func (s *HostedSessionDetectiveService) Enabled() bool { return s != nil && s.options.Enabled }
func (s *HostedSessionDetectiveService) ProviderAvailable() bool {
	return s != nil && s.options.Detective != nil && (s.options.Detective.execute != nil || s.options.Detective.shippingSQL)
}
func (s *HostedSessionDetectiveService) RequireActiveAccount(ctx context.Context, actor string) error {
	if s == nil || s.options.ActiveAccount == nil {
		return ErrDetectiveUnavailable
	}
	if actor == "" {
		return ErrDetectiveUnauthorized
	}
	return s.options.ActiveAccount(ctx, actor)
}

// SessionNativeRepository reconstructs only the declared operational parent.
// The caller still authenticates its actor and matches accepted stored identity.
func SessionNativeRepository(mounted sessioncontext.MountedDatabase, scope SessionOperationScope) (*sessioncontext.DALRepository, error) {
	if scope.Storage != "firestore" && scope.Storage != "github.com" || scope.Project == "" || models4datatug.ValidateSharedProjectIdentifier(scope.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(scope.ProjectID) != nil {
		return nil, sessioncontext.ErrInvalid
	}
	digest := sha256.Sum256([]byte(scope.Storage + "\x00" + scope.ProjectID))
	parent := record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", scope.SpaceID), "ext", "datatug"), "sessionProjects", hex.EncodeToString(digest[:]))
	repo, err := sessioncontext.NewNativePinRepository(mounted, parent, "firestore", scope.SpaceID, scope.ProjectID)
	if err != nil {
		return nil, err
	}
	namespace := repo.NativeNamespace()
	if scope.DatabaseID != "" && scope.DatabaseID != namespace.DatabaseID || scope.NamespaceID != "" && scope.NamespaceID != namespace.NamespaceID {
		return nil, sessioncontext.ErrForbidden
	}
	return repo, nil
}
func SessionOperationScopeFor(mounted sessioncontext.MountedDatabase, storage, source, space, project string) (SessionOperationScope, error) {
	scope := SessionOperationScope{Storage: storage, Project: source, SpaceID: space, ProjectID: project}
	repo, err := SessionNativeRepository(mounted, scope)
	if err != nil {
		return scope, err
	}
	n := repo.NativeNamespace()
	scope.DatabaseID = n.DatabaseID
	scope.NamespaceID = n.NamespaceID
	return scope, nil
}
func sessionNativeOperationID(scope SessionOperationScope, actor, op string) string {
	raw, _ := json.Marshal(struct {
		Scope            SessionOperationScope
		Actor, Operation string
	}{scope, actor, op})
	hash := sha256.Sum256(raw)
	return "session-" + hex.EncodeToString(hash[:24])
}
func sessionClientDigest(scope SessionOperationScope, actor string, request SessionDetectiveRequest) string {
	copy := request
	copy.Attachments = append([]sessioncontext.EntryRef(nil), request.Attachments...)
	// References are canonicalized without changing the caller's draft.
	sortSessionAttachments(copy.Attachments)
	raw, _ := json.Marshal(struct {
		Scope   SessionOperationScope
		Actor   string
		Request SessionDetectiveRequest
	}{scope, actor, copy})
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (s *HostedSessionDetectiveService) owner(ctx context.Context, actor string, scope SessionOperationScope) (*sessioncontext.DALRepository, *sessioncontext.Service, *sessioncontext.DetectiveOwner, sessioncontext.Principal, error) {
	var p sessioncontext.Principal
	if err := s.RequireActiveAccount(ctx, actor); err != nil {
		return nil, nil, nil, p, err
	}
	repo, err := s.options.Detective.project.GuardedSessionRepository(s.options.Mounted, scope, actor)
	if err != nil {
		return nil, nil, nil, p, err
	}
	n := repo.NativeNamespace()
	p = sessioncontext.Principal{Actor: actor, DatabaseID: n.DatabaseID, ProjectID: n.ProjectID, Executor: true}
	service, _ := sessioncontext.NewNativePinService(repo, func(ctx context.Context, access sessioncontext.Access) error {
		if current, ok := ctx.Value(sessionNativeAuthorizationKey{}).(sessionNativeAuthorization); ok && access.Action == "checkDetectiveFence" && current.Actor == actor && current.Namespace == n {
			return nil
		}
		return s.options.AuthorizeContent(ctx, actor, scope, access.Scope)
	})
	owner, _ := sessioncontext.NewDetectiveOwner(service, func(ctx context.Context, p sessioncontext.Principal, id sessioncontext.DetectiveIdentity) error {
		return s.RequireActiveAccount(ctx, actor)
	}, s.options.Detective.lookupSessionNative)
	return repo, service, owner, p, nil
}
func (s *HostedSessionDetectiveService) resolveOperation(ctx context.Context, actor string, scope SessionOperationScope, op string) (*sessioncontext.DetectiveOwner, sessioncontext.Principal, sessioncontext.AcceptedDetectiveOperation, error) {
	_, _, owner, p, err := s.owner(ctx, actor, scope)
	if err != nil {
		return nil, p, sessioncontext.AcceptedDetectiveOperation{}, err
	}
	accepted, err := owner.ResolveOperation(ctx, p, op)
	if err == nil && accepted.Identity.NativeOperationID != sessionNativeOperationID(scope, actor, op) {
		err = sessioncontext.ErrConflict
	}
	return owner, p, accepted, err
}
func (s *HostedSessionDetectiveService) Status(ctx context.Context, actor string, scope SessionOperationScope, op string, reconcile bool) (SessionDetectiveStatus, error) {
	var out SessionDetectiveStatus
	owner, p, accepted, err := s.resolveOperation(ctx, actor, scope, op)
	if err != nil {
		return out, err
	}
	var status sessioncontext.AcceptedDetectiveStatus
	if reconcile {
		if finalErr := s.resumeSessionFinalization(ctx, actor, scope, accepted.Identity); errors.Is(finalErr, ErrDetectiveConflict) || errors.Is(finalErr, sessioncontext.ErrConflict) {
			return out, finalErr
		}
		status, err = owner.Reconcile(ctx, p, accepted.Identity)
		if errors.Is(err, sessioncontext.ErrNotFound) {
			status, err = owner.ReadStatus(ctx, p, accepted.Identity)
		}
	} else {
		status, err = owner.ReadStatus(ctx, p, accepted.Identity)
	}
	if err != nil {
		return out, err
	}
	if reconcile {
		if status.Done && status.FenceReason == "" {
			if handoffErr := s.deliverHandoff(ctx, actor, scope, owner, p, accepted.Identity); errors.Is(handoffErr, ErrDetectiveConflict) || errors.Is(handoffErr, sessioncontext.ErrConflict) {
				return out, handoffErr
			}
		}
		status, _ = owner.ReadStatus(ctx, p, accepted.Identity)
	}
	return SessionDetectiveStatus{op, status, scope}, nil
}

func (s *HostedSessionDetectiveService) Dispatch(ctx context.Context, actor string, scope SessionOperationScope, request SessionDetectiveRequest) (SessionDetectiveStatus, error) {
	var out SessionDetectiveStatus
	if !s.Enabled() || !s.ProviderAvailable() || scope.Storage != "firestore" {
		return out, ErrDetectiveUnavailable
	}
	repo, service, owner, p, err := s.owner(ctx, actor, scope)
	if err != nil {
		return out, err
	}
	digest := sessionClientDigest(scope, actor, request)
	accepted, err := owner.ResolveOperation(ctx, p, request.OpID)
	if err == nil {
		if accepted.ClientRequestDigest != digest || accepted.Identity.NativeOperationID != sessionNativeOperationID(scope, actor, request.OpID) {
			return out, sessioncontext.ErrConflict
		}
		return s.dispatchAccepted(ctx, actor, scope, request.OpID, repo, owner, p, accepted)
	}
	if !errors.Is(err, sessioncontext.ErrNotFound) {
		return out, err
	}
	if err := s.options.AuthorizeContent(ctx, actor, scope, &request.Scope); err != nil {
		return out, err
	}
	snapshot, err := service.GetSnapshot(ctx, p, request.SessionID)
	if err != nil {
		return out, err
	}
	pin, caseSnapshot, binding, err := s.options.Detective.captureSessionPin(ctx, actor, scope, request, snapshot, repo.NativeNamespace())
	if err != nil {
		return out, err
	}
	command := sessioncontext.PinDetectiveInputCommand{OpID: request.OpID, ClientRequestDigest: digest, SessionID: request.SessionID, InputSnapshotID: pin.Reference.InputSnapshotID, RunID: sessionRunID(scope, actor, request.OpID), ExpectedVersion: request.ExpectedVersion, ExpectedContextSetID: request.ExpectedContextSetID, Scope: request.Scope, Attachments: request.Attachments, Pin: pin, Case: caseSnapshot, NativeBinding: binding}
	if _, err = service.PinDetectiveInput(ctx, p, command); err != nil {
		return out, err
	}
	accepted, _ = owner.ResolveOperation(ctx, p, request.OpID)
	return s.dispatchAccepted(ctx, actor, scope, request.OpID, repo, owner, p, accepted)
}

func (s *HostedSessionDetectiveService) dispatchAccepted(ctx context.Context, actor string, scope SessionOperationScope, op string, repo *sessioncontext.DALRepository, owner *sessioncontext.DetectiveOwner, p sessioncontext.Principal, accepted sessioncontext.AcceptedDetectiveOperation) (SessionDetectiveStatus, error) {
	status, _ := owner.ReadStatus(ctx, p, accepted.Identity)
	if status.State != "accepted" {
		return s.Status(ctx, actor, scope, op, true)
	}
	fence, pinned, _, _ := owner.ClaimDispatchOnce(ctx, p, accepted.Identity)
	_ = owner.CheckFence(ctx, p, fence)
	execution := &sessionNativeExecution{repo: repo, owner: owner, principal: p, fence: fence, pin: pinned}
	action := execution.action()
	_, err := s.options.Detective.Action(ctx, actor, action)
	// Native failures may leave durable accepted/produced state. Recovery only
	// observes that exact identity; it never reacquires a source execution claim.
	if err != nil {
		status, _ := s.Status(ctx, actor, scope, op, true)
		return status, err
	}
	return s.Status(ctx, actor, scope, op, true)
}

func sessionRunID(scope SessionOperationScope, actor, op string) string {
	return "run-" + sessionNativeOperationID(scope, actor, op)[8:]
}
func sortSessionAttachments(refs []sessioncontext.EntryRef) {
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].EntryID == refs[j].EntryID {
			return refs[i].RevisionID < refs[j].RevisionID
		}
		return refs[i].EntryID < refs[j].EntryID
	})
}

// Keep binding comparators typed so a forged same-generation native operation
// cannot borrow another session's finalization fence.

// AuthoringService uses the same native owner/repository as evidence capture,
// but gives HTTP authoring no executor authority. Content is reauthorized by
// the configured current-authority delegate on every operation.
func (s *HostedSessionDetectiveService) AuthoringService(ctx context.Context, actor string, scope SessionOperationScope) (*sessioncontext.Service, sessioncontext.Principal, error) {
	if err := s.RequireActiveAccount(ctx, actor); err != nil {
		return nil, sessioncontext.Principal{}, err
	}
	repo, err := s.options.Detective.project.GuardedSessionRepository(s.options.Mounted, scope, actor)
	if err != nil {
		return nil, sessioncontext.Principal{}, err
	}
	n := repo.NativeNamespace()
	principal := sessioncontext.Principal{Actor: actor, DatabaseID: n.DatabaseID, ProjectID: n.ProjectID}
	// Native repository identity and nonnil authorizer are established above.
	service, _ := sessioncontext.NewNativePinService(repo, func(ctx context.Context, access sessioncontext.Access) error {
		if access.Principal != principal {
			return sessioncontext.ErrForbidden
		}
		if err := s.RequireActiveAccount(ctx, actor); err != nil {
			return err
		}
		return s.options.AuthorizeContent(ctx, actor, scope, access.Scope)
	})
	return service, principal, nil
}
