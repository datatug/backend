package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type teamProjectsRequest struct {
	ExpectedActor string           `json:"expectedActor"`
	TeamID        string           `json:"teamID,omitempty"`
	ProjectRef    m.TeamProjectRef `json:"projectRef,omitempty"`
	Linked        *bool            `json:"linked,omitempty"`
}

func (r *teamProjectsRequest) Validate() error {
	if r.ExpectedActor == "" {
		return errors.New("expectedActor required")
	}
	return nil
}
func (r *teamProjectsRequest) UnmarshalJSON(b []byte) error {
	if validateUniqueJSONMembers(b) != nil {
		return errors.New("duplicate JSON fields")
	}
	type raw teamProjectsRequest
	var value raw
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&value); err != nil {
		return err
	}
	if err := ensureJSONEnd(d); err != nil {
		return err
	}
	*r = teamProjectsRequest(value)
	return nil
}

type cloudTeamProjectReader interface {
	ReadCloudTeamProject(context.Context, dal.ReadTransaction, string, m.TeamProjectRef) (string, error)
}
type nativeGitHubTeamReader interface {
	ResolveGitHubProjectInTransaction(context.Context, dal.ReadTransaction, string, int64, string, string, string) (facade4datatug.GitHubProjectAccess, error)
}

type nativeSpaceProjectLister interface {
	ListSpaceProjects(context.Context, string, string) ([]m.SpaceProjectListing, error)
}

type nativeSpaceLegacyGuard interface {
	GuardLegacySpaceAssociation(context.Context, string, string, m.TeamProjectRef) error
}

var openPublicTeamProjectSnapshot = githubstore4datatug.OpenPublicProjectSnapshot

func teamProjectReader(options RouteOptions) facade4datatug.TeamProjectReader {
	return func(ctx context.Context, tx dal.ReadTransaction, actor string, ref m.TeamProjectRef) (string, error) {
		// Archival in the viewer's existing index is a visibility veto only;
		// an index entry never proves access to the project itself.
		r, index := m.NewUserExtRecord(actor, "datatug")
		if err := tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
			return "", err
		}
		for _, storeID := range []string{ref.StoreID, m.GithubStoreID} {
			if store := index.Stores[storeID]; store != nil {
				for key, brief := range store.Projects {
					if brief != nil && brief.SpaceID == ref.SpaceID && (key == ref.ProjectID || brief.ProjectID == ref.ProjectID) && brief.Archived {
						return "", facade4datatug.ErrTeamDenied
					}
				}
			}
		}
		if ref.StoreID == m.FirestoreStoreID {
			if ref.SpaceID == "" {
				return (*facade4datatug.SharedProjectService)(nil).ReadCloudTeamProject(ctx, tx, actor, ref)
			}
			reader, ok := options.SharedProjectQueries.Service.(cloudTeamProjectReader)
			if !ok {
				return "", facade4datatug.ErrSharedProjectUnavailable
			}
			return reader.ReadCloudTeamProject(ctx, tx, actor, ref)
		}
		repo, owner, folder, ok := parseGitHubProjectKey(ref.ProjectID)
		if !ok {
			return "", facade4datatug.ErrSharedProjectInvalid
		}
		scope := dto.EnvironmentScope{StoreID: m.GithubStoreID, ProjectID: ref.ProjectID}
		if ref.Branch != "" {
			scope.Branch = &ref.Branch
		}
		var snapshot *githubstore4datatug.ProjectSnapshot
		err := facade4datatug.ErrSharedProjectUnauthorized
		if ref.ProjectAPI != "cloud" {
			snapshot, _, err = openPublicTeamProjectSnapshot(ctx, scope, owner, repo, folder)
		}
		if err != nil {
			if options.GitHubProjects.provider() == nil || options.GitHubProjects.service() == nil {
				return "", facade4datatug.ErrSharedProjectUnauthorized
			}
			selected, _, _, e := authorizeRegisteredGitHubProject(ctx, options.GitHubProjects, actor, repo, owner, folder)
			if e != nil {
				return "", facade4datatug.ErrSharedProjectUnauthorized
			}
			branch := ref.Branch
			if branch == "" {
				branch = selected.DefaultBranch
			}
			snapshot, e = openAuthorizedGitHubSnapshot(ctx, options.GitHubProjects, actor, ref.ProjectID, branch)
			if e != nil {
				return "", facade4datatug.ErrSharedProjectUnauthorized
			}
			native, ok := options.GitHubProjects.service().(nativeGitHubTeamReader)
			if !ok {
				return "", facade4datatug.ErrSharedProjectUnavailable
			}
			access, e := native.ResolveGitHubProjectInTransaction(ctx, tx, actor, selected.ID, owner, repo, folder)
			if e != nil {
				return "", e
			}
			r, p := m.NewSharedLinkedProjectRecord(access.SpaceID, access.SharedProjectID)
			if e = tx.Get(ctx, r); e != nil {
				return "", e
			}
			if p.Archived != nil {
				return "", facade4datatug.ErrTeamDenied
			}
		}
		raw, err := snapshot.ProjectSummary(ctx)
		if err != nil {
			return "", err
		}
		var summary struct {
			Title    string          `json:"title"`
			Archived json.RawMessage `json:"archived"`
			Status   string          `json:"status"`
		}
		if json.Unmarshal(raw, &summary) != nil {
			return "", facade4datatug.ErrSharedProjectUnavailable
		}
		if len(summary.Archived) > 0 && string(summary.Archived) != "null" && string(summary.Archived) != "false" || summary.Status == "archived" || summary.Status == "deleted" {
			return "", facade4datatug.ErrTeamDenied
		}
		return summary.Title, nil
	}
}

