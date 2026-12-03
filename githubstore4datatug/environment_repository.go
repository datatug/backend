package githubstore4datatug

import (
	"context"
	"encoding/json"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"strings"
)

func AuthorizeEnvironmentRepository(ctx context.Context, provider *githubauth4datatug.Provider, actor string, id int64, owner, name string) (facade4datatug.GitHubEnvironmentRepository, error) {
	if provider == nil {
		return nil, githubauth4datatug.ErrGitHubAppNotConfigured
	}
	client, err := authorizeQueryClient(ctx, provider, actor, githubauth4datatug.RepositoryRef{ID: id, Owner: owner, Name: name}, githubauth4datatug.RepositoryWrite)
	if err != nil {
		return nil, err
	}
	return &queryRepository{client: client}, nil
}
func (r *queryRepository) ReadEnvironmentState(ctx context.Context, actor string, scope dto.EnvironmentScope, head string) (*dto.EnvironmentState, error) {
	var snapshot *ProjectSnapshot
	var err error
	if head == "" {
		snapshot, err = OpenProjectSnapshot(ctx, r.client, *scope.Folder, *scope.ResolvedBranch)
	} else {
		snapshot, err = OpenProjectSnapshotAtHead(ctx, r.client, *scope.Folder, *scope.ResolvedBranch, head)
	}
	if err != nil {
		return nil, err
	}
	return snapshot.EnvironmentState(ctx, actor, scope, true)
}
func (s *ProjectSnapshot) EnvironmentState(ctx context.Context, actor string, scope dto.EnvironmentScope, write bool) (*dto.EnvironmentState, error) {
	content, err := s.ReadFile(ctx, "datatug-project.json")
	if err != nil {
		return nil, err
	}
	var metadata struct {
		EnvironmentOrder []string `json:"environmentOrder"`
	}
	if json.Unmarshal(content, &metadata) != nil {
		return nil, ErrInvalidProjectSnapshot
	}
	environments, err := s.Environments(ctx)
	if err != nil {
		return nil, err
	}
	briefs := make([]dto.EnvironmentBrief, len(environments))
	for i, env := range environments {
		data, err := json.Marshal(env)
		if err == nil && json.Unmarshal(data, &briefs[i]) != nil {
			err = ErrInvalidProjectSnapshot
		}
		if err != nil {
			return nil, err
		}
	}
	return facade4datatug.BuildGitHubEnvironmentState(actor, scope, s.Head, metadata.EnvironmentOrder, briefs, write)
}
func (r *queryRepository) PrepareEnvironment(ctx context.Context, actor string, scope dto.EnvironmentScope, revision, kind, name string, order []string, result dto.EnvironmentOperationResult) (*facade4datatug.GitHubQuerySavePlan, *dto.EnvironmentOperationResult, error) {
	snapshot, err := OpenProjectSnapshot(ctx, r.client, *scope.Folder, *scope.ResolvedBranch)
	if err != nil {
		return nil, nil, err
	}
	state, err := snapshot.EnvironmentState(ctx, actor, scope, true)
	if err != nil {
		return nil, nil, err
	}
	if state.Revision != revision {
		return nil, nil, facade4datatug.ErrEnvironmentConflict
	}
	plan := &facade4datatug.GitHubQuerySavePlan{ExpectedTree: make(map[string]facade4datatug.GitHubQueryExpectedFile), Response: dto.SaveQueryResponse{BranchHead: snapshot.Head}}
	for p, entry := range snapshot.allFiles {
		plan.ExpectedTree[p] = facade4datatug.GitHubQueryExpectedFile{OID: entry.OID, Mode: entry.Mode, Size: entry.Size}
	}
	// The project file is read once: an order save rewrites it, and both kinds
	// rebuild its environments summary in the same commit (datatug/datatug-cli#659).
	projectFile, err := snapshot.ReadFile(ctx, "datatug-project.json")
	if err != nil {
		return nil, nil, err
	}
	var path string
	var content []byte
	if kind == "create-environment" {
		if len(state.Environments) >= 100 {
			return nil, nil, facade4datatug.ErrEnvironmentInvalid
		}
		path = "environments/" + result.EnvironmentID + "/" + result.EnvironmentID + ".env.json"
		if _, exists := snapshot.files[path]; exists {
			return nil, nil, facade4datatug.ErrEnvironmentConflict
		}
		env := new(datatug.Environment)
		env.ID = result.EnvironmentID
		env.Title = name
		content, err = json.MarshalIndent(env, "", "  ")
		state.Environments = append(state.Environments, dto.EnvironmentBrief{ID: result.EnvironmentID, Title: name})
	} else {
		ids := make([]string, len(state.Environments))
		for i, e := range state.Environments {
			ids[i] = e.ID
		}
		if datatug.ValidateEnvironmentPermutation(ids, order) != nil {
			return nil, nil, facade4datatug.ErrEnvironmentInvalid
		}
		path = "datatug-project.json"
		var metadata map[string]json.RawMessage
		if json.Unmarshal(projectFile, &metadata) != nil || metadata == nil {
			return nil, nil, ErrInvalidProjectSnapshot
		}
		metadata["environmentOrder"], _ = json.Marshal(order)
		content, err = json.MarshalIndent(metadata, "", "  ")
		projectFile = content
		state.SavedOrder = order
		state.Order = order
	}
	var after *dto.EnvironmentState
	if err == nil {
		after, err = facade4datatug.BuildGitHubEnvironmentState(actor, scope, snapshot.Head, state.SavedOrder, state.Environments, true)
	}
	var synced []byte
	if err == nil {
		synced, err = syncProjectFileEnvironmentsSummary(projectFile, state.Environments)
	}
	if err != nil {
		return nil, nil, err
	}
	result.AfterStateDigest = facade4datatug.EnvironmentStateDigest(after)
	if synced != nil && path == "datatug-project.json" {
		content, synced = synced, nil
	}
	plan.Changes = append(plan.Changes, facade4datatug.GitHubQueryFileChange{Path: *scope.Folder + "/" + path, Content: content})
	if synced != nil {
		plan.Changes = append(plan.Changes, facade4datatug.GitHubQueryFileChange{Path: *scope.Folder + "/datatug-project.json", Content: synced})
	}
	marker := facade4datatug.EnvironmentMarkerID(result.OperationID)
	plan.Changes = append(plan.Changes, facade4datatug.GitHubQueryFileChange{Path: *scope.Folder + "/.datatug/environment-operations/" + marker + ".json", Content: facade4datatug.EnvironmentOperationMarker(result, state.ScopeBinding)})
	return plan, &result, nil
}
func (r *queryRepository) CreateEnvironmentCommit(ctx context.Context, branch, head, marker string, plan *facade4datatug.GitHubQuerySavePlan) (string, error) {
	return r.CreateQueryCommit(ctx, branch, head, "Save DataTug environments; DataTug-Operation: "+marker, plan)
}
func (r *queryRepository) FindEnvironmentCommit(ctx context.Context, branch, expected, marker string, plan *facade4datatug.GitHubQuerySavePlan, cursor string) (string, string, error) {
	var queue []string
	if cursor != "" {
		if json.Unmarshal([]byte(cursor), &queue) != nil {
			return "", "", ErrGitHubQueryCommitProof
		}
	} else {
		head, err := r.CurrentHead(ctx, branch)
		if err != nil {
			return "", "", err
		}
		queue = []string{head}
	}
	seen := map[string]bool{}
	for len(queue) > 0 && len(seen) < 64 {
		oid := queue[0]
		queue = queue[1:]
		if seen[oid] || strings.EqualFold(oid, expected) {
			continue
		}
		seen[oid] = true
		commit, err := r.client.GetCommit(ctx, oid)
		if err != nil || commit.OID != oid {
			return "", "", ErrGitHubQueryCommitProof
		}
		if commit.Message == "Save DataTug environments; DataTug-Operation: "+marker {
			if len(commit.ParentOIDs) != 1 || !strings.EqualFold(commit.ParentOIDs[0], expected) || r.verifyQueryCommit(ctx, commit, plan) != nil {
				return "", "", ErrGitHubQueryCommitProof
			}
			return oid, "", nil
		}
		queue = append(queue, commit.ParentOIDs...)
	}
	if len(queue) > 0 {
		b, _ := json.Marshal(queue)
		return "", string(b), nil
	}
	return "", "", nil
}
func AuthorizeEnvironmentReadRepository(ctx context.Context, provider *githubauth4datatug.Provider, actor string, id int64, owner, name string) (facade4datatug.GitHubEnvironmentRepository, error) {
	if provider == nil {
		return nil, githubauth4datatug.ErrGitHubAppNotConfigured
	}
	client, err := authorizeQueryClient(ctx, provider, actor, githubauth4datatug.RepositoryRef{ID: id, Owner: owner, Name: name}, githubauth4datatug.RepositoryRead)
	if err != nil {
		return nil, err
	}
	return &queryRepository{client: client}, nil
}
func (r *queryRepository) VerifyEnvironmentProjectIdentity(ctx context.Context, scope dto.EnvironmentScope, head, projectID string) error {
	snapshot, err := OpenProjectSnapshotAtHead(ctx, r.client, *scope.Folder, *scope.ResolvedBranch, head)
	if err != nil {
		return err
	}
	summary, err := snapshot.ProjectSummary(ctx)
	if err != nil {
		return err
	}
	var identity struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(summary, &identity) != nil || identity.ID != projectID {
		return ErrInvalidProjectSnapshot
	}
	return nil
}

// syncProjectFileEnvironmentsSummary rebuilds the project file's environments
// summary from the environments after the change, keeping every other member.
// It returns the rewritten project file, or nil when the summary is in sync.
func syncProjectFileEnvironmentsSummary(projectFile []byte, briefs []dto.EnvironmentBrief) ([]byte, error) {
	environments := make(datatug.Environments, len(briefs))
	for i, brief := range briefs {
		environments[i] = &datatug.Environment{ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: brief.ID, Title: brief.Title}}}
	}
	synced, changed, err := datatug.SyncProjectFileJSONEnvironments(projectFile, environments)
	if err != nil {
		return nil, ErrInvalidProjectSnapshot
	}
	if !changed {
		return nil, nil
	}
	return synced, nil
}
