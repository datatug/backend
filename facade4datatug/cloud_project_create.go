package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

// CloudProjectEnvironmentID is the environment every cloud project is born
// with. It matches the pinned connection entries' environments: ["dev"].
const CloudProjectEnvironmentID = "dev"

// CloudProjectSpacePort creates the dedicated Space of a new cloud project
// inside the caller's DAL transaction. The host binds it to Core's
// CreateSpaceTxWorker, so the Space, its creator contact and the creator's
// spaces map commit atomically with the project.
type CloudProjectSpacePort interface {
	// CloudProjectSpaceID returns, without I/O, the Space id that the create
	// command (actorID, commandID) resolves to.
	CloudProjectSpaceID(actorID, commandID string) string
	// PrepareCloudProjectSpace performs only reads. It returns the creator's
	// new contact, whose linkage graph the caller may still change, and an
	// Apply that performs only writes. The caller makes all of its own reads
	// before Prepare and calls Apply once, before its own writes.
	PrepareCloudProjectSpace(ctx context.Context, tx dal.ReadwriteTransaction, request CloudProjectSpaceRequest) (PreparedCloudProjectSpace, error)
}

// CloudProjectSpaceRequest names the Space to create. The Space type is not
// part of it: the host reads it from DataTug's Space registration profile.
type CloudProjectSpaceRequest struct {
	ActorID, CommandID, Title string
	CreatedAt                 time.Time
}

// PreparedCloudProjectSpace is a planned, unwritten Space creation.
type PreparedCloudProjectSpace struct {
	SpaceID string
	// OwnerContact is the creator's new Space contact.
	OwnerContact contract4linkage.RelationshipEntityRef
	// OwnerGraph is the new contact's linkage graph; Apply writes it as is.
	OwnerGraph *contract4linkage.WithRelatedAndIDs
	Apply      func(ctx context.Context, tx dal.ReadwriteTransaction) error
}

// CloudProjectCreateCommand is create_cloud_project's command. The command
// id is client-minted when the form opens and resent by every retry.
type CloudProjectCreateCommand struct {
	ActorID, CommandID, Title string
	Clone                     *CloudProjectClone
}

func (c CloudProjectCreateCommand) Validate() error {
	if !c.Clone.valid() {
		return ErrSharedProjectInvalid
	}
	if c.ActorID == "" || len(c.ActorID) > 128 || c.ActorID != strings.TrimSpace(c.ActorID) || !utf8.ValidString(c.ActorID) || strings.ContainsFunc(c.ActorID, unicode.IsControl) {
		return ErrSharedProjectInvalid
	}
	if err := models4datatug.ValidateSharedProjectIdentifier(c.CommandID); err != nil {
		return fmt.Errorf("%w: %v", ErrSharedProjectInvalid, err)
	}
	if err := models4datatug.ValidateSharedProjectTitle(c.Title); err != nil {
		return fmt.Errorf("%w: %v", ErrSharedProjectInvalid, err)
	}
	return nil
}

// CloudProjectRef is create_cloud_project's 201 response.
type CloudProjectRef struct {
	SpaceID       string                                  `json:"spaceID"`
	ProjectID     string                                  `json:"projectID"`
	EnvironmentID string                                  `json:"environmentID"`
	CloneSource   *models4datatug.CloudProjectCloneSource `json:"cloneSource,omitempty"`
}

// ConfigureCloudProjects binds the host's Space-creation port. The service
// must already carry project-contact links (the owner role and contacts).
func (s *SharedProjectService) ConfigureCloudProjects(spaces CloudProjectSpacePort) error {
	if s == nil || sharedProjectPortAbsent(spaces) || s.ownerLinks == nil {
		return ErrSharedProjectUnavailable
	}
	s.cloudSpaces = spaces
	return nil
}

// CloudProjectID derives a cloud project's id from its create command, so a
// replay resolves the same project.
func CloudProjectID(actorID, commandID string) string {
	b, _ := json.Marshal([3]string{"cloud-project/1", actorID, commandID})
	digest := sha256.Sum256(b)
	return "cp" + hex.EncodeToString(digest[:16])
}

