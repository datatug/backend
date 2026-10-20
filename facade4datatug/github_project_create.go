package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/sneat-co/sneat-go-core/facade"
)

var (
	ErrGitHubProjectConflict              = errors.New("GitHub project create conflict")
	ErrGitHubOutcomeUncertain             = errors.New("GitHub project create outcome uncertain")
	ErrGitHubSetupFilesMismatch           = errors.New("GitHub setup files do not match the approved project")
	ErrGitHubSetupVerificationUnavailable = errors.New("GitHub setup verification is temporarily unavailable")
	ErrGitHubProjectInvalid               = errors.New("invalid GitHub project create command")
	gitHubCommitOID                       = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
)

// GitHubCreateRepository is implemented by a per-request, actor-bound adapter
// around githubauth4datatug.AuthorizedGitHubRepository. Its methods never
// expose OAuth or installation tokens to this module or to a caller.
type GitHubCreateRepository interface {
	Scope() GitHubCreateRepositoryScope
	CurrentHead(context.Context, string) (string, error)
	EnsureFolderEmpty(context.Context, string, string) error
	CreateFilesCommit(context.Context, string, string, string, map[string][]byte) (string, error)
	FindCommitByMarker(context.Context, string, string, string, map[string][]byte) (string, error)
}

// GitHubSetupPullRequestRepository is the production setup flow. It creates
// an operation-bound branch and PR without modifying the selected base branch.
type GitHubSetupPullRequestRepository interface {
	RequiresWorkflowMutation(context.Context, string, string, string) (bool, error)
	CreateSetupPullRequest(context.Context, GitHubCreateRepositoryScope, string, string, string, string, bool, map[string][]byte) (models4datatug.GitHubProjectSetupPR, map[string][]byte, error)
	ReadSetupPullRequest(context.Context, models4datatug.GitHubProjectSetupPR) (string, bool, string, error)
	VerifySetupFiles(context.Context, string, map[string][]byte) error
}

type GitHubSetupRepairRepository interface {
	VerifySetupFilesOnBranch(context.Context, string, string, map[string][]byte) (string, error)
}

type GitHubCreateRepositoryScope struct {
	ActorID, Owner, Name, Permission string
	RepositoryID                     int64
}

type GitHubProjectCreateCommand struct {
	ActorID, SpaceID, OperationID, Title string
	BillingIntent                        SharedProjectBillingIntent
	Source                               models4datatug.GitHubCreateSource
	ReadSource                           func(context.Context) (map[string][]byte, error)
}

func (c GitHubProjectCreateCommand) Validate() error {
	if (SharedProjectCreateCommand{ActorID: c.ActorID, SpaceID: c.SpaceID, CommandID: c.OperationID, Title: c.Title, BillingIntent: c.BillingIntent}).Validate() != nil || c.Source.Binding.Validate() != nil || !gitHubCommitOID.MatchString(c.Source.ExpectedHead) || !c.validSource() {
		return ErrGitHubProjectInvalid
	}
	if template4datatug.ValidateFolder(c.Source.Binding.Folder) != nil {
		return ErrGitHubProjectInvalid
	}
	return nil
}

type GitHubProjectCreateResult struct {
	OperationID     string                               `json:"operationID"`
	ID              string                               `json:"id"`
	Storage         string                               `json:"storage"`
	Project         string                               `json:"project"`
	SpaceID         string                               `json:"spaceID"`
	SharedProjectID string                               `json:"sharedProjectID"`
	Branch          string                               `json:"branch"`
	BranchHead      string                               `json:"branchHead"`
	Revision        string                               `json:"revision"`
	TemplateID      string                               `json:"templateID"`
	TemplateCommit  string                               `json:"templateCommit"`
	Status          string                               `json:"status"`
	SetupPR         *models4datatug.GitHubProjectSetupPR `json:"setupPR,omitempty"`
}

