// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

// linkedProjectAdmissionPurpose is private call-site policy, never request
// data. Only creation owner replay may inspect an accepted reservation.
type linkedProjectAdmissionPurpose uint8

const (
	linkedProjectAdmissionReadyOnly linkedProjectAdmissionPurpose = iota
	linkedProjectAdmissionCreateReplay
)

func readLinkedProjectAdmission(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, project *models4datatug.SharedLinkedProject) (*models4datatug.ProjectAdmission, error) {
	return readLinkedProjectAdmissionForMode(ctx, tx, ref, project, "live")
}

func readLinkedProjectAdmissionForMode(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, project *models4datatug.SharedLinkedProject, expectedMode string, purposes ...linkedProjectAdmissionPurpose) (*models4datatug.ProjectAdmission, error) {
	r, admission := models4datatug.NewProjectAdmissionRecord(string(ref.SpaceID), ref.ItemRef.ItemID)
	if err := tx.Get(ctx, r); err != nil {
		return nil, err
	}
	return validateLinkedProjectAdmission(ctx, tx, ref, project, admission, expectedMode, purposes...)
}

func readLinkedProjectAdmissionForBusinessMode(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, project *models4datatug.SharedLinkedProject, businessMode string) (*models4datatug.ProjectAdmission, error) {
	r, admission := models4datatug.NewProjectAdmissionRecord(string(ref.SpaceID), ref.ItemRef.ItemID)
	if err := tx.Get(ctx, r); err != nil {
		return nil, err
	}
	expectedMode := "live"
	if admission.Version == 2 && admission.Product == BusinessProjectProductID {
		expectedMode = businessMode
	}
	return validateLinkedProjectAdmission(ctx, tx, ref, project, admission, expectedMode)
}

func validateLinkedProjectAdmission(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, project *models4datatug.SharedLinkedProject, admission *models4datatug.ProjectAdmission, expectedMode string, purposes ...linkedProjectAdmissionPurpose) (*models4datatug.ProjectAdmission, error) {
	productMatches := admission.Version == 1 && admission.Product == "datatug" || admission.Version == 2 && admission.Product == BusinessProjectProductID
	purpose := linkedProjectAdmissionReadyOnly
	if len(purposes) > 0 {
		if len(purposes) != 1 || purposes[0] != linkedProjectAdmissionReadyOnly && purposes[0] != linkedProjectAdmissionCreateReplay {
			return nil, ErrSharedProjectConflict
		}
		purpose = purposes[0]
	}
	githubReservationReplay := purpose == linkedProjectAdmissionCreateReplay &&
		(project.Status == models4datatug.GitHubProjectInitializing || project.Status == models4datatug.GitHubProjectPendingMerge)
	githubStatusInvalid := project.Storage == models4datatug.GithubStoreID && project.Status != models4datatug.GitHubProjectReady && !githubReservationReplay
	if admission.Validate() != nil || admission.Mode != expectedMode || !productMatches || admission.SpaceID != string(ref.SpaceID) || admission.ProjectID != ref.ItemRef.ItemID || admission.OwnerContact.Validate() != nil || project.Created == nil || !project.Created.At.Equal(admission.CreatedAt) || githubStatusInvalid {
		return nil, ErrSharedProjectConflict
	}
	rr, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(admission.SpaceID, admission.CommandID)
	if err := tx.Get(ctx, rr); err != nil {
		return nil, err
	}
	if receipt.Validate() != nil || receipt.ActorID != admission.ActorID || receipt.PayerID != admission.PayerID || receipt.Mode != admission.Mode || receipt.Product != admission.Product || receipt.SpaceID != admission.SpaceID || receipt.ProjectID != admission.ProjectID || receipt.CommandID != admission.CommandID || receipt.RequestDigest != admission.RequestDigest || receipt.OwnerContact != admission.OwnerContact || !receipt.CreatedAt.Equal(admission.CreatedAt) {
		return nil, ErrSharedProjectConflict
	}
	return admission, nil
}