func httpTeamProjects(options RouteOptions, operation string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		var request teamProjectsRequest
		ctx, err := verifyAuthenticatedRequestAndDecodeBody(w, r, verify.DefaultJsonWithAuthRequired, &request)
		if err != nil {
			return
		}
		if ctx == nil || ctx.User() == nil || ctx.User().GetUserID() == "" {
			sharedProjectError(w, 401, "unauthorized")
			return
		}
		actor := ctx.User().GetUserID()
		if actor != request.ExpectedActor {
			sharedProjectError(w, 409, "actor_changed")
			return
		}
		if operation != "team_projects" && request.ProjectRef.Validate() != nil {
			sharedProjectError(w, 400, "unsupported_ref")
			return
		}
		if operation != "project_teams" && m.ValidateSharedProjectIdentifier(request.TeamID) != nil {
			sharedProjectError(w, 400, "invalid_team")
			return
		}
		if operation == "set_project_team" && request.Linked == nil {
			sharedProjectError(w, 400, "invalid_linked")
			return
		}
		db, err := facade.GetSneatDB(ctx)
		if err != nil {
			sharedProjectError(w, 503, "unavailable")
			return
		}
		service := facade4datatug.TeamProjectsService{DB: db, ReadProject: teamProjectReader(options)}
		var response any
		switch operation {
		case "team_projects":
			var projects []m.TeamProjectAssociation
			projects, err = service.TeamProjects(ctx, actor, request.TeamID)
			rows := make([]map[string]any, 0, len(projects))
			seen := map[string]bool{}
			if native, ok := options.SharedProjectQueries.Service.(nativeSpaceProjectLister); ok && err == nil {
				var listed []m.SpaceProjectListing
				listed, err = native.ListSpaceProjects(ctx, actor, request.TeamID)
				if err == nil {
					for _, p := range listed {
						seen[p.ProjectRef.Key()] = true
						rows = append(rows, map[string]any{"ref": p.ProjectRef, "title": p.Title, "accessRequired": p.AccessRequired})
					}
				}
			}
			for _, p := range projects {
				if !seen[p.Ref.Key()] {
					rows = append(rows, map[string]any{"ref": p.Ref, "title": p.Title, "accessRequired": false})
				}
			}
			response = map[string]any{"projects": rows}
		case "project_teams":
			response, err = service.ProjectTeams(ctx, actor, request.ProjectRef)
		case "set_project_team":
			if guard, ok := options.SharedProjectQueries.Service.(nativeSpaceLegacyGuard); ok {
				if e := guard.GuardLegacySpaceAssociation(ctx, actor, request.TeamID, request.ProjectRef); e != nil {
					writeSpaceAccessError(w, e)
					return
				}
			}
			err = service.SetProjectTeam(ctx, actor, request.TeamID, request.ProjectRef, *request.Linked)
			response = map[string]any{"teamID": request.TeamID, "linked": *request.Linked}
		}
		if err != nil {
			status, code := 503, "unavailable"
			if errors.Is(err, facade4datatug.ErrTeamDenied) || errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) || errors.Is(err, facade4datatug.ErrProjectNotFound) {
				status, code = 403, "denied"
			}
			if errors.Is(err, facade4datatug.ErrTeamLimit) {
				status, code = 409, "team_limit"
			}
			sharedProjectError(w, status, code)
			return
		}
		writeGitHubJSON(w, http.StatusOK, response)
	}
}
