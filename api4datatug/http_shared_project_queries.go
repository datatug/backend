package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

const sharedQueryBodyLimit = models4datatug.MaxSharedProjectQueryBytes

type SharedProjectQueryRouteOptions struct {
	Service SharedProjectQueryRouteService
}

type SharedProjectQueryRouteService interface {
	ReadSharedProjectQuery(context.Context, string, string, string, string, string) (*facade4datatug.SharedProjectQueryReadResult, error)
	ListSharedProjectQueries(context.Context, string, string, string) ([]datatug.QueryDefWithFolderPath, error)
	SaveSharedProjectQuery(context.Context, string, string, dto.SaveQueryRequest) (*dto.SaveQueryResponse, error)
	SharedProjectQueryCapabilities(context.Context, string, string, string) (dto.ProjectCapabilities, error)
	ReadSharedProjectSummary(context.Context, string, string, string) (json.RawMessage, error)
}

type sharedProjectQuerySaveRequest struct {
	SpaceID string `json:"spaceID"`
	dto.SaveQueryRequest
}

func (v *sharedProjectQuerySaveRequest) UnmarshalJSON(data []byte) error {
	if validateUniqueJSONMembers(data) != nil {
		return errors.New("invalid shared query request")
	}
	type raw sharedProjectQuerySaveRequest
	var parsed raw
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&parsed); err != nil || ensureJSONEnd(decoder) != nil {
		return errors.New("invalid shared query request")
	}
	if models4datatug.ValidateSharedProjectIdentifier(parsed.SpaceID) != nil || parsed.StoreID != models4datatug.FirestoreStoreID || parsed.Validate() != nil || parsed.Branch != "" || parsed.ExpectedBranchHead != "" {
		return errors.New("invalid shared query request")
	}
	*v = sharedProjectQuerySaveRequest(parsed)
	return nil
}

func sharedProjectQueryScope(r *http.Request, allowed ...string) (url.Values, error) {
	values, err := strictActivityQuery(r, allowed...)
	if err != nil || !singleQueryValue(values, "storage") || values.Get("storage") != models4datatug.FirestoreStoreID ||
		!singleQueryValue(values, "spaceID") || !singleQueryValue(values, "project") ||
		models4datatug.ValidateSharedProjectIdentifier(values.Get("spaceID")) != nil || models4datatug.ValidateSharedProjectIdentifier(values.Get("project")) != nil {
		return nil, errors.New("invalid shared project scope")
	}
	return values, nil
}

func withSharedProjectQuery(options SharedProjectQueryRouteOptions, allowed []string, operation func(http.ResponseWriter, *http.Request, string, string, string, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "shared_query_unavailable")
			return
		}
		query, err := sharedProjectQueryScope(r, allowed...)
		if err != nil {
			sharedProjectError(w, http.StatusBadRequest, "invalid_project_scope")
			return
		}
		ctx, err := verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
		if err != nil {
			return
		}
		actorID, err := verifiedFirebaseUID(ctx)
		if err != nil {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		operation(w, r.WithContext(ctx), actorID, query.Get("spaceID"), query.Get("project"), query.Get("id"))
	}
}

