package githubstore4datatug

import (
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/template4datatug"
)

// verifiedTemplateCloneLimit derives an exact allowance only for the embedded,
// independently hash-verified source template. Arbitrary projects retain the
// generic limit and path policy, including modified copies of the template.
func (s *ProjectSnapshot) verifiedTemplateCloneLimit() (int, bool) {
	if (s.Head != template4datatug.DemoProjectCommit && s.Head != template4datatug.CloudDemoProjectCommit) || s.Folder != template4datatug.DemoProjectID {
		return facade4datatug.MaxGitHubCloneBytes, false
	}
	client, ok := s.client.(interface {
		Scope() githubauth4datatug.RepositoryScope
	})
	if !ok {
		return facade4datatug.MaxGitHubCloneBytes, false
	}
	scope := client.Scope().Repository
	if scope.ID != 330379815 || scope.Owner != "datatug" || scope.Name != "datatug-demo-project" {
		return facade4datatug.MaxGitHubCloneBytes, false
	}
	readFiles := template4datatug.DemoProjectFiles
	if s.Head == template4datatug.CloudDemoProjectCommit {
		readFiles = template4datatug.CloudDemoProjectFiles
	}
	files, err := readFiles(template4datatug.DemoProjectID)
	if err != nil || len(files) != len(s.files) {
		return facade4datatug.MaxGitHubCloneBytes, false
	}
	expected := make(map[string][]byte, len(files))
	for name, content := range files {
		relative := strings.TrimPrefix(name, template4datatug.DemoProjectID+"/")
		entry, exists := s.files[relative]
		if !exists || entry.Type != "blob" || entry.Mode != "100644" || entry.Size != int64(len(content)) || !gitBlobOIDMatches(entry.OID, content) {
			return facade4datatug.MaxGitHubCloneBytes, false
		}
		expected[relative] = content
	}
	// The existing meaning adapter can expand bare IDs into pinned source URIs.
	// Derive the post-rewrite cap from these same verified source bytes, without
	// introducing slack or relaxing the rewrite's own validation.
	validRewrite := s.rewriteCloneMeaningUses(expected) == nil
	limit := 0
	for name, content := range expected {
		limit += len(name) + len(content)
	}
	return max(limit, facade4datatug.MaxGitHubCloneBytes), validRewrite
}
