package facade4datatug

import (
	"context"
	"errors"
	"io"
	"math"
	"reflect"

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

const maxPendingGitHubProjectSetups = 50

// PendingGitHubProjectSetup is safe recovery metadata for the authenticated
// actor. It intentionally excludes the server-side setup file proof and all
// credential/state material.
type PendingGitHubProjectSetup struct {
	Source         *models4datatug.GitHubProjectCloneSource `json:"source,omitempty"`
	OperationID    string                                   `json:"operationID"`
	Status         string                                   `json:"status"`
	SpaceID        string                                   `json:"spaceID"`
	ProjectID      string                                   `json:"projectID"`
	Title          string                                   `json:"title"`
	RepositoryID   int64                                    `json:"repositoryID"`
	Owner          string                                   `json:"owner"`
	Name           string                                   `json:"name"`
	Folder         string                                   `json:"folder"`
	Branch         string                                   `json:"branch"`
	CIEnabled      bool                                     `json:"ciEnabled"`
	BillingIntent  SharedProjectBillingIntent               `json:"billingIntent,omitempty"`
	ExpectedHead   string                                   `json:"expectedHead"`
	TemplateID     string                                   `json:"templateID"`
	TemplateCommit string                                   `json:"templateCommit"`
	SetupPR        *models4datatug.GitHubProjectSetupPR     `json:"setupPR,omitempty"`
}

type PendingGitHubProjectSetups struct {
	Setups    []PendingGitHubProjectSetup `json:"setups"`
	Truncated bool                        `json:"truncated"`
}

// ListPendingGitHubProjectSetups queries only records owned by actorID and
// bounds both the provider work and the response size for lost-tab recovery.
func (s *SharedProjectService) ListPendingGitHubProjectSetups(ctx context.Context, actorID string) (PendingGitHubProjectSetups, error) {
	result := PendingGitHubProjectSetups{Setups: make([]PendingGitHubProjectSetup, 0)}
	if s == nil || sharedProjectPortAbsent(s.db) || actorID == "" {
		return result, ErrGitHubProjectInvalid
	}
	// A raw []string becomes DAL Array and maps to Firestore array-contains-any;
	// keep the operand a Constant so In uses Firestore's scalar "in" operator.
	query := dal.From(dal.NewCollectionRef(models4datatug.GitHubProjectCreateOperationsCollection, "", models4datatug.GlobalExtensionKey())).NewQuery().
		WhereField("actorID", dal.Equal, actorID).
		WhereField("status", dal.In, dal.Constant{Value: []string{models4datatug.GitHubProjectInitializing, models4datatug.GitHubProjectPendingMerge, models4datatug.GitHubProjectNeedsReview}}).
		OrderBy(dal.Ascending(dal.DocumentID())).Limit(maxPendingGitHubProjectSetups + 1).
		SelectIntoRecord(func() record.Record {
			return record.NewRecordWithData(record.NewIncompleteKey(models4datatug.GitHubProjectCreateOperationsCollection, reflect.String, models4datatug.GlobalExtensionKey()), new(models4datatug.GitHubProjectCreateOperation))
		})
	reader, err := s.db.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return result, ErrSharedProjectUnavailable
	}
	defer func() { _ = reader.Close() }()
	operations := make([]*models4datatug.GitHubProjectCreateOperation, 0, maxPendingGitHubProjectSetups+1)
	for {
		row, readErr := reader.Next()
		if errors.Is(readErr, dal.ErrNoMoreRecords) || errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return PendingGitHubProjectSetups{}, ErrSharedProjectUnavailable
		}
		op, ok := row.Data().(*models4datatug.GitHubProjectCreateOperation)
		if !ok || op.Validate() != nil || op.ActorID != actorID || (op.Status != models4datatug.GitHubProjectInitializing && op.Status != models4datatug.GitHubProjectPendingMerge && op.Status != models4datatug.GitHubProjectNeedsReview) {
			return PendingGitHubProjectSetups{}, ErrGitHubOutcomeUncertain
		}
		operations = append(operations, op)
	}
	for _, op := range operations {
		receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(op.SpaceID, op.OperationID)
		if err := s.db.Get(ctx, receiptRecord); err != nil || receipt.Validate() != nil || receipt.ActorID != actorID || receipt.GitHub == nil || receipt.RequestDigest != op.RequestDigest || receipt.ProjectID != op.ProjectID {
			return PendingGitHubProjectSetups{}, ErrGitHubOutcomeUncertain
		}
		status := op.Status
		entry := PendingGitHubProjectSetup{
			OperationID: op.OperationID, Status: status, SpaceID: op.SpaceID, ProjectID: op.ProjectID,
			Title: receipt.Title, RepositoryID: op.Binding.RepositoryID, Owner: op.Binding.Owner,
			Name: op.Binding.Name, Folder: op.Binding.Folder, Branch: op.Binding.Branch,
			CIEnabled: receipt.GitHub.CIEnabled, ExpectedHead: receipt.GitHub.ExpectedHead,
			TemplateID: receipt.GitHub.TemplateID, TemplateCommit: receipt.GitHub.TemplateCommit, Source: receipt.GitHub.Project,
		}
		if receipt.Product == BusinessProjectProductID {
			entry.BillingIntent = BillingIntentSpaceBusiness
		} else {
			entry.BillingIntent = BillingIntentPersonalPro
		}
		if op.SetupPR.Validate() == nil {
			setup := op.SetupPR
			entry.SetupPR = &setup
		}
		result.Setups = append(result.Setups, entry)
		if len(result.Setups) > maxPendingGitHubProjectSetups {
			result.Truncated = true
			result.Setups = result.Setups[:maxPendingGitHubProjectSetups]
			break
		}
	}
	return result, nil
}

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
	switch prState {
	case "open_modified":
		if op.Status != models4datatug.GitHubProjectNeedsReview {
			if err := s.markGitHubCreateNeedsReview(ctx, *op); err != nil {
				return result, err
			}
		}
		result.Status = models4datatug.GitHubProjectNeedsReview
	case "closed", "closed_modified":
		if err := s.markGitHubCreateClosed(ctx, *op); err != nil {
			return result, err
		}
		result.Status = models4datatug.GitHubProjectClosedUnmerged
	default:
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
			return keepTxAbort(ErrGitHubProjectConflict, err)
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
			return keepTxAbort(ErrGitHubProjectConflict, err)
		}
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(op.SpaceID, op.ProjectID)
		if err := tx.Get(txCtx, projectRecord); err != nil || project.Status != models4datatug.GitHubProjectPendingMerge {
			return keepTxAbort(ErrGitHubProjectConflict, err)
		}
		locatorRecord, locator := models4datatug.NewGitHubProjectLocatorRecord(op.Binding.RepositoryID, op.Binding.Folder)
		if err := tx.Get(txCtx, locatorRecord); err != nil || locator.Status != models4datatug.GitHubProjectPendingMerge {
			return keepTxAbort(ErrGitHubProjectConflict, err)
		}
		admissionRecord, admission := models4datatug.NewProjectAdmissionRecord(op.SpaceID, op.ProjectID)
		if err := tx.Get(txCtx, admissionRecord); err != nil || admission.Validate() != nil || admission.ActorID != op.ActorID || admission.CommandID != op.OperationID || admission.RequestDigest != op.RequestDigest {
			return keepTxAbort(ErrGitHubProjectConflict, err)
		}
		contactRecord, contactGraph := models4datatug.NewProjectContactLinkageRecord(admission.OwnerContact.Contact)
		if err := tx.Get(txCtx, contactRecord); err != nil || contactGraph.Validate() != nil {
			return keepTxAbort(ErrGitHubProjectConflict, err)
		}
		nextContact := cloneProjectLinkage(*contactGraph)
		projectRef := contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: op.ProjectID}
		if _, err := nextContact.ApplyDirectedRelationshipAndID(s.now().UTC(), op.ActorID, coretypes.SpaceID(op.SpaceID), contract4linkage.RelationshipItemRolesCommand{ItemRef: projectRef, Remove: &contract4linkage.RolesCommand{RolesToItem: []string{admission.OwnerContact.Role}}}); err != nil {
			return ErrGitHubProjectConflict
		}
		if admission.Version == 1 {
			quotaRecord, quota := models4datatug.NewProtectedProjectQuotaRecord(admission.Mode, admission.Product, admission.PayerID)
			if err := tx.Get(txCtx, quotaRecord); err != nil || quota.Validate() != nil || quota.Allocated <= 0 || quota.Revision == math.MaxInt64 {
				return keepTxAbort(ErrProtectedProjectQuota, err)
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
