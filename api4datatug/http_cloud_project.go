package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/extension"
	"github.com/strongo/validation"
)

// CloudProjectRouteService serves the first-cloud-project create and
// connection commands. *facade4datatug.SharedProjectService implements it
// once ConfigureCloudProjects bound the host's Space port.
type CloudProjectRouteService interface {
	CreateCloudProject(context.Context, facade4datatug.CloudProjectCreateCommand) (facade4datatug.CloudProjectRef, error)
	SaveProjectConnection(context.Context, facade4datatug.ProjectConnectionSaveCommand) (models4datatug.ProjectConnectionSaveResult, error)
}

// CloudProjectRouteOptions bind the cloud project routes. An unbound service
// answers 503 without authentication or storage effects.
type CloudProjectRouteOptions struct {
	Service CloudProjectRouteService
}

// SharedProjectConnectionCatalogReader is optionally implemented by the
// SharedProjectQueryRouteService. When present, connection_catalog serves a
// project's own connections; otherwise it keeps the pinned demo catalog.
type SharedProjectConnectionCatalogReader interface {
	ReadProjectConnectionCatalog(ctx context.Context, actorID, spaceID, projectID string) (facade4datatug.ProjectConnectionCatalog, error)
}

var _ CloudProjectRouteService = (*facade4datatug.SharedProjectService)(nil)
var _ SharedProjectConnectionCatalogReader = (*facade4datatug.SharedProjectService)(nil)

// This factory is deliberately separate from the generic GitHub setup reader.
var clonePublicCloudDemo = githubstore4datatug.ClonePublicDemoForCloud

func registerCloudProjectRoutes(handle extension.HTTPHandleFunc, options CloudProjectRouteOptions) {
	handle(http.MethodPost, "/v0/datatug/projects/create_cloud_project", httpPostCreateCloudProject(options))
	handle(http.MethodPost, "/v0/datatug/connections/save_connection", httpPostSaveProjectConnection(options))
}

// CreateCloudProjectRequest is create_cloud_project's body. It cannot name a
// Space or a Space type: the Space is always new and its type is DataTug's.
type CreateCloudProjectRequest struct {
	CommandID string                                   `json:"commandID"`
	Title     string                                   `json:"title"`
	Source    *models4datatug.GitHubProjectCloneSource `json:"source,omitempty"`
}

func (r CreateCloudProjectRequest) Validate() error {
	if err := models4datatug.ValidateSharedProjectIdentifier(r.CommandID); err != nil {
		return validation.NewErrBadRequestFieldValue("commandID", err.Error())
	}
	if err := models4datatug.ValidateSharedProjectTitle(r.Title); err != nil {
		return validation.NewErrBadRequestFieldValue("title", err.Error())
	}
	if r.Source != nil {
		s := r.Source
		if s.Kind != "github-project" || (models4datatug.CloudProjectCloneSource{RepositoryID: s.RepositoryID, Owner: s.Owner, Name: s.Name, Folder: s.Folder, Branch: s.Branch, Commit: s.Commit, Tree: s.Tree, VersionStatus: "unavailable"}).Validate() != nil {
			return validation.NewErrBadRequestFieldValue("source", "must name an immutable public DataTug demo project")
		}
	}
	return nil
}

