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
	if s == nil || s.ownerLinks == nil || sharedProjectPortAbsent(s.ownerLinks.contacts) || sharedProjectPortAbsent(tx) || s.now == nil {
		return zero, false, nil
	}
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(spaceID, projectID)
	if err := tx.Get(ctx, projectRecord); err != nil {
		if record.IsNotFound(err) {
			return zero, false, nil
		}
		return zero, true, err
	}
	if project.Access != models4datatug.AccessPrivate || !project.IsCloudProject() {
		return zero, false, nil
	}
	if len(project.UserIDs) != 0 || project.Storage == models4datatug.GithubStoreID || project.GitHub != nil {
		return zero, true, ErrSharedProjectUnauthorized
	}
	projectRef := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(spaceID), ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: projectID}}
	access, roles, err := s.resolveActorProjectAccess(ctx, tx, actorID, projectRef, project, nil)
	if err != nil {
		return zero, true, err
	}
	if access == nil || !slices.Contains(roles, s.ownerLinks.catalog.owner) || !access.CanRun || requireSave && !access.CanSave {
		return zero, true, ErrSharedProjectUnauthorized
	}
	access.PrivateOwner = true
	return *access, true, nil
}

// readProjectAccessAdmittingPrivateOwner is readSharedProjectQueryAccess
// widened for the owner of a private cloud project. Only the gates the spec
// lists use it: project summary, capabilities, connection catalog, queries,
// boards and the project's own environments. Detective, Work, Watch and
// shipping keep the unchanged gate, so they stay unavailable on such projects.
func (s *SharedProjectService) readProjectAccessAdmittingPrivateOwner(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, requireSave bool) (sharedProjectQueryAccess, error) {
	if access, found, err := s.readPrivateCloudOwnerAccess(ctx, tx, actorID, spaceID, projectID, requireSave); found || err != nil {
		return access, err
	}
	return s.readSharedProjectQueryAccess(ctx, tx, actorID, spaceID, projectID, requireSave)
}

// privateCloudOwnerAssetAccess admits the owner of a private cloud project to
// its boards and cards in one of the project's own hosted environments.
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

// admitPrivateCloudOwnerQuerySource admits a saved query on a private cloud
// project. Its rows are produced in the browser from the project's own
// connection entries, so no server execution source is bound.
func admitPrivateCloudOwnerQuerySource(query datatug.QueryDefWithFolderPath) error {
	if query.Type != datatug.QueryTypeTugQL && query.Type != datatug.QueryTypeSQL {
		return ErrDetectiveUnauthorized
	}
	return nil
}

// refusePrivateProjectExecution refuses server query execution on a private
// project before any other gate runs, so the private-owner admission skips
// never open queries/run_query. Browsers execute these projects' entries.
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
	if stored.Access == models4datatug.AccessPrivate {
		return ErrDetectiveUnauthorized
	}
	return nil
}