func httpGetSharedProjectSummary(options SharedProjectQueryRouteOptions) http.HandlerFunc {
	return withSharedProjectQuery(options, []string{"storage", "spaceID", "project"}, func(w http.ResponseWriter, r *http.Request, actorID, spaceID, projectID, _ string) {
		result, err := options.Service.ReadSharedProjectSummary(r.Context(), actorID, spaceID, projectID)
		if err != nil {
			writeSharedProjectQueryError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}

func httpGetSharedProjectCapabilities(options SharedProjectQueryRouteOptions) http.HandlerFunc {
	return withSharedProjectQuery(options, []string{"storage", "spaceID", "project"}, func(w http.ResponseWriter, r *http.Request, actorID, spaceID, projectID, _ string) {
		result, err := options.Service.SharedProjectQueryCapabilities(r.Context(), actorID, spaceID, projectID)
		if err != nil {
			writeSharedProjectQueryError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}

func httpGetSharedProjectAllQueries(options SharedProjectQueryRouteOptions) http.HandlerFunc {
	return withSharedProjectQuery(options, []string{"storage", "spaceID", "project"}, func(w http.ResponseWriter, r *http.Request, actorID, spaceID, projectID, _ string) {
		queries, err := options.Service.ListSharedProjectQueries(r.Context(), actorID, spaceID, projectID)
		if err != nil {
			writeSharedProjectQueryError(w, err)
			return
		}
		var declarations []string
		if source, ok := options.Service.(interface {
			ListSharedProjectQueryFolders(context.Context, string, string, string) ([]string, error)
		}); ok {
			declarations, err = source.ListSharedProjectQueryFolders(r.Context(), actorID, spaceID, projectID)
			if err != nil {
				writeSharedProjectQueryError(w, err)
				return
			}
		}
		folder := buildSharedQueryFolder(queries, declarations...)
		writeGitHubJSON(w, http.StatusOK, folder)
	})
}

func buildSharedQueryFolder(queries []datatug.QueryDefWithFolderPath, declarations ...string) *githubstore4datatug.QueryFolder {
	root := &githubstore4datatug.QueryFolder{ID: "~"}
	folders := map[string]*githubstore4datatug.QueryFolder{"": root}
	sort.Slice(queries, func(i, j int) bool {
		if queries[i].FolderPath != queries[j].FolderPath {
			return queries[i].FolderPath < queries[j].FolderPath
		}
		return queries[i].ID < queries[j].ID
	})
	for _, query := range queries {
		folderPath := query.FolderPath
		if folderPath == "~" {
			folderPath = ""
		}
		parent := root
		var current string
		if folderPath != "" {
			for _, segment := range strings.Split(folderPath, "/") {
				if current == "" {
					current = segment
				} else {
					current = path.Join(current, segment)
				}
				child := folders[current]
				if child == nil {
					child = &githubstore4datatug.QueryFolder{ID: segment}
					folders[current] = child
					parent.Folders = append(parent.Folders, child)
				}
				parent = child
			}
		}
		item := query.QueryDef
		item.Text = ""
		encoded, err := json.Marshal(item)
		if err == nil {
			parent.Items = append(parent.Items, encoded)
		}
	}
	for _, declaration := range declarations {
		parent := root
		current := ""
		for _, segment := range strings.Split(declaration, "/") {
			if current != "" {
				current += "/"
			}
			current += segment
			child := folders[current]
			if child == nil {
				child = &githubstore4datatug.QueryFolder{ID: segment}
				folders[current] = child
				parent.Folders = append(parent.Folders, child)
			}
			parent = child
		}
	}
	var ordered func(*githubstore4datatug.QueryFolder)
	ordered = func(folder *githubstore4datatug.QueryFolder) {
		sort.Slice(folder.Folders, func(i, j int) bool { return folder.Folders[i].ID < folder.Folders[j].ID })
		for _, child := range folder.Folders {
			ordered(child)
		}
	}
	ordered(root)
	return root
}

func httpGetSharedProjectQueryRevision(options SharedProjectQueryRouteOptions) http.HandlerFunc {
	return withSharedProjectQuery(options, []string{"storage", "spaceID", "project", "id"}, func(w http.ResponseWriter, r *http.Request, actorID, spaceID, projectID, location string) {
		folder, id, ok := sharedQueryLocation(location)
		if !ok {
			sharedProjectError(w, http.StatusBadRequest, "invalid_query")
			return
		}
		result, err := options.Service.ReadSharedProjectQuery(r.Context(), actorID, spaceID, projectID, folder, id)
		if err != nil {
			writeSharedProjectQueryError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}

func sharedQueryLocation(location string) (folder, id string, ok bool) {
	if location == "" || strings.HasPrefix(location, "/") || strings.HasSuffix(location, "/") || strings.ContainsAny(location, "\\") || path.Clean(location) != location {
		return "", "", false
	}
	parts := strings.Split(location, "/")
	id = parts[len(parts)-1]
	folder = "~"
	if len(parts) > 1 {
		folder = strings.Join(parts[:len(parts)-1], "/")
	}
	for _, part := range parts {
		if !sharedQueryPathSegment(part) {
			return "", "", false
		}
	}
	return folder, id, true
}

func sharedQueryPathSegment(segment string) bool {
	if segment == "" {
		return false
	}
	for _, char := range segment {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-' {
			continue
		}
		return false
	}
	return true
}

func httpGetSharedProjectConnectionCatalog(options SharedProjectQueryRouteOptions) http.HandlerFunc {
	return withSharedProjectQuery(options, []string{"storage", "spaceID", "project"}, func(w http.ResponseWriter, r *http.Request, actorID, spaceID, projectID, _ string) {
		if writeOwnConnectionCatalog(w, r, options.Service, actorID, spaceID, projectID) {
			return
		}
		content, err := sharedPublicConnectionCatalog()
		if err != nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "connection_catalog_unavailable")
			return
		}
		writeGitHubJSON(w, http.StatusOK, json.RawMessage(content))
	})
}

// The existing query API is shared by GitHub and Space-owned Firestore
// projects. Keep the browser routes stable and select the storage adapter from
// the explicit storage discriminator; each adapter then applies its own
// authorization and strict request contract.
func projectReadHandler(github, shared http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			sharedProjectError(w, http.StatusBadRequest, "invalid_project_scope")
			return
		}
		if _, hasStorage := values["storage"]; hasStorage && !singleQueryValue(values, "storage") {
			sharedProjectError(w, http.StatusBadRequest, "invalid_project_scope")
			return
		}
		if values.Get("storage") == models4datatug.FirestoreStoreID {
			shared(w, r)
			return
		}
		github(w, r)
	}
}

func httpGetProjectCapabilities(githubOptions GitHubProjectRouteOptions, sharedOptions SharedProjectQueryRouteOptions) http.HandlerFunc {
	return projectReadHandler(httpGetGitHubProjectCapabilities(githubOptions), httpGetSharedProjectCapabilities(sharedOptions))
}

func httpGetProjectSummary(githubOptions GitHubProjectRouteOptions, sharedOptions SharedProjectQueryRouteOptions) http.HandlerFunc {
	return projectReadHandler(httpGetGitHubProjectSummary(githubOptions), httpGetSharedProjectSummary(sharedOptions))
}

func httpGetProjectConnectionCatalog(githubOptions GitHubProjectRouteOptions, sharedOptions SharedProjectQueryRouteOptions) http.HandlerFunc {
	return projectReadHandler(httpGetGitHubConnectionCatalog(githubOptions), httpGetSharedProjectConnectionCatalog(sharedOptions))
}

func httpGetProjectAllQueries(githubOptions GitHubProjectRouteOptions, sharedOptions SharedProjectQueryRouteOptions) http.HandlerFunc {
	return projectReadHandler(httpGetGitHubAllQueries(githubOptions), httpGetSharedProjectAllQueries(sharedOptions))
}

func httpGetProjectQueryRevision(githubOptions GitHubProjectRouteOptions, sharedOptions SharedProjectQueryRouteOptions) http.HandlerFunc {
	return projectReadHandler(httpGetGitHubQueryRevision(githubOptions), httpGetSharedProjectQueryRevision(sharedOptions))
}

func httpPostSaveQuery(githubOptions GitHubProjectRouteOptions, sharedOptions SharedProjectQueryRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > maxSaveGitHubQueryRequestBytes {
			sharedProjectError(w, http.StatusRequestEntityTooLarge, "query_too_large")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSaveGitHubQueryRequestBytes))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				sharedProjectError(w, http.StatusRequestEntityTooLarge, "query_too_large")
			} else {
				sharedProjectError(w, http.StatusBadRequest, "invalid_query")
			}
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if validateUniqueJSONMembers(body) != nil {
			sharedProjectError(w, http.StatusBadRequest, "invalid_query")
			return
		}
		var envelope map[string]json.RawMessage
		if json.Unmarshal(body, &envelope) == nil {
			var storage string
			if json.Unmarshal(envelope["storage"], &storage) == nil && storage == models4datatug.FirestoreStoreID {
				httpPostSharedProjectQuery(sharedOptions)(w, r)
				return
			}
		}
		httpPostGitHubSaveQuery(githubOptions)(w, r)
	}
}

var sharedCatalogOnce sync.Once
var sharedCatalog []byte
var sharedCatalogErr error
var demoProjectFiles = template4datatug.DemoProjectFiles

var sharedPublicConnectionCatalog = func() ([]byte, error) {
	sharedCatalogOnce.Do(func() {
		files, err := demoProjectFiles("datatug")
		if err != nil {
			sharedCatalogErr = err
			return
		}
		content := files["datatug/connections/demo-db.json"]
		if len(content) == 0 || len(content) > 256<<10 || !json.Valid(content) {
			sharedCatalogErr = errors.New("invalid pinned public connection catalog")
			return
		}
		sharedCatalog = append([]byte(nil), content...)
	})
	return append([]byte(nil), sharedCatalog...), sharedCatalogErr
}

func httpPostSharedProjectQuery(options SharedProjectQueryRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "shared_query_unavailable")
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
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, sharedQueryBodyLimit))
		if err != nil || validateUniqueJSONMembers(body) != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				sharedProjectError(w, http.StatusRequestEntityTooLarge, "query_too_large")
			} else {
				sharedProjectError(w, http.StatusBadRequest, "invalid_query")
			}
			return
		}
		var request sharedProjectQuerySaveRequest
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || ensureJSONEnd(decoder) != nil {
			sharedProjectError(w, http.StatusBadRequest, "invalid_query")
			return
		}
		response, err := options.Service.SaveSharedProjectQuery(ctx, actorID, request.SpaceID, request.SaveQueryRequest)
		if err != nil {
			writeSharedProjectQueryError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, response)
	}
}

