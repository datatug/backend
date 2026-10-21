package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"reflect"
	"strings"
	"time"
)

// GitHubEnvironmentRepository binds one freshly authorized immutable repository.
// ProofCursor retains a resumable traversal frontier; a bounded batch cannot
// permanently turn an unresolved operation into a failed operation.
type GitHubEnvironmentRepository interface {
	Scope() GitHubCreateRepositoryScope
	VerifyEnvironmentProjectIdentity(context.Context, dto.EnvironmentScope, string, string) error
	ReadEnvironmentState(context.Context, string, dto.EnvironmentScope, string) (*dto.EnvironmentState, error)
	PrepareEnvironment(context.Context, string, dto.EnvironmentScope, string, string, string, []string, dto.EnvironmentOperationResult) (*GitHubQuerySavePlan, *dto.EnvironmentOperationResult, error)
	CreateEnvironmentCommit(context.Context, string, string, string, *GitHubQuerySavePlan) (string, error)
	FindEnvironmentCommit(context.Context, string, string, string, *GitHubQuerySavePlan, string) (string, string, error)
}

func BuildGitHubEnvironmentState(actor string, scope dto.EnvironmentScope, head string, saved []string, envs []dto.EnvironmentBrief, write bool) (*dto.EnvironmentState, error) {
	meta := &models4datatug.SharedEnvironmentMetadata{EnvironmentOrder: saved}
	state, err := hostedEnvironmentState(actor, scope, meta, envs, write)
	if err == nil {
		state.Revision = "environment-revision/1:" + environmentDigest([]any{scope, head, saved, envs})
	}
	return state, err
}
func (s *SharedProjectService) MutateGitHubEnvironment(ctx context.Context, actor string, request dto.EnvironmentMutation, kind, name string, order []string, repo GitHubEnvironmentRepository) (*dto.EnvironmentOperationResult, error) {
	scope := request.Scope
	if repo == nil || scope.RepositoryID == nil || scope.Owner == nil || scope.Repository == nil || scope.Folder == nil || scope.ResolvedBranch == nil || scope.AuthorityID != "datatug-cloud:github/1" || request.IfRevision == "" {
		return nil, ErrEnvironmentInvalid
	}
	bound := repo.Scope()
	if bound.ActorID != actor || bound.Permission != "write" || bound.RepositoryID != *scope.RepositoryID || !strings.EqualFold(bound.Owner, *scope.Owner) || !strings.EqualFold(bound.Name, *scope.Repository) {
		return nil, ErrSharedProjectUnauthorized
	}
	binding := EnvironmentScopeBinding(actor, scope)
	if !environmentOperationID.MatchString(request.OperationID) || !strings.HasPrefix(request.OperationID, binding+".") {
		return nil, ErrEnvironmentOperationConflict
	}
	access, err := s.AuthorizeGitHubProjectWrite(ctx, actor, *scope.RepositoryID, *scope.Owner, *scope.Repository, *scope.Folder)
	if err != nil {
		return nil, err
	}
	digest := environmentDigest([]any{kind, scope, request.IfRevision, name, order, request.OperationID})
	opRecord, op := models4datatug.NewEnvironmentOperationRecord(actor, request.OperationID)
	if err = s.db.Get(ctx, opRecord); err != nil && !record.IsNotFound(err) {
		return nil, err
	}
	var plan *GitHubQuerySavePlan
	if !opRecord.Exists() {
		state, err := repo.ReadEnvironmentState(ctx, actor, scope, "")
		if err != nil {
			return nil, err
		}
		if state.Revision != request.IfRevision {
			return nil, ErrEnvironmentConflict
		}
		at := s.now().UTC()
		result := dto.EnvironmentOperationResult{OperationID: request.OperationID, Kind: kind, PayloadDigest: digest, AcceptedAt: at.Format(time.RFC3339Nano), ReplayUntil: at.Add(7 * 24 * time.Hour).Format(time.RFC3339Nano), Status: "pending"}
		if kind == "create-environment" {
			name = strings.TrimSpace(name)
			if models4datatug.ValidateSharedProjectTitle(name) != nil {
				return nil, ErrEnvironmentInvalid
			}
			for _, env := range state.Environments {
				if env.Title == name {
					return nil, ErrEnvironmentDuplicate
				}
			}
			result.EnvironmentID, err = environmentNewID(name, state.Environments)
			if err != nil {
				return nil, err
			}
		} else {
			result.EnvironmentOrder = order
		}
		var prepared *dto.EnvironmentOperationResult
		plan, prepared, err = repo.PrepareEnvironment(ctx, actor, scope, request.IfRevision, kind, name, order, result)
		if err != nil {
			return nil, err
		}
		if err = repo.VerifyEnvironmentProjectIdentity(ctx, scope, plan.Response.BranchHead, access.SharedProjectID); err != nil {
			return nil, err
		}
		result = *prepared
		*op = models4datatug.EnvironmentOperation{Version: 1, ActorID: actor, Scope: scope, Binding: binding, Result: result, ExpectedHead: plan.Response.BranchHead, Changes: map[string][]byte{}, ExpectedTree: plan.ExpectedTree}
		for _, change := range plan.Changes {
			op.Changes[change.Path] = change.Content
		}
	}
	intended := *op
	err = s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := s.verifyGitHubQueryCandidateGrant(ctx, tx, access, actor, *scope.RepositoryID, *scope.Folder, s.now().UTC()); err != nil {
			return err
		}
		r, current := models4datatug.NewEnvironmentOperationRecord(actor, request.OperationID)
		if err := tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
			return err
		}
		if r.Exists() {
			if current.Binding != binding || current.Result.PayloadDigest != digest || !reflect.DeepEqual(current.Scope, scope) {
				return ErrEnvironmentOperationConflict
			}
			*op = *current
			return nil
		}
		*current = intended
		return tx.Insert(ctx, r)
	})
	if err != nil {
		return nil, err
	}
	until, err := time.Parse(time.RFC3339Nano, op.Result.ReplayUntil)
	if err != nil {
		return nil, ErrEnvironmentUncertain
	}
	if !s.now().Before(until) {
		return nil, ErrEnvironmentExpired
	}
	if op.CommittedHead != "" {
		return &op.Result, nil
	}
	plan = &GitHubQuerySavePlan{ExpectedTree: op.ExpectedTree}
	for p, b := range op.Changes {
		plan.Changes = append(plan.Changes, GitHubQueryFileChange{Path: p, Content: b})
	}
	marker := environmentDigest(request.OperationID)
	commit, cursor, err := repo.FindEnvironmentCommit(ctx, *scope.ResolvedBranch, op.ExpectedHead, marker, plan, op.ProofCursor)
	if err != nil {
		return nil, ErrEnvironmentUncertain
	}
	if commit == "" && cursor == "" {
		if _, err = s.AuthorizeGitHubProjectWrite(ctx, actor, *scope.RepositoryID, *scope.Owner, *scope.Repository, *scope.Folder); err != nil {
			return nil, err
		}
		commit, err = repo.CreateEnvironmentCommit(ctx, *scope.ResolvedBranch, op.ExpectedHead, marker, plan)
		if err != nil {
			return nil, ErrEnvironmentUncertain
		}
	}
	err = s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := s.verifyGitHubQueryCandidateGrant(ctx, tx, access, actor, *scope.RepositoryID, *scope.Folder, s.now().UTC()); err != nil {
			return err
		}
		r, current := models4datatug.NewEnvironmentOperationRecord(actor, request.OperationID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if current.Binding != binding || current.Result.PayloadDigest != digest {
			return ErrEnvironmentOperationConflict
		}
		current.ProofCursor = cursor
		if commit != "" {
			current.CommittedHead = commit
			current.Result.Status = "committed"
		}
		*op = *current
		return tx.Set(ctx, r)
	})
	if err != nil {
		return nil, ErrEnvironmentUncertain
	}
	if op.CommittedHead == "" {
		return nil, ErrEnvironmentUncertain
	}
	return &op.Result, nil
}
func EnvironmentOperationMarker(result dto.EnvironmentOperationResult, binding string) []byte {
	b, _ := json.Marshal(struct {
		Binding string                         `json:"scopeBinding"`
		Result  dto.EnvironmentOperationResult `json:"result"`
	}{binding, result})
	return b
}
func (s *SharedProjectService) GitHubEnvironmentOperationStatus(ctx context.Context, actor string, request dto.EnvironmentOperationStatusRequest) (*dto.EnvironmentOperationResult, error) {
	scope := request.Scope
	if scope.RepositoryID == nil || scope.Owner == nil || scope.Repository == nil || scope.Folder == nil {
		return nil, ErrEnvironmentInvalid
	}
	if _, err := s.ResolveGitHubProject(ctx, actor, *scope.RepositoryID, *scope.Owner, *scope.Repository, *scope.Folder); err != nil {
		return nil, err
	}
	binding := EnvironmentScopeBinding(actor, scope)
	if !environmentOperationID.MatchString(request.OperationID) || !strings.HasPrefix(request.OperationID, binding+".") {
		return nil, ErrEnvironmentOperationConflict
	}
	r, op := models4datatug.NewEnvironmentOperationRecord(actor, request.OperationID)
	if err := s.db.Get(ctx, r); err != nil {
		return nil, err
	}
	if op.ActorID != actor || op.Binding != binding || !reflect.DeepEqual(op.Scope, scope) {
		return nil, ErrEnvironmentOperationConflict
	}
	result := op.Result
	until, err := time.Parse(time.RFC3339Nano, result.ReplayUntil)
	if err != nil {
		return nil, ErrEnvironmentUncertain
	}
	if !s.now().Before(until) {
		result.Status = "expired"
	}
	return &result, nil
}