type githubCreateReservation struct {
	projectID string
	createdAt time.Time
	readyHead string
	setupPR   *models4datatug.GitHubProjectSetupPR
	status    string
}

// CreateGitHubProject reserves paid shared-project capacity and owner linkage
// before provider mutation, then commits the exact pinned files with a branch
// head precondition. A failed/unknown provider result leaves the hidden intent
// and quota reserved for safe same-operation recovery; it never creates a
// second commit or silently frees capacity.
func (s *SharedProjectService) CreateGitHubProject(ctx context.Context, command GitHubProjectCreateCommand, repo GitHubCreateRepository) (GitHubProjectCreateResult, error) {
	var zero GitHubProjectCreateResult
	if s == nil || (s.paid == nil && s.business == nil) || s.ownerLinks == nil || sharedProjectPortAbsent(repo) || command.Validate() != nil {
		return zero, ErrGitHubProjectInvalid
	}
	scope := repo.Scope()
	binding := command.Source.Binding
	if scope.ActorID != command.ActorID || scope.Permission != "write" || scope.RepositoryID != binding.RepositoryID || !strings.EqualFold(scope.Owner, binding.Owner) || !strings.EqualFold(scope.Name, binding.Name) {
		return zero, ErrSharedProjectUnauthorized
	}
	// A read-only preflight avoids a quota reservation for an already occupied
	// folder. A CAS at the provider still fences races after this observation.
	operationRecord, prior := models4datatug.NewGitHubProjectCreateOperationRecord(command.ActorID, command.OperationID)
	readErr := s.db.Get(ctx, operationRecord)
	if readErr != nil && !record.IsNotFound(readErr) {
		return zero, WrapGitHubProjectCreateError("operation_read", readErr)
	}
	if record.IsNotFound(readErr) {
		head, err := repo.CurrentHead(ctx, binding.Branch)
		if err != nil {
			return zero, WrapGitHubProjectCreateError("destination_head", err)
		}
		if head != command.Source.ExpectedHead {
			return zero, ErrGitHubProjectConflict
		}
		if err := repo.EnsureFolderEmpty(ctx, head, binding.Folder); err != nil {
			return zero, WrapGitHubProjectCreateError("destination_folder", err)
		}
	} else if prior.ActorID != command.ActorID || prior.OperationID != command.OperationID {
		return zero, ErrGitHubProjectConflict
	}
	sharedBinding, err := s.resolveSharedProjectCreateBinding(ctx, command.ActorID, command.SpaceID, command.OperationID, command.Title, command.BillingIntent)
	if err != nil {
		return zero, WrapGitHubProjectCreateError("service_binding", err)
	}
	digest := models4datatug.GitHubSharedProjectCreateDigest(command.ActorID, command.SpaceID, command.OperationID, command.Title, sharedBinding.PayerID, sharedBinding.Mode, sharedBinding.Product, command.Source)
	if readErr == nil && prior.Match(command.ActorID, command.OperationID, command.SpaceID, digest) != nil {
		return zero, ErrGitHubProjectConflict
	}
	createBinding := SharedProjectCreateBinding{
		ActorID: command.ActorID, SpaceID: command.SpaceID, CommandID: command.OperationID, RequestDigest: digest,
		PayerID: sharedBinding.PayerID, Mode: sharedBinding.Mode, Product: sharedBinding.Product,
	}
	var activationCtx facade.ContextWithUser
	if s.activation != nil {
		var ok bool
		activationCtx, ok = ctx.(facade.ContextWithUser)
		if !ok || sharedProjectPortAbsent(activationCtx) {
			return zero, ErrSharedProjectUnauthorized
		}
		if !isBusinessProjectBinding(createBinding) {
			if err := s.EnsureProtectedProjectQuotaForCreate(activationCtx, createBinding); err != nil {
				return zero, WrapGitHubProjectCreateError("quota_prepare", err)
			}
		}
	}
	prepared, observedAt, preparedActivationCtx, err := s.prepareCreateAuthority(ctx, createBinding)
	if err != nil {
		return zero, WrapGitHubProjectCreateError("prepare_authority", err)
	}
	if activationCtx == nil {
		activationCtx = preparedActivationCtx
	}
	if err := s.ensureBusinessCreateEvidence(ctx, createBinding, prepared, observedAt, activationCtx); err != nil {
		return zero, err
	}
	// Materialize the source only after destination scope, payer and prepared
	// creation authority pass. Replays still reauthorize the source each attempt.
	if command.Source.Project != nil {
		sourceFiles, err := command.ReadSource(ctx)
		if err != nil {
			return zero, WrapGitHubProjectCreateError("source_read", err)
		}
		command.ReadSource = func(context.Context) (map[string][]byte, error) {
			copyFiles := make(map[string][]byte, len(sourceFiles))
			for name, content := range sourceFiles {
				copyFiles[name] = append([]byte(nil), content...)
			}
			return copyFiles, nil
		}
	}
	if _, usesSetupPR := repo.(GitHubSetupPullRequestRepository); usesSetupPR {
		// Bound the future Firestore proof record before paid capacity is
		// reserved. Use a maximum-length valid ID so actual materialization
		// cannot exceed this estimate because of the generated project ID.
		preflight, err := command.cloneFiles(ctx, strings.Repeat("p", 64), observedAt)
		if err != nil {
			return zero, WrapGitHubProjectCreateError("source_preflight", err)
		}
		size := 0
		for _, content := range preflight {
			size += len(content)
		}
		if size > 500*1024 {
			return zero, ErrGitHubProjectInvalid
		}
	}
	reserved, err := s.reserveGitHubCreate(ctx, activationCtx, command, createBinding, prepared, observedAt)
	if err != nil {
		return zero, WrapGitHubProjectCreateError("reservation", err)
	}
	if reserved.readyHead != "" {
		return githubCreateResult(command, reserved.projectID, reserved.readyHead), nil
	}
	if reserved.setupPR != nil && reserved.status == models4datatug.GitHubProjectClosedUnmerged {
		result := githubCreatePendingResult(command, reserved.projectID, *reserved.setupPR)
		result.Status = models4datatug.GitHubProjectClosedUnmerged
		return result, nil
	}
	files, err := command.cloneFiles(ctx, reserved.projectID, reserved.createdAt)
	if err != nil {
		return zero, WrapGitHubProjectCreateError("source_materialize", err)
	}
	marker := githubCreateMarker(command.ActorID, command.OperationID, digest)
	if prRepo, ok := repo.(GitHubSetupPullRequestRepository); ok {
		if reserved.setupPR != nil {
			return githubCreatePendingResult(command, reserved.projectID, *reserved.setupPR), nil
		}
		setupPR, setupFiles, err := prRepo.CreateSetupPullRequest(ctx, scope, binding.Branch, command.Source.ExpectedHead, command.OperationID, marker, command.Source.CIEnabled, files)
		if err != nil {
			return zero, ClassifyGitHubProjectCreateError("setup_pull_request", ErrGitHubOutcomeUncertain, err)
		}
		if setupPR.Validate() != nil || setupPR.RepositoryID != binding.RepositoryID {
			return zero, WrapGitHubProjectCreateError("setup_validation", ErrGitHubOutcomeUncertain)
		}
		if err := s.markGitHubCreatePending(ctx, command, createBinding, reserved.projectID, setupPR, setupFiles); err != nil {
			return zero, ClassifyGitHubProjectCreateError("setup_record", ErrGitHubOutcomeUncertain, err)
		}
		return githubCreatePendingResult(command, reserved.projectID, setupPR), nil
	}
	committedHead, err := repo.FindCommitByMarker(ctx, binding.Branch, command.Source.ExpectedHead, marker, files)
	if err != nil {
		return zero, ClassifyGitHubProjectCreateError("commit_lookup", ErrGitHubOutcomeUncertain, err)
	}
	if committedHead == "" {
		head, err := repo.CurrentHead(ctx, binding.Branch)
		if err != nil || head != command.Source.ExpectedHead {
			return zero, ClassifyGitHubProjectCreateError("commit_head", ErrGitHubOutcomeUncertain, err)
		}
		committedHead, err = repo.CreateFilesCommit(ctx, binding.Branch, command.Source.ExpectedHead, "Create DataTug project; DataTug-Operation: "+marker, files)
		if err != nil {
			// The provider can commit and lose the response. Recover only a
			// verified marker in bounded ancestry of the selected branch.
			var recoverErr error
			committedHead, recoverErr = repo.FindCommitByMarker(ctx, binding.Branch, command.Source.ExpectedHead, marker, files)
			if committedHead == "" {
				return zero, ClassifyGitHubProjectCreateError("commit_recovery", ErrGitHubOutcomeUncertain, errors.Join(err, recoverErr))
			}
		}
	}
	if !gitHubCommitOID.MatchString(committedHead) || committedHead == command.Source.ExpectedHead {
		return zero, WrapGitHubProjectCreateError("commit_validation", ErrGitHubOutcomeUncertain)
	}
	if err := s.finishGitHubCreate(ctx, command, createBinding, reserved.projectID, committedHead); err != nil {
		return zero, WrapGitHubProjectCreateError("finalize", err)
	}
	return githubCreateResult(command, reserved.projectID, committedHead), nil
}

