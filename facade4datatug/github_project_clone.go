package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"time"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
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
	if c.Source.Project == nil {
		files, err := template4datatug.CloneDemoProject(c.Source.Binding.Folder, id, c.Title, at)
		if err != nil {
			return nil, err
		}
		return c.checkedCloneProof(files)
	}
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
	return c.checkedCloneProof(result)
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
