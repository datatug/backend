package facade4datatug

import (
	"context"
	"errors"
	"math"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

type GitHubProjectCreateStatus struct {
	OperationID string                               `json:"operationID"`
	Status      string                               `json:"status"`
	SetupPR     *models4datatug.GitHubProjectSetupPR `json:"setupPR,omitempty"`
	ProjectID   string                               `json:"projectID,omitempty"`
}

const GitHubProjectCreateMergedReady = "merged_ready"

// GetGitHubProjectCreateStatus rechecks the PR using the freshly authorized
// repository adapter. A project becomes ready only after the merge commit
// contains every exact setup byte recorded by the creation operation.
func (s *SharedProjectService) GetGitHubProjectCreateStatus(ctx context.Context, actorID, operationID string, repo GitHubCreateRepository) (GitHubProjectCreateStatus, error) {
	result := GitHubProjectCreateStatus{OperationID: operationID}
	if s == nil || actorID == "" || operationID == "" || sharedProjectPortAbsent(repo) {
		return result, ErrGitHubProjectInvalid
	}
	opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord(actorID, operationID)
	if err := s.db.Get(ctx, opRecord); err != nil {
		if record.IsNotFound(err) {
			return result, ErrGitHubProjectInvalid
		}
		return result, err
	}
	if op.Validate() != nil || op.ActorID != actorID || op.OperationID != operationID {
		return result, ErrSharedProjectUnauthorized
	}
	scope := repo.Scope()
	if scope.ActorID != actorID || scope.RepositoryID != op.Binding.RepositoryID || scope.Permission != "read" && scope.Permission != "write" {
		return result, ErrSharedProjectUnauthorized
	}
	if op.Status == models4datatug.GitHubProjectReady {
		result.Status = GitHubProjectCreateMergedReady
		result.ProjectID = op.ProjectID
		setup := op.SetupPR
		if setup.Validate() == nil {
			result.SetupPR = &setup
		}
		return result, nil
	}
	if op.Status == models4datatug.GitHubProjectClosedUnmerged {
		result.Status = op.Status
		setup := op.SetupPR
		result.SetupPR = &setup
		return result, nil
	}
	if (op.Status != models4datatug.GitHubProjectPendingMerge && op.Status != models4datatug.GitHubProjectNeedsReview) || op.SetupPR.Validate() != nil {
		result.Status = op.Status
		return result, nil
	}
	prRepo, ok := repo.(GitHubSetupPullRequestRepository)
	if !ok {
		return result, ErrSharedProjectUnavailable
	}
	prState, merged, mergeSHA, err := prRepo.ReadSetupPullRequest(ctx, op.SetupPR)
	if err != nil {
		return result, err
	}
	if merged {
		activationHead := mergeSHA
		if githubSetupFilesDigest(op.SetupFiles) == "" || githubSetupFilesDigest(op.SetupFiles) != op.SetupDigest {
			if err := s.markGitHubCreateNeedsReview(ctx, *op); err != nil {
				return result, err
			}
			result.Status = models4datatug.GitHubProjectNeedsReview
			setup := op.SetupPR
			result.SetupPR = &setup
			return result, nil
		}
		if err := prRepo.VerifySetupFiles(ctx, mergeSHA, op.SetupFiles); err != nil {
			if !errors.Is(err, ErrGitHubSetupFilesMismatch) {
				return result, ErrGitHubOutcomeUncertain
			}
			repairRepo, supportsRepair := repo.(GitHubSetupRepairRepository)
			if supportsRepair {
				repairedHead, repairErr := repairRepo.VerifySetupFilesOnBranch(ctx, op.SetupPR.BaseBranch, mergeSHA, op.SetupFiles)
				if repairErr == nil {
					activationHead = repairedHead
				} else if !errors.Is(repairErr, ErrGitHubSetupFilesMismatch) {
					return result, ErrGitHubOutcomeUncertain
				} else {
					if err := s.markGitHubCreateNeedsReview(ctx, *op); err != nil {
						return result, err
					}
					result.Status = models4datatug.GitHubProjectNeedsReview
					setup := op.SetupPR
					result.SetupPR = &setup
					return result, nil
				}
			} else {
				if err := s.markGitHubCreateNeedsReview(ctx, *op); err != nil {
					return result, err
				}
				result.Status = models4datatug.GitHubProjectNeedsReview
				setup := op.SetupPR
				result.SetupPR = &setup
				return result, nil
			}
		}
		receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(op.SpaceID, op.OperationID)
		if err := s.db.Get(ctx, receiptRecord); err != nil || receipt.Validate() != nil || receipt.GitHub == nil {
			return result, ErrGitHubOutcomeUncertain
		}
		command := GitHubProjectCreateCommand{ActorID: actorID, SpaceID: op.SpaceID, OperationID: op.OperationID, Title: receipt.Title, Source: *receipt.GitHub}
		binding := SharedProjectCreateBinding{ActorID: actorID, SpaceID: op.SpaceID, CommandID: op.OperationID, RequestDigest: op.RequestDigest, PayerID: receipt.PayerID, Mode: receipt.Mode, Product: receipt.Product}
		if err := s.finishGitHubCreate(ctx, command, binding, op.ProjectID, activationHead); err != nil {
			return result, err
		}
		result.Status = GitHubProjectCreateMergedReady
		result.ProjectID = op.ProjectID
		setup := op.SetupPR
		result.SetupPR = &setup
		return result, nil
	}
	if prState == "open_modified" {
		if op.Status != models4datatug.GitHubProjectNeedsReview {
			if err := s.markGitHubCreateNeedsReview(ctx, *op); err != nil {
				return result, err
			}
		}
		result.Status = models4datatug.GitHubProjectNeedsReview
	} else if prState == "closed" || prState == "closed_modified" {
		if err := s.markGitHubCreateClosed(ctx, *op); err != nil {
			return result, err
		}
		result.Status = models4datatug.GitHubProjectClosedUnmerged
	} else {
		result.Status = models4datatug.GitHubProjectPendingMerge
	}
	setup := op.SetupPR
	result.SetupPR = &setup
	return result, nil
}

func (s *SharedProjectService) markGitHubCreateNeedsReview(ctx context.Context, operation models4datatug.GitHubProjectCreateOperation) error {
	return s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord(operation.ActorID, operation.OperationID)
		if err := tx.Get(txCtx, opRecord); err != nil || (op.Status != models4datatug.GitHubProjectPendingMerge && op.Status != models4datatug.GitHubProjectNeedsReview) || op.SetupPR != operation.SetupPR {
			return ErrGitHubProjectConflict
		}
		if op.Status == models4datatug.GitHubProjectNeedsReview {
			return nil
		}
		return tx.Update(txCtx, opRecord.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectNeedsReview)})
	})
}