func githubCreatePendingResult(c GitHubProjectCreateCommand, projectID string, setupPR models4datatug.GitHubProjectSetupPR) GitHubProjectCreateResult {
	result := githubCreateResult(c, projectID, setupPR.Commit)
	result.Status = models4datatug.GitHubProjectPendingMerge
	result.SetupPR = &setupPR
	return result
}

func githubCreateMarker(actorID, operationID, digest string) string {
	b, _ := json.Marshal([4]string{"github-project-create/1", actorID, operationID, digest})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func githubSetupFilesDigest(files map[string][]byte) string {
	if len(files) == 0 {
		return ""
	}
	data, err := json.Marshal(files)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func githubCreateResult(c GitHubProjectCreateCommand, projectID, committedHead string) GitHubProjectCreateResult {
	externalID := models4datatug.NewGithubProjectID(c.Source.Binding.Owner, c.Source.Binding.Name, c.Source.Binding.Folder)
	return GitHubProjectCreateResult{
		OperationID: c.OperationID,
		ID:          externalID, Storage: models4datatug.GithubStoreID, Project: externalID, SpaceID: c.SpaceID,
		SharedProjectID: projectID, Branch: c.Source.Binding.Branch, BranchHead: committedHead,
		Revision: committedHead, TemplateID: c.Source.TemplateID, TemplateCommit: c.Source.TemplateCommit,
		Status: models4datatug.GitHubProjectReady,
	}
}

func (s *SharedProjectService) reserveGitHubCreate(ctx context.Context, activationCtx facade.ContextWithUser, command GitHubProjectCreateCommand, binding SharedProjectCreateBinding, prepared PreparedSharedProjectCreate, observedAt time.Time) (githubCreateReservation, error) {
	var result githubCreateReservation
	newID, idErr := s.ids.NewID(ctx)
	if idErr == nil && models4datatug.ValidateSharedProjectIdentifier(newID) != nil {
		idErr = ErrSharedProjectUnavailable
	}
	err := s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := s.validatePreparedCreateInTransaction(txCtx, tx, binding, prepared, observedAt); err != nil {
			return err
		}
		var err error
		paidAt := s.now().UTC()
		if paidAt.IsZero() || paidAt.Before(observedAt) {
			return ErrSharedProjectUnauthorized
		}
		var admission *projectAdmissionState
		var businessAccess *SpaceServiceAccess
		if !isBusinessProjectBinding(binding) {
			admission, err = s.readPaidAdmission(txCtx, tx, binding, paidAt)
			if err != nil {
				return err
			}
		} else {
			access, err := s.business.ReadCurrent(txCtx, tx, binding.SpaceID)
			if err != nil {
				return WrapGitHubProjectCreateError("current_service", err)
			}
			businessAccess = &access
		}
		opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord(command.ActorID, command.OperationID)
		if err := tx.Get(txCtx, opRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		queryOperationRecord, _ := models4datatug.NewGitHubQueryOperationRecord(command.ActorID, command.OperationID)
		if err := tx.Get(txCtx, queryOperationRecord); err == nil {
			return ErrGitHubProjectConflict
		} else if !record.IsNotFound(err) {
			return err
		}
		if opRecord.Exists() {
			if op.Match(command.ActorID, command.OperationID, command.SpaceID, binding.RequestDigest) != nil || op.Binding != command.Source.Binding || op.ExpectedHead != command.Source.ExpectedHead || op.TemplateID != command.Source.TemplateID || op.TemplateCommit != command.Source.TemplateCommit {
				return ErrGitHubProjectConflict
			}
			if admission != nil {
				if err := admission.verifyReplay(txCtx, tx, binding, op.ProjectID); err != nil {
					return err
				}
			} else if err := verifyBusinessProjectAdmissionReplay(txCtx, tx, binding, op.ProjectID); err != nil {
				return err
			}
			if businessAccess != nil {
				if err := s.verifyProjectOwnerReplay(txCtx, tx, binding, op.ProjectID, func() models4datatug.ProjectOwnerContactProof {
					r, value := models4datatug.NewProjectAdmissionRecord(binding.SpaceID, op.ProjectID)
					if err := tx.Get(txCtx, r); err != nil {
						return models4datatug.ProjectOwnerContactProof{}
					}
					return value.OwnerContact
				}()); err != nil {
					return err
				}
			}
			rr, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(command.SpaceID, command.OperationID)
			if err := tx.Get(txCtx, rr); err != nil || receipt.Validate() != nil || receipt.Version != 2 || receipt.RequestDigest != binding.RequestDigest || receipt.ProjectID != op.ProjectID || receipt.GitHub == nil || !reflect.DeepEqual(*receipt.GitHub, command.Source) {
				return ErrGitHubProjectConflict
			}
			pr, project := models4datatug.NewSharedLinkedProjectRecord(command.SpaceID, op.ProjectID)
			if err := tx.Get(txCtx, pr); err != nil || project.GitHub == nil || *project.GitHub != command.Source.Binding || project.Storage != models4datatug.GithubStoreID || project.Status != op.Status || project.Access != models4datatug.AccessProtected {
				return ErrGitHubProjectConflict
			}
			lr, locator := models4datatug.NewGitHubProjectLocatorRecord(op.Binding.RepositoryID, op.Binding.Folder)
			if err := tx.Get(txCtx, lr); err != nil || locator.Validate() != nil || locator.SpaceID != command.SpaceID || locator.ProjectID != op.ProjectID || locator.Status != op.Status {
				return ErrGitHubProjectConflict
			}
			if err := s.applyExplicitCreateActivation(activationCtx, txCtx, tx, binding, observedAt); err != nil {
				return err
			}
			result = githubCreateReservation{projectID: op.ProjectID, createdAt: op.CreatedAt, readyHead: op.CommittedHead, status: op.Status}
			if op.SetupPR.Validate() == nil {
				setup := op.SetupPR
				result.setupPR = &setup
			}
			return nil
		}
		if idErr != nil {
			return fmt.Errorf("generate GitHub project ID: %w", idErr)
		}
		locatorRecord, locator := models4datatug.NewGitHubProjectLocatorRecord(command.Source.Binding.RepositoryID, command.Source.Binding.Folder)
		if err := tx.Get(txCtx, locatorRecord); err == nil {
			return ErrGitHubProjectConflict
		} else if !record.IsNotFound(err) {
			return err
		}
		receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(command.SpaceID, command.OperationID)
		if err := tx.Get(txCtx, receiptRecord); err == nil {
			return ErrGitHubProjectConflict
		} else if !record.IsNotFound(err) {
			return err
		}
		if admission != nil {
			if err := admission.readNewAllocation(txCtx, tx, binding, newID); err != nil {
				return err
			}
		} else if err := readNewBusinessProjectAllocation(txCtx, tx, binding, newID); err != nil {
			return err
		}
		ownerPlan, err := s.prepareProjectOwnerLink(txCtx, tx, binding, newID, observedAt)
		if err != nil {
			return err
		}
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(command.SpaceID, newID)
		project.WithRelatedAndIDs = ownerPlan.graph
		project.Title = command.Title
		project.Access = models4datatug.AccessProtected
		project.Created = &models4datatug.Created{At: observedAt}
		project.Storage = models4datatug.GithubStoreID
		project.Status = models4datatug.GitHubProjectInitializing
		project.GitHub = &command.Source.Binding
		*receipt = models4datatug.SharedProjectCreateReceipt{
			Version: 2, ActorID: command.ActorID, SpaceID: command.SpaceID, CommandID: command.OperationID,
			Title: command.Title, RequestDigest: binding.RequestDigest, ProjectID: newID, CreatedAt: observedAt,
			PayerID: binding.PayerID, Mode: binding.Mode, Product: binding.Product, OwnerContact: ownerPlan.proof,
			GitHub: &command.Source,
		}
		*locator = models4datatug.GitHubProjectLocator{
			Version: 1, RepositoryID: command.Source.Binding.RepositoryID, Folder: command.Source.Binding.Folder,
			SpaceID: command.SpaceID, ProjectID: newID, Status: models4datatug.GitHubProjectInitializing, CreatedAt: observedAt,
		}
		*op = models4datatug.GitHubProjectCreateOperation{
			Version: 1, ActorID: command.ActorID, OperationID: command.OperationID, SpaceID: command.SpaceID,
			ProjectID: newID, RequestDigest: binding.RequestDigest, Binding: command.Source.Binding,
			ExpectedHead: command.Source.ExpectedHead, TemplateID: command.Source.TemplateID,
			TemplateCommit: command.Source.TemplateCommit, Status: models4datatug.GitHubProjectInitializing, CreatedAt: observedAt,
		}
		if businessAccess != nil {
			if err := verifyBusinessProjectAccessAt(*businessAccess, s.now().UTC()); err != nil {
				return err
			}
		}
		if err := s.applyExplicitCreateActivation(activationCtx, txCtx, tx, binding, observedAt); err != nil {
			return err
		}
		for _, item := range []record.Record{projectRecord, receiptRecord, locatorRecord, opRecord} {
			if err := tx.Insert(txCtx, item); err != nil {
				return err
			}
		}
		if admission != nil {
			if err := admission.writeAllocation(txCtx, tx, binding, newID, observedAt, ownerPlan.proof); err != nil {
				return err
			}
		} else if err := writeBusinessProjectAdmission(txCtx, tx, binding, newID, observedAt, ownerPlan.proof, *businessAccess); err != nil {
			return err
		}
		if err := ownerPlan.writeContact(txCtx, tx); err != nil {
			return err
		}
		result = githubCreateReservation{projectID: newID, createdAt: observedAt}
		return nil
	})
	return result, err
}

func (s *SharedProjectService) markGitHubCreatePending(ctx context.Context, command GitHubProjectCreateCommand, binding SharedProjectCreateBinding, projectID string, setupPR models4datatug.GitHubProjectSetupPR, setupFiles map[string][]byte) error {
	return s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord(command.ActorID, command.OperationID)
		if err := tx.Get(txCtx, opRecord); err != nil || op.Match(command.ActorID, command.OperationID, command.SpaceID, binding.RequestDigest) != nil || op.ProjectID != projectID {
			return fmt.Errorf("operation mismatch during finalization: %w", ErrGitHubProjectConflict)
		}
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(command.SpaceID, projectID)
		if err := tx.Get(txCtx, projectRecord); err != nil || project.Status != models4datatug.GitHubProjectInitializing {
			return fmt.Errorf("project mismatch during finalization: %w", ErrGitHubProjectConflict)
		}
		locatorRecord, locator := models4datatug.NewGitHubProjectLocatorRecord(command.Source.Binding.RepositoryID, command.Source.Binding.Folder)
		if err := tx.Get(txCtx, locatorRecord); err != nil || locator.Status != models4datatug.GitHubProjectInitializing {
			return fmt.Errorf("locator mismatch during finalization: %w", ErrGitHubProjectConflict)
		}
		if op.Status == models4datatug.GitHubProjectPendingMerge && op.SetupPR == setupPR {
			return nil
		}
		if op.Status != models4datatug.GitHubProjectInitializing || setupPR.Validate() != nil {
			return fmt.Errorf("receipt mismatch during finalization: %w", ErrGitHubProjectConflict)
		}
		proofOperation := *op
		proofOperation.SetupFiles, proofOperation.SetupPR = setupFiles, setupPR
		serialized, serializeErr := json.Marshal(proofOperation)
		if serializeErr != nil || len(serialized) > 768*1024 {
			return ErrGitHubProjectInvalid
		}
		setupDigest := githubSetupFilesDigest(setupFiles)
		if setupDigest == "" {
			return fmt.Errorf("admission mismatch during finalization: %w", ErrGitHubProjectConflict)
		}
		if err := tx.Update(txCtx, opRecord.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectPendingMerge), update.ByFieldPath([]string{"setupPR"}, setupPR), update.ByFieldPath([]string{"setupFiles"}, setupFiles), update.ByFieldPath([]string{"setupDigest"}, setupDigest)}); err != nil {
			return err
		}
		if err := tx.Update(txCtx, projectRecord.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectPendingMerge)}); err != nil {
			return err
		}
		return tx.Update(txCtx, locatorRecord.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectPendingMerge)})
	})
}

