package facade4datatug

import (
	"context"
	"errors"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

// readPrivateCloudOwnerAccess admits the owner of a private project created by
// create_cloud_project without a paid admission (REQ private-owner-authority).
// found is false for every other project, so the caller falls back to its
// unchanged gate. Any non-owner caller on such a project gets the existing
// non-disclosing denial.
func (s *SharedProjectService) readPrivateCloudOwnerAccess(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, requireSave bool) (sharedProjectQueryAccess, bool, error) {
	var zero sharedProjectQueryAccess
	if !s.privateCloudOwnerConfigured(tx) {
		return zero, false, nil
	}
	project, err := readOptionalSharedLinkedProject(ctx, tx, spaceID, projectID)
	if err != nil {
		return zero, true, err
	}
	if project == nil || !project.IsCloudProject() {
		return zero, false, nil
	}
	access, err := s.cloudProjectGateAccess(ctx, tx, actorID, spaceID, projectID, project, requireSave)
	return access, true, err
}

// cloudProjectGateAccess is the widened gate of a project created by
// create_cloud_project: its owner while private (REQ private-owner-authority),
// and the owner and admitted members once protected (REQ share-and-join).
func (s *SharedProjectService) cloudProjectGateAccess(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, project *models4datatug.SharedLinkedProject, requireSave bool) (sharedProjectQueryAccess, error) {
	if isPrivateCloudProject(project) {
		return s.privateCloudOwnerAccess(ctx, tx, actorID, spaceID, projectID, project, requireSave)
	}
	if project.Access != models4datatug.AccessProtected || len(project.UserIDs) != 0 || project.Storage == models4datatug.GithubStoreID || project.GitHub != nil {
		return sharedProjectQueryAccess{}, ErrSharedProjectUnauthorized
	}
	projectRef := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(spaceID), ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: projectID}}
	return s.readCloudProjectQueryAccess(ctx, tx, actorID, projectRef, project, requireSave)
}

func (s *SharedProjectService) privateCloudOwnerConfigured(tx dal.ReadTransaction) bool {
	return s != nil && s.ownerLinks != nil && !sharedProjectPortAbsent(s.ownerLinks.contacts) && !sharedProjectPortAbsent(tx) && s.now != nil
}

// readOptionalSharedLinkedProject returns nil, nil for a missing project.
func readOptionalSharedLinkedProject(ctx context.Context, tx dal.ReadTransaction, spaceID, projectID string) (*models4datatug.SharedLinkedProject, error) {
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(spaceID, projectID)
	if err := tx.Get(ctx, projectRecord); err != nil {
		if record.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return project, nil
}

func isPrivateCloudProject(project *models4datatug.SharedLinkedProject) bool {
	return project != nil && project.Access == models4datatug.AccessPrivate && project.IsCloudProject()
}

// privateCloudOwnerAccess requires the project's single owner: a second
// contact holding the owner role (which only a bypass could write) admits
// nobody.
func (s *SharedProjectService) privateCloudOwnerAccess(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, project *models4datatug.SharedLinkedProject, requireSave bool) (sharedProjectQueryAccess, error) {
	var zero sharedProjectQueryAccess
	if len(project.UserIDs) != 0 || project.Storage == models4datatug.GithubStoreID || project.GitHub != nil {
		return zero, ErrSharedProjectUnauthorized
	}
	projectRef := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(spaceID), ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: projectID}}
	rolesByContact, err := readProjectContactRoles(projectRef.SpaceID, project.WithRelatedAndIDs, s.ownerLinks.catalog)
	if err != nil {
		return zero, err
	}
	owners := 0
	for _, roles := range rolesByContact {
		if slices.Contains(roles, s.ownerLinks.catalog.owner) {
			owners++
		}
	}
	if owners != 1 {
		return zero, ErrSharedProjectUnauthorized
	}
	access, roles, err := s.resolveActorProjectAccess(ctx, tx, actorID, projectRef, project, nil)
	if err != nil {
		return zero, err
	}
	if access == nil || !slices.Contains(roles, s.ownerLinks.catalog.owner) || !access.CanRun || requireSave && !access.CanSave {
		return zero, ErrSharedProjectUnauthorized
	}
	access.PrivateOwner = true
	return *access, nil
}