func writeSharedProjectQueryError(w http.ResponseWriter, err error) {
	if errors.Is(err, datatug.ErrProjectUsageIncomplete) || errors.Is(err, datatug.ErrProjectObjectReferenced) {
		projectLifecycleHTTPError(w, err)
		return
	}
	status, code := http.StatusServiceUnavailable, "shared_query_unavailable"
	switch {
	case errors.Is(err, facade4datatug.ErrSharedProjectNotFound):
		status, code = http.StatusNotFound, "project_not_found"
	case errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized), errors.Is(err, facade4datatug.ErrBusinessServiceEnded):
		status, code = http.StatusForbidden, "project_denied"
	case errors.Is(err, facade4datatug.ErrSharedProjectQueryInvalid), errors.Is(err, dto.ErrUnsupportedCapability):
		status, code = http.StatusBadRequest, "invalid_query"
	case errors.Is(err, facade4datatug.ErrSharedProjectQueryConflict), errors.Is(err, dto.ErrOperationConflict), errors.Is(err, dto.ErrQueryRevisionConflict):
		status, code = http.StatusConflict, "conflict"
	case errors.Is(err, context.Canceled):
		status, code = http.StatusRequestTimeout, "request_canceled"
	}
	sharedProjectError(w, status, code)
}

var _ SharedProjectQueryRouteService = (*facade4datatug.SharedProjectService)(nil)