func (s *SharedProjectService) finishGitHubCreate(ctx context.Context, command GitHubProjectCreateCommand, binding SharedProjectCreateBinding, projectID, committedHead string) error {
	return s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord(command.ActorID, command.OperationID)
		if err := tx.Get(txCtx, opRecord); err != nil || op.Match(command.ActorID, command.OperationID, command.SpaceID, binding.RequestDigest) != nil || op.ProjectID != projectID {
			return fmt.Errorf("operation mismatch finalizing: %w", ErrGitHubProjectConflict)
		}
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(command.SpaceID, projectID)
		if err := tx.Get(txCtx, projectRecord); err != nil || project.GitHub == nil || *project.GitHub != command.Source.Binding || project.Storage != models4datatug.GithubStoreID {
			return fmt.Errorf("project mismatch finalizing: %w", ErrGitHubProjectConflict)
		}
		locatorRecord, locator := models4datatug.NewGitHubProjectLocatorRecord(command.Source.Binding.RepositoryID, command.Source.Binding.Folder)
		if err := tx.Get(txCtx, locatorRecord); err != nil || locator.Validate() != nil || locator.SpaceID != command.SpaceID || locator.ProjectID != projectID {
			return fmt.Errorf("locator mismatch finalizing: %w", ErrGitHubProjectConflict)
		}
		receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(command.SpaceID, command.OperationID)
		if err := tx.Get(txCtx, receiptRecord); err != nil || receipt.Validate() != nil || receipt.RequestDigest != binding.RequestDigest || receipt.ProjectID != projectID {
			return fmt.Errorf("receipt mismatch finalizing: %w", ErrGitHubProjectConflict)
		}
		admissionRecord, admission := models4datatug.NewProjectAdmissionRecord(command.SpaceID, projectID)
		if err := tx.Get(txCtx, admissionRecord); err != nil || admission.Validate() != nil || admission.RequestDigest != binding.RequestDigest || admission.ProjectID != projectID {
			return fmt.Errorf("admission mismatch finalizing: %w", ErrGitHubProjectConflict)
		}
		userIndexRecord, userIndex, indexExists, err := readProjectIndex(txCtx, tx, command.ActorID)
		if err != nil {
			return err
		}
		if op.Status == models4datatug.GitHubProjectReady {
			if op.CommittedHead != committedHead || project.Status != models4datatug.GitHubProjectReady || locator.Status != models4datatug.GitHubProjectReady {
				return ErrGitHubProjectConflict
			}
			return nil
		}
		stateMatches := op.Status == models4datatug.GitHubProjectInitializing && project.Status == models4datatug.GitHubProjectInitializing && locator.Status == models4datatug.GitHubProjectInitializing || (op.Status == models4datatug.GitHubProjectPendingMerge || op.Status == models4datatug.GitHubProjectNeedsReview) && project.Status == models4datatug.GitHubProjectPendingMerge && locator.Status == models4datatug.GitHubProjectPendingMerge
		if !stateMatches || op.CommittedHead != "" {
			return fmt.Errorf("final state mismatch op=%s project=%s locator=%s head=%q: %w", op.Status, project.Status, locator.Status, op.CommittedHead, ErrGitHubProjectConflict)
		}
		if err := tx.Update(txCtx, opRecord.Key(), []update.Update{
			update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectReady),
			update.ByFieldPath([]string{"committedHead"}, committedHead),
		}); err != nil {
			return err
		}
		if err := tx.Update(txCtx, projectRecord.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectReady)}); err != nil {
			return err
		}
		if err := tx.Update(txCtx, locatorRecord.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectReady)}); err != nil {
			return err
		}
		externalID := models4datatug.NewGithubProjectID(command.Source.Binding.Owner, command.Source.Binding.Name, command.Source.Binding.Folder)
		return writeProjectBrief(txCtx, tx, userIndexRecord, userIndex, indexExists,
			storeIndex{ID: models4datatug.GithubStoreID, Type: models4datatug.GithubStoreType, Title: models4datatug.GithubStoreTitle},
			externalID, &models4datatug.ProjectBrief{
				Title: command.Title, Access: models4datatug.AccessProtected, ProjectAPI: "cloud", Branch: command.Source.Binding.Branch,
			})
	})
}