func (s *SharedProjectService) markGitHubCreateClosed(ctx context.Context, operation models4datatug.GitHubProjectCreateOperation) error {
	return s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord(operation.ActorID, operation.OperationID)
		if err := tx.Get(txCtx, opRecord); err != nil || (op.Status != models4datatug.GitHubProjectPendingMerge && op.Status != models4datatug.GitHubProjectNeedsReview) || op.SetupPR != operation.SetupPR {
			return ErrGitHubProjectConflict
		}
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(op.SpaceID, op.ProjectID)
		if err := tx.Get(txCtx, projectRecord); err != nil || project.Status != models4datatug.GitHubProjectPendingMerge {
			return ErrGitHubProjectConflict
		}
		locatorRecord, locator := models4datatug.NewGitHubProjectLocatorRecord(op.Binding.RepositoryID, op.Binding.Folder)
		if err := tx.Get(txCtx, locatorRecord); err != nil || locator.Status != models4datatug.GitHubProjectPendingMerge {
			return ErrGitHubProjectConflict
		}
		admissionRecord, admission := models4datatug.NewProjectAdmissionRecord(op.SpaceID, op.ProjectID)
		if err := tx.Get(txCtx, admissionRecord); err != nil || admission.Validate() != nil || admission.ActorID != op.ActorID || admission.CommandID != op.OperationID || admission.RequestDigest != op.RequestDigest {
			return ErrGitHubProjectConflict
		}
		contactRecord, contactGraph := models4datatug.NewProjectContactLinkageRecord(admission.OwnerContact.Contact)
		if err := tx.Get(txCtx, contactRecord); err != nil || contactGraph.Validate() != nil {
			return ErrGitHubProjectConflict
		}
		nextContact, err := cloneProjectLinkage(*contactGraph)
		if err != nil {
			return ErrGitHubProjectConflict
		}
		projectRef := contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: op.ProjectID}
		if _, err = nextContact.ApplyDirectedRelationshipAndID(s.now().UTC(), op.ActorID, coretypes.SpaceID(op.SpaceID), contract4linkage.RelationshipItemRolesCommand{ItemRef: projectRef, Remove: &contract4linkage.RolesCommand{RolesToItem: []string{admission.OwnerContact.Role}}}); err != nil {
			return ErrGitHubProjectConflict
		}
		if admission.Version == 1 {
			quotaRecord, quota := models4datatug.NewProtectedProjectQuotaRecord(admission.Mode, admission.Product, admission.PayerID)
			if err := tx.Get(txCtx, quotaRecord); err != nil || quota.Validate() != nil || quota.Allocated <= 0 || quota.Revision == math.MaxInt64 {
				return ErrProtectedProjectQuota
			}
			if err := tx.Update(txCtx, quotaRecord.Key(), []update.Update{update.ByFieldPath([]string{"Allocated"}, quota.Allocated-1), update.ByFieldPath([]string{"Revision"}, quota.Revision+1)}); err != nil {
				return err
			}
		}
		if err := tx.Update(txCtx, contactRecord.Key(), []update.Update{update.ByFieldPath([]string{"related"}, nextContact.Related), update.ByFieldPath([]string{"relatedIDs"}, nextContact.RelatedIDs)}); err != nil {
			return err
		}
		if err := tx.Delete(txCtx, projectRecord.Key()); err != nil {
			return err
		}
		if err := tx.Delete(txCtx, locatorRecord.Key()); err != nil {
			return err
		}
		if err := tx.Delete(txCtx, admissionRecord.Key()); err != nil {
			return err
		}
		if err := tx.Update(txCtx, opRecord.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectClosedUnmerged)}); err != nil {
			return err
		}
		return nil
	})
}
