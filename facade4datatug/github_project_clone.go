package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// Clone and setup proofs remain below Firestore's document limit, with room
// reserved for generated setup files, operation metadata and field overhead.
const (
	MaxGitHubCloneBytes          = 600 * 1024
	MaxGitHubSetupProofBytes     = 850 * 1024
	MaxGitHubSetupOperationBytes = 900 * 1024
)

func (c GitHubProjectCreateCommand) validSource() bool {
	if c.Source.Project == nil {
		return c.Source.TemplateID == template4datatug.DemoProjectID && c.Source.TemplateCommit == template4datatug.DemoProjectCommit
	}
	p := c.Source.Project
	return p.Kind == "github-project" && p.RepositoryID > 0 && p.Owner != "" && p.Name != "" && template4datatug.ValidateFolder(p.Folder) == nil && p.Branch != "" && gitHubCommitOID.MatchString(p.Commit) && gitHubCommitOID.MatchString(p.Tree) && c.Source.TemplateID == "github-project" && c.Source.TemplateCommit == p.Commit && c.ReadSource != nil
}

func (c GitHubProjectCreateCommand) cloneFiles(ctx context.Context, id string, at time.Time) (map[string][]byte, error) {
	var files map[string][]byte
	var err error
	if c.Source.Project == nil {
		files, err = template4datatug.CloneDemoProject(c.Source.Binding.Folder, id, c.Title, at)
	} else {
		files, err = c.projectCloneFiles(ctx, id, at)
	}
	if err != nil {
		return nil, err
	}
	// Every clone, of the template or of another project, starts in sync.
	if err = syncClonedEnvironmentsSummary(files, c.Source.Binding.Folder); err != nil {
		return nil, err
	}
	return c.checkedCloneProof(files)
}

func (c GitHubProjectCreateCommand) projectCloneFiles(ctx context.Context, id string, at time.Time) (map[string][]byte, error) {
	files, err := c.ReadSource(ctx)
	if err != nil {
		return nil, err
	}
	if err := template4datatug.StampClonedQueryCreation(files, at); err != nil {
		return nil, ErrGitHubProjectInvalid
	}
	var manifest map[string]json.RawMessage
	if json.Unmarshal(files["datatug-project.json"], &manifest) != nil || manifest == nil {
		return nil, ErrGitHubProjectInvalid
	}
	for key, value := range map[string]any{"id": id, "title": c.Title, "access": "protected", "created": map[string]string{"at": at.UTC().Format(time.RFC3339Nano)}} {
		manifest[key], _ = json.Marshal(value)
	}
	files["datatug-project.json"], _ = json.MarshalIndent(manifest, "", "  ")
	result := make(map[string][]byte, len(files))
	for name, content := range files {
		result[path.Join(c.Source.Binding.Folder, name)] = content
	}
	return result, nil
}

// syncClonedEnvironmentsSummary rebuilds the cloned project file's
// environments summary from the cloned environments folder
// (datatug/datatug-cli#659), so a project created from a template or another
// project never starts with a drifted summary. Only that member's bytes change.
func syncClonedEnvironmentsSummary(files map[string][]byte, folder string) error {
	// An environment is environments/<id>/<id>.env.json, or else
	// environments/<id>/environment-summary.json, as core's file store reads it.
	prefix := path.Join(folder, "environments") + "/"
	bodies := map[string][]byte{}
	for name, content := range files {
		rest, ok := strings.CutPrefix(name, prefix)
		parts := strings.Split(rest, "/")
		if !ok || len(parts) != 2 {
			continue
		}
		if parts[1] == parts[0]+".env.json" || parts[1] == "environment-summary.json" && bodies[parts[0]] == nil {
			bodies[parts[0]] = content
		}
	}
	environments := make(datatug.Environments, 0, len(bodies))
	for id, content := range bodies {
		env := new(datatug.Environment)
		if json.Unmarshal(content, env) != nil || env.ID != "" && env.ID != id {
			return ErrGitHubProjectInvalid
		}
		env.ID = id // a file may omit it: core's file store takes the folder name
		environments = append(environments, env)
	}
	manifest := path.Join(folder, "datatug-project.json")
	if len(files[manifest]) > datatug.MaxProjectFileJSONSize {
		return ErrGitHubProjectInvalid
	}
	synced, changed, err := datatug.SyncProjectFileJSONEnvironmentsSummary(files[manifest], environments)
	if err != nil {
		return ErrGitHubProjectInvalid
	}
	if changed {
		files[manifest] = synced
	}
	return nil
}

func (c GitHubProjectCreateCommand) checkedCloneProof(result map[string][]byte) (map[string][]byte, error) {
	// Include operation and source metadata, with 64 KiB reserved for generated
	// setup files and PR evidence, before paid capacity can be reserved.
	proof, err := json.Marshal(struct {
		Files   map[string][]byte
		Command githubProjectCreateProof
	}{result, githubProjectCreateProof{ActorID: c.ActorID, SpaceID: c.SpaceID, OperationID: c.OperationID, Source: c.Source}})
	if err != nil || len(proof)+64*1024 > MaxGitHubSetupOperationBytes {
		return nil, ErrGitHubProjectInvalid
	}
	return result, nil
}

// githubProjectCreateProof contains serializable admission evidence only.
type githubProjectCreateProof struct {
	ActorID, SpaceID, OperationID string
	Source                        models4datatug.GitHubCreateSource
}

var ErrGitHubSourceTooLarge = errors.New("private GitHub clone source exceeds 32 files")