// readProjectAccessAdmittingPrivateOwner is readSharedProjectQueryAccess
// widened for the owner of a private cloud project. Only the gates the spec
// lists use it: project summary, capabilities, connection catalog, queries,
// boards and the project's own environments. Detective, Work, Watch and
// shipping keep the unchanged gate, so they stay unavailable on such projects.
// The project is read once and handed to whichever gate applies.
func (s *SharedProjectService) readProjectAccessAdmittingPrivateOwner(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, requireSave bool) (sharedProjectQueryAccess, error) {
	if !s.privateCloudOwnerConfigured(tx) {
		return s.readSharedProjectQueryAccess(ctx, tx, actorID, spaceID, projectID, requireSave)
	}
	project, err := readOptionalSharedLinkedProject(ctx, tx, spaceID, projectID)
	if err != nil {
		return sharedProjectQueryAccess{}, err
	}
	if project != nil && project.IsCloudProject() {
		return s.cloudProjectGateAccess(ctx, tx, actorID, spaceID, projectID, project, requireSave)
	}
	return s.readSharedProjectQueryAccessWith(ctx, tx, actorID, spaceID, projectID, requireSave, project)
}

// privateCloudOwnerAssetAccess admits the owner of a private cloud project, and
// the owner and admitted members of a protected one, to its boards and cards
// in one of the project's own hosted environments.
func (s *DetectiveService) privateCloudOwnerAssetAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, write bool) (sharedProjectQueryAccess, bool, error) {
	var zero sharedProjectQueryAccess
	access, found, err := s.project.readPrivateCloudOwnerAccess(ctx, tx, actor, space, project, write)
	if !found {
		return zero, false, nil
	}
	if err != nil {
		if errors.Is(err, ErrSharedProjectUnauthorized) {
			return zero, true, ErrDetectiveUnauthorized
		}
		return zero, true, err
	}
	metadataRecord, metadata := models4datatug.NewSharedEnvironmentMetadataRecord(space, project)
	if err := tx.Get(ctx, metadataRecord); err != nil {
		return zero, true, err
	}
	scope := dto.EnvironmentScope{StoreID: models4datatug.FirestoreStoreID, ProjectID: project, SpaceID: &space}
	environments, err := readHostedEnvironments(ctx, tx, scope, metadata.EnvironmentOrder)
	if err != nil {
		return zero, true, err
	}
	for _, e := range environments {
		access.Environments = append(access.Environments, e.ID)
	}
	if !slices.Contains(access.Environments, environment) {
		return zero, true, ErrDetectiveUnauthorized
	}
	return access, true, nil
}

// admitPrivateCloudOwnerQuerySource admits a saved query on a cloud project. Its rows are produced in the browser from the project's own
// connection entries, so no server execution source is bound.
func admitPrivateCloudOwnerQuerySource(query datatug.QueryDefWithFolderPath) error {
	if query.Type != datatug.QueryTypeTugQL && query.Type != datatug.QueryTypeSQL {
		return ErrDetectiveUnauthorized
	}
	return nil
}

// refusePrivateProjectExecution refuses server query execution on a private
// project, and on every project created by create_cloud_project whether
// private or protected, before any other gate runs. The owner and member
// admissions of cloud projects therefore never open queries/run_query: their
// connections are browser fixtures, so the server has nothing to run.
func refusePrivateProjectExecution(ctx context.Context, tx dal.ReadTransaction, actor, space, project string) error {
	if detectiveScope(actor, space, project) != nil {
		return nil // The unchanged gate that follows reports the invalid scope.
	}
	projectRecord, stored := models4datatug.NewSharedProjectRecord(space, project)
	if err := tx.Get(ctx, projectRecord); err != nil {
		if record.IsNotFound(err) {
			return nil
		}
		return err
	}
	if stored.Access == models4datatug.AccessPrivate || stored.IsCloudProject() {
		return ErrDetectiveUnauthorized
	}
	return nil
}
