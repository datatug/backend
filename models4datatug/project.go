// Package models4datatug holds this extension's database objects and the
// DALgo keys they are stored under. Shared linkage reuses published contract
// DTOs; no database client or peer extension implementation is imported.
package models4datatug

import (
	"time"

	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

const (
	// ProjectsCollection stores DataTug projects.
	ProjectsCollection = "projects"

	// UsersCollection is the platform's users collection.
	UsersCollection = "users"

	// UserExtCollection is the platform's collection of per-extension user
	// documents: users/{userID}/ext/{extID}. The DataTug extension's user data
	// (which stores and projects the user can see) lives there, never inline in
	// the core users/{userID} document. This mirrors the key that
	// sneat-core-modules' dal4userus.NewUserExtKey builds; the module builds it
	// itself so that it depends on dal-go only.
	UserExtCollection = "ext"

	// FirestoreStoreID is the store id of the DataTug cloud store. It is what
	// the web client sends as `?store=` and the key of the store brief in the
	// user's index.
	FirestoreStoreID = "firestore"

	// FirestoreStoreTitle is the human-readable title of the cloud store.
	FirestoreStoreTitle = "DataTug cloud"

	// GithubStoreID is the store id of a project hosted in a GitHub repository —
	// the id the web client's GitHub reader and navigation use.
	GithubStoreID = "github.com"

	// GithubStoreType is the store type reported for GitHub-hosted projects.
	GithubStoreType = "github"

	// GithubStoreTitle is the human-readable title of the GitHub store.
	GithubStoreTitle = "GitHub"

	// DefaultGithubProjectFolder is the repo folder a project lives in when the
	// user does not name one — the same default the web client's
	// parseGithubProjectId() applies.
	DefaultGithubProjectFolder = "datatug"

	// AccessPrivate means only the userIDs listed on the project can read it.
	AccessPrivate = "private"

	// ConnectionCatalogOwn marks a project that serves its own connections.
	ConnectionCatalogOwn = "own"
)

// Project is the data stored in an ext/datatug/projects/{projectID} record.
type WatchCoordination struct {
	Endpoint  string `json:"endpoint" firestore:"endpoint"`
	Namespace string `json:"namespace" firestore:"namespace"`
}

type Project struct {
	// LinkageRevision fences project↔Space relationship edits independently of metadata.
	LinkageRevision int64 `json:"linkageRevision,omitempty" firestore:"linkageRevision,omitempty"`
	// QueryFolders retains explicit declarations, including empty copied folders.
	QueryFolders map[string]string        `json:"queryFolders,omitempty" firestore:"queryFolders,omitempty"`
	CloneSource  *CloudProjectCloneSource `json:"cloneSource,omitempty" firestore:"cloneSource,omitempty"`
	// CloneFiles retains verified pinned declarative inputs. The public reader
	// normalizes meaning-use URIs to the pinned commit before these are stored.
	// It is compressed JSON (path -> bytes), retained without lossy DTO conversion.
	// Public summaries deliberately omit it.
	CloneFiles []byte `json:"cloneFiles,omitempty" firestore:"cloneFiles,omitempty"`
	// ConnectionCatalog is "own" on a project created by create_cloud_project:
	// connection_catalog then serves Connections instead of the pinned demo
	// catalog. Absent means a legacy Space project.
	ConnectionCatalog string `json:"connectionCatalog,omitempty" firestore:"connectionCatalog,omitempty"`
	// Connections maps a pinned catalog entry id to that entry's JSON, copied
	// verbatim from demo-db.json. Entries never carry credentials.
	Connections map[string]string `json:"connections,omitempty" firestore:"connections,omitempty"`
	// ConnectionsRevision is the optimistic-concurrency revision of Connections.
	ConnectionsRevision int64 `json:"connectionsRevision,omitempty" firestore:"connectionsRevision,omitempty"`
	// DedicatedSpace marks a project whose Space was created for it. Only
	// create_cloud_project sets it; a project without it never causes its
	// Space to be deleted.
	DedicatedSpace bool `json:"dedicatedSpace,omitempty" firestore:"dedicatedSpace,omitempty"`

	Coordination              *datatug.WatchCoordination   `json:"coordination,omitempty" firestore:"coordination,omitempty"`
	CoordinationByEnvironment map[string]WatchCoordination `json:"coordinationByEnvironment,omitempty" firestore:"coordinationByEnvironment,omitempty"`

	// Preserve canonical environment metadata through lifecycle serializers that
	// read and replace this existing project DTO.
	EnvironmentOrder      []string               `json:"environmentOrder,omitempty" firestore:"environmentOrder"`
	EnvironmentGeneration int64                  `json:"environmentGeneration,omitempty" firestore:"environmentGeneration"`
	EnvironmentIndex      []dto.EnvironmentBrief `json:"environmentIndex,omitempty" firestore:"environmentIndex"`
	// Environments is the project's environments summary, as in a project
	// file: datatug.EnvironmentsSummary of the stored environments. Every
	// hosted environment write rebuilds it in its own transaction
	// (datatug/datatug-cli#659); it is absent when there are none.
	Environments []*datatug.ProjEnvBrief `json:"environments,omitempty" firestore:"environments,omitempty"`
	Title        string                  `json:"title" firestore:"title"`
	Access       string                  `json:"access,omitempty" firestore:"access,omitempty"`
	UserIDs      []string                `json:"userIDs,omitempty" firestore:"userIDs,omitempty"`
	Created      *Created                `json:"created,omitempty" firestore:"created,omitempty"`
	Storage      string                  `json:"storage,omitempty" firestore:"storage,omitempty"`
	Status       string                  `json:"status,omitempty" firestore:"status,omitempty"`
	GitHub       *GitHubProjectBinding   `json:"github,omitempty" firestore:"github,omitempty"`
	// Archived is set while the project is archived: kept intact, set aside in lists.
	Archived *Created `json:"archived,omitempty" firestore:"archived,omitempty"`
	// CloudProjectSharing holds the share-and-join state of a cloud project.
	CloudProjectSharing
}

// Created holds the creation timestamp of a DataTug record.
type Created struct {
	At time.Time `json:"at" firestore:"at"`
}

// NewProjectKey builds the dalgo key of a project record.
func NewProjectKey(projectID string) *record.Key {
	return record.NewKeyWithParentAndID(GlobalExtensionKey(), ProjectsCollection, projectID)
}

// NewProjectRecord wraps a fresh Project in its dalgo record, returning both
// the record (for database calls) and the DBO (to populate fields on).
func NewProjectRecord(projectID string) (record.Record, *Project) {
	dbo := new(Project)
	return record.NewRecordWithData(NewProjectKey(projectID), dbo), dbo
}

// UserExt is the DataTug extension data of one user: the index of the DataTug
// stores the user can see, and the project briefs inside each of them. It is
// the data of the users/{userID}/ext/datatug record.
type UserExt struct {
	Stores map[string]*StoreBrief `json:"stores,omitempty" firestore:"stores,omitempty"`
}

// StoreBrief is a brief of one store in a user's DataTug index.
type StoreBrief struct {
	Title    string                   `json:"title" firestore:"title"`
	Type     string                   `json:"type" firestore:"type"`
	URL      string                   `json:"url,omitempty" firestore:"url,omitempty"`
	Projects map[string]*ProjectBrief `json:"projects,omitempty" firestore:"projects,omitempty"`
}

// ProjectBrief is a brief of one project in a user's DataTug index.
type ProjectBrief struct {
	// SpaceID, ProjectID and Role are set on the brief of a Space project.
	SpaceID   string `json:"spaceID,omitempty" firestore:"spaceID,omitempty"`
	ProjectID string `json:"projectID,omitempty" firestore:"projectID,omitempty"`
	Role      string `json:"role,omitempty" firestore:"role,omitempty"`

	Title string `json:"title" firestore:"title"`
	// Storage is the id of the store holding the project: FirestoreStoreID or GithubStoreID.
	Storage    string `json:"storage,omitempty" firestore:"storage,omitempty"`
	Access     string `json:"access,omitempty" firestore:"access,omitempty"`
	ProjectAPI string `json:"projectApi,omitempty" firestore:"projectApi,omitempty"`
	Branch     string `json:"branch,omitempty" firestore:"branch,omitempty"`
	Archived   bool   `json:"archived,omitempty" firestore:"archived,omitempty"`
}

// NewUserExtKey builds the dalgo key of a user's DataTug index record:
// users/{userID}/ext/{extID}.
func NewUserExtKey(userID, extID string) *record.Key {
	userKey := record.NewKeyWithID(UsersCollection, userID)
	return record.NewKeyWithParentAndID(userKey, UserExtCollection, extID)
}

// NewUserExtRecord wraps a fresh UserExt in its dalgo record, returning both
// the record and the DBO.
func NewUserExtRecord(userID, extID string) (record.Record, *UserExt) {
	dbo := new(UserExt)
	return record.NewRecordWithData(NewUserExtKey(userID, extID), dbo), dbo
}

// NewGithubProjectID builds the id a GitHub-hosted project is addressed by:
// `repo@org@folder` — the format the web client's parseGithubProjectId()
// expects.
func NewGithubProjectID(org, repo, folder string) string {
	return repo + "@" + org + "@" + folder
}