// ReconcileGitHubEnvironmentStatus proves an already intended effect; it never
// starts a provider write and remains available to a currently authorized reader.
func (s *SharedProjectService) ReconcileGitHubEnvironmentStatus(ctx context.Context, actor string, request dto.EnvironmentOperationStatusRequest, repo GitHubEnvironmentRepository) (*dto.EnvironmentOperationResult, error) {
	if repo == nil || request.Scope.RepositoryID == nil || request.Scope.Owner == nil || request.Scope.Repository == nil || request.Scope.ResolvedBranch == nil {
		return nil, ErrEnvironmentInvalid
	}
	bound := repo.Scope()
	if bound.ActorID != actor || bound.RepositoryID != *request.Scope.RepositoryID || !strings.EqualFold(bound.Owner, *request.Scope.Owner) || !strings.EqualFold(bound.Name, *request.Scope.Repository) {
		return nil, ErrSharedProjectUnauthorized
	}
	result, err := s.GitHubEnvironmentOperationStatus(ctx, actor, request)
	if err != nil || result.Status == "committed" || result.Status == "expired" {
		return result, err
	}
	r, op := models4datatug.NewEnvironmentOperationRecord(actor, request.OperationID)
	if err = s.db.Get(ctx, r); err != nil {
		return nil, err
	}
	plan := &GitHubQuerySavePlan{ExpectedTree: op.ExpectedTree}
	for p, b := range op.Changes {
		plan.Changes = append(plan.Changes, GitHubQueryFileChange{Path: p, Content: b})
	}
	commit, cursor, err := repo.FindEnvironmentCommit(ctx, *op.Scope.ResolvedBranch, op.ExpectedHead, environmentDigest(request.OperationID), plan, op.ProofCursor)
	if err != nil {
		result.Status = "unresolved"
		return result, nil
	}
	err = s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, current := models4datatug.NewEnvironmentOperationRecord(actor, request.OperationID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if current.Binding != op.Binding || current.Result.PayloadDigest != op.Result.PayloadDigest {
			return ErrEnvironmentOperationConflict
		}
		current.ProofCursor = cursor
		if commit != "" {
			current.CommittedHead = commit
			current.Result.Status = "committed"
		}
		*result = current.Result
		return tx.Set(ctx, r)
	})
	return result, err
}