// CreateCloudProject creates, in one transaction, a dedicated group Space, a
// private project in it with an owner role edge, the project's dev
// environment and the owner's project brief (REQ create-cloud-project). No
// plan or quota is read or written. Replaying the command returns the same
// ids; the same command id with another title is a conflict.
func (s *SharedProjectService) CreateCloudProject(ctx context.Context, command CloudProjectCreateCommand) (CloudProjectRef, error) {
	if s == nil || sharedProjectPortAbsent(s.db) || sharedProjectPortAbsent(s.cloudSpaces) || s.ownerLinks == nil || s.now == nil {
		return CloudProjectRef{}, ErrSharedProjectUnavailable
	}
	if err := command.Validate(); err != nil {
		return CloudProjectRef{}, err
	}
	clone, err := prepareCloudClone(ctx, command.Clone)
	if err != nil {
		return CloudProjectRef{}, err
	}
	spaceID := s.cloudSpaces.CloudProjectSpaceID(command.ActorID, command.CommandID)
	if models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil {
		return CloudProjectRef{}, ErrSharedProjectUnavailable
	}
	projectID := CloudProjectID(command.ActorID, command.CommandID)
	ref := CloudProjectRef{SpaceID: spaceID, ProjectID: projectID, EnvironmentID: CloudProjectEnvironmentID}
	if clone != nil {
		ref.CloneSource = clone.source
	}
	digest := models4datatug.SharedProjectCreateDigest(command.ActorID, spaceID, command.CommandID, command.Title)
	if clone != nil {
		digest = models4datatug.CloudProjectCloneCreateDigest(command.ActorID, spaceID, command.CommandID, command.Title, *clone.source)
	}
	err = s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		// Reads first: Firestore refuses a read after a write.
		receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(spaceID, command.CommandID)
		if err := tx.Get(txCtx, receiptRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		if receiptRecord.Exists() {
			if receipt.Validate() != nil || receipt.ActorID != command.ActorID || receipt.SpaceID != spaceID || receipt.CommandID != command.CommandID || receipt.ProjectID != projectID || receipt.RequestDigest != digest {
				return ErrSharedProjectConflict
			}
			if receipt.Deleted != nil {
				return ErrCloudProjectDeleted
			}
			return nil
		}
		createdAt := dal.NormalizeTime(s.now().UTC())
		if createdAt.IsZero() {
			return ErrSharedProjectUnavailable
		}
		cloneRecords, err := clone.records(spaceID, projectID, createdAt)
		if err != nil {
			return err
		}
		userExtRecord, userExt, indexExists, err := readProjectIndex(txCtx, tx, command.ActorID)
		if err != nil {
			return err
		}
		persistLifecycle, err := s.prepareHostedLifecycleBirth(txCtx, tx, spaceID, projectID, createdAt, clone == nil)
		if err != nil {
			return err
		}
		space, err := s.cloudSpaces.PrepareCloudProjectSpace(txCtx, tx, CloudProjectSpaceRequest{ActorID: command.ActorID, CommandID: command.CommandID, Title: command.Title, CreatedAt: createdAt})
		if err != nil {
			return err
		}
		if space.SpaceID != spaceID || space.OwnerGraph == nil || space.Apply == nil || models4datatug.ValidateProjectContactRef(space.OwnerContact) != nil || string(space.OwnerContact.SpaceID) != spaceID {
			return ErrSharedProjectConflict
		}
		projectRecord, linked := models4datatug.NewSharedLinkedProjectRecord(spaceID, projectID)
		if err = initializeProjectLifecycleEpoch(linked); err != nil {
			return err
		}
		ownerRole := s.ownerLinks.catalog.owner
		linked.WithRelatedAndIDs = contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}
		_, _ = linked.ApplyDirectedRelationshipAndID(createdAt, command.ActorID, coretypes.SpaceID(spaceID), contract4linkage.RelationshipItemRolesCommand{ItemRef: space.OwnerContact.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{ownerRole}}})
		projectItem := contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: projectID}
		_, _ = space.OwnerGraph.ApplyDirectedRelationshipAndID(createdAt, command.ActorID, space.OwnerContact.SpaceID, contract4linkage.RelationshipItemRolesCommand{ItemRef: projectItem, Add: &contract4linkage.RolesCommand{RolesToItem: []string{ownerRole}}})
		project := &linked.Project
		project.Title = command.Title
		project.Access = models4datatug.AccessPrivate
		project.Created = &models4datatug.Created{At: createdAt}
		project.Storage = models4datatug.FirestoreStoreID
		project.ConnectionCatalog = models4datatug.ConnectionCatalogOwn
		project.Connections = map[string]string{}
		if clone != nil {
			project.CloneSource = clone.source
			project.CloneFiles = clone.archive
			project.Connections = clone.connections
			project.QueryFolders = clone.folders
		}
		project.ConnectionsRevision = 1
		project.DedicatedSpace = true
		project.EnvironmentGeneration = 1
		project.EnvironmentIndex = clone.environmentIndex()
		environment := new(datatug.Environment)
		environment.ID, environment.Title = CloudProjectEnvironmentID, CloudProjectEnvironmentID
		stored := datatug.Environments{environment}
		if clone != nil {
			for i := range clone.environments {
				if clone.environments[i].ID == CloudProjectEnvironmentID {
					*environment = clone.environments[i]
				} else {
					stored = append(stored, &clone.environments[i])
				}
			}
		}
		// The summary of every environment this transaction stores: the dev
		// environment and the copied ones (datatug/datatug-cli#659). Copied IDs
		// are validated identifiers taken from distinct file paths.
		var summaryErr error
		project.Environments, summaryErr = datatug.EnvironmentsSummary(stored, project.EnvironmentOrder)
		// Bound the whole native project envelope, including compressed source bytes
		// and copied connection declarations, below Firestore's document limit.
		if body, e := json.Marshal(linked); summaryErr != nil || e != nil || len(body) > 900<<10 {
			return ErrSharedProjectInvalid
		}

		// SaveEnvironment reads the empty environments collection and then
		// writes, so it is the last reader and the first writer.
		environments, err := dalgostore.NewProjectItemsStore(tx, projectID, projectRecord.Key())
		if err == nil {
			err = environments.SaveEnvironment(txCtx, environment)
		}
		if err != nil {
			return fmt.Errorf("create %s environment: %w", CloudProjectEnvironmentID, err)
		}
		for _, row := range cloneRecords {
			if err := tx.Insert(txCtx, row); err != nil {
				return fmt.Errorf("copy cloud project item: %w", err)
			}
		}
		if err := space.Apply(txCtx, tx); err != nil {
			return err
		}
		if err := tx.Insert(txCtx, projectRecord); err != nil {
			return fmt.Errorf("insert cloud project: %w", err)
		}
		*receipt = models4datatug.SharedProjectCreateReceipt{
			Version: 1, ActorID: command.ActorID, SpaceID: spaceID, CommandID: command.CommandID,
			Title: command.Title, RequestDigest: digest, ProjectID: projectID, CreatedAt: createdAt,
			OwnerContact: models4datatug.ProjectOwnerContactProof{Version: 1, Contact: space.OwnerContact, Role: ownerRole, CatalogVersion: s.ownerLinks.catalog.version},
		}
		if clone != nil {
			receipt.Version = 3
			receipt.CloneSource = clone.source
		}
		if err := tx.Insert(txCtx, receiptRecord); err != nil {
			return fmt.Errorf("insert cloud project create receipt: %w", err)
		}
		if persistLifecycle != nil {
			if err := persistLifecycle(); err != nil {
				return err
			}
		}
		return writeProjectBrief(txCtx, tx, userExtRecord, userExt, indexExists,
			storeIndex{ID: models4datatug.FirestoreStoreID, Type: models4datatug.FirestoreStoreID, Title: models4datatug.FirestoreStoreTitle},
			models4datatug.SpaceProjectBriefKey(spaceID, projectID),
			&models4datatug.ProjectBrief{SpaceID: spaceID, ProjectID: projectID, Role: ownerRole, Title: command.Title})
	})
	if err != nil {
		return CloudProjectRef{}, err
	}
	return ref, nil
}