// GitHubProjectCreateStageError keeps the original cause and public sentinels.
// Stage is technical context only: it never changes authorization or retry policy.
type GitHubProjectCreateStageError struct {
	Stage          string
	Cause          error
	classification error
}

func (e *GitHubProjectCreateStageError) Error() string               { return e.Stage + ": " + e.Cause.Error() }
func (e *GitHubProjectCreateStageError) Unwrap() error               { return e.Cause }
func (e *GitHubProjectCreateStageError) PublicClassification() error { return e.classification }
func WrapGitHubProjectCreateError(stage string, cause error) error {
	if cause == nil {
		return nil
	}
	return &GitHubProjectCreateStageError{Stage: stage, Cause: cause}
}

// ClassifyGitHubProjectCreateError retains the replaced cause without allowing
// it to override the outward classification established at this boundary.
func ClassifyGitHubProjectCreateError(stage string, classification, cause error) error {
	return &GitHubProjectCreateStageError{Stage: stage, Cause: errors.Join(classification, cause), classification: classification}
}

// GitHubProjectCreatePublicError is only for HTTP classification. Diagnostics
// and errors.Is/As keep using the complete original error chain.
func GitHubProjectCreatePublicError(err error) error {
	for next := err; next != nil; next = errors.Unwrap(next) {
		if classified, ok := next.(interface{ PublicClassification() error }); ok && classified.PublicClassification() != nil {
			return classified.PublicClassification()
		}
	}
	return err
}