func httpPostCreateCloudProject(options CloudProjectRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var request CreateCloudProjectRequest
		ctx, err := verifyAuthenticatedRequestAndDecodeBody(w, r, verify.DefaultJsonWithAuthRequired, &request)
		if err != nil {
			return
		}
		if ctx == nil || ctx.User() == nil || ctx.User().GetUserID() == "" {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		command := facade4datatug.CloudProjectCreateCommand{
			ActorID: ctx.User().GetUserID(), CommandID: request.CommandID, Title: request.Title,
		}
		if request.Source != nil {
			source := *request.Source
			command.Clone = &facade4datatug.CloudProjectClone{Source: source, ReadFiles: func(sourceContext context.Context) (map[string][]byte, error) {
				return clonePublicCloudDemo(sourceContext, source.Commit, source.Tree)
			}}
		}
		response, err := options.Service.CreateCloudProject(ctx, command)
		if err != nil {
			status, code := http.StatusServiceUnavailable, "unavailable"
			switch {
			case errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized):
				status, code = http.StatusForbidden, "unauthorized"
			case errors.Is(err, facade4datatug.ErrSharedProjectConflict):
				status, code = http.StatusConflict, "conflict"
			case errors.Is(err, facade4datatug.ErrSharedProjectInvalid):
				status, code = http.StatusBadRequest, "invalid"
			case errors.Is(err, facade4datatug.ErrCloudProjectDeleted):
				status, code = http.StatusGone, "project_deleted"
			}
			sharedProjectError(w, status, code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(response)
	}
}

// SaveProjectConnectionRequest is save_connection's body.
type SaveProjectConnectionRequest struct {
	Storage     string `json:"storage"`
	SpaceID     string `json:"spaceID"`
	Project     string `json:"project"`
	OperationID string `json:"operationId"`
	IfMatch     string `json:"ifMatch"`
	DemoDB      string `json:"demoDb"`
}

const maxSaveProjectConnectionBytes = 4 << 10

func httpPostSaveProjectConnection(options CloudProjectRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || contentType != "application/json" {
			sharedProjectError(w, http.StatusUnsupportedMediaType, "json_required")
			return
		}
		ctx, err := verifyAuthenticatedRequest(w, r, verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(-1)))
		if err != nil {
			return
		}
		actorID, err := verifiedFirebaseUID(ctx)
		if err != nil {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSaveProjectConnectionBytes))
		var request SaveProjectConnectionRequest
		if err == nil && validateUniqueJSONMembers(body) == nil {
			decoder := json.NewDecoder(bytes.NewReader(body))
			decoder.DisallowUnknownFields()
			if err = decoder.Decode(&request); err == nil {
				err = ensureJSONEnd(decoder)
			}
		} else if err == nil {
			err = errors.New("duplicate JSON members")
		}
		if err != nil || request.Storage != models4datatug.FirestoreStoreID {
			sharedProjectError(w, http.StatusBadRequest, "invalid_connection")
			return
		}
		if _, err := facade4datatug.CloudProjectDemoConnectionID(request.DemoDB); err != nil {
			sharedProjectError(w, http.StatusBadRequest, "unsupported_demo_db")
			return
		}
		result, err := options.Service.SaveProjectConnection(ctx, facade4datatug.ProjectConnectionSaveCommand{
			ActorID: actorID, SpaceID: request.SpaceID, ProjectID: request.Project,
			OperationID: request.OperationID, IfMatch: request.IfMatch, DemoDB: request.DemoDB,
		})
		if err != nil {
			switch {
			case errors.Is(err, facade4datatug.ErrProjectConnectionsUnsupported):
				sharedProjectError(w, http.StatusConflict, "connection_catalog_not_own")
			case errors.Is(err, facade4datatug.ErrSharedProjectQueryInvalid):
				sharedProjectError(w, http.StatusBadRequest, "invalid_connection")
			default:
				writeSharedProjectQueryError(w, err)
			}
			return
		}
		w.Header().Set("ETag", `"`+strconv.FormatInt(result.ConnectionsRevision, 10)+`"`)
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

// writeOwnConnectionCatalog authorizes the read once and serves a project's
// own catalog. It reports false, with the caller authorized, when the project
// keeps the pinned demo catalog. A service without own catalogs is authorized
// through SharedProjectQueryCapabilities, as before.
func writeOwnConnectionCatalog(w http.ResponseWriter, r *http.Request, service SharedProjectQueryRouteService, actorID, spaceID, projectID string) bool {
	reader, ok := service.(SharedProjectConnectionCatalogReader)
	if !ok {
		if _, err := service.SharedProjectQueryCapabilities(r.Context(), actorID, spaceID, projectID); err != nil {
			writeSharedProjectQueryError(w, err)
			return true
		}
		return false
	}
	catalog, err := reader.ReadProjectConnectionCatalog(r.Context(), actorID, spaceID, projectID)
	if err != nil {
		writeSharedProjectQueryError(w, err)
		return true
	}
	if !catalog.Own {
		return false
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(catalog.Revision, 10)+`"`)
	writeGitHubJSON(w, http.StatusOK, catalog)
	return true
}
