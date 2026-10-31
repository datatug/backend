package githubstore4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/datatug/backend/facade4datatug"
	"gopkg.in/yaml.v3"
	"io"
	"path"
	"regexp"
	"strings"
)

// PrivateCloneFiles bounds the per-blob provider reader to 32 source files.
// Large public demo projects use a single archive request instead.
func (s *ProjectSnapshot) PrivateCloneFiles(ctx context.Context, tree string) (map[string][]byte, error) {
	if s == nil {
		return nil, ErrInvalidProjectSnapshot
	}
	if len(s.files) > 32 {
		return nil, ErrCloneSourceTooLarge
	}
	return s.CloneFiles(ctx, tree)
}

var ErrCloneSourceTooLarge = errors.New("GitHub source project exceeds 32 files; private archive cloning is required")

// CloneFiles exports only declarative project content from the pinned tree.
// Provider workflows, executables, credentials and arbitrary repository files
// never become part of the destination setup proof.
func (s *ProjectSnapshot) CloneFiles(ctx context.Context, tree string) (map[string][]byte, error) {
	return s.cloneFiles(ctx, tree, false)
}

// publicCloud is used only after the fixed canonical public repository's
// mainline proof. It never changes private cloning or GitHub setup budgets.
func (s *ProjectSnapshot) cloneFiles(ctx context.Context, tree string, publicCloud bool) (map[string][]byte, error) {
	if s == nil || tree == "" || !strings.EqualFold(s.tree, tree) {
		return nil, ErrInvalidProjectSnapshot
	}
	result := make(map[string][]byte)
	maxBytes, verifiedTemplate := 8<<20, false
	if !publicCloud {
		maxBytes, verifiedTemplate = s.verifiedTemplateCloneLimit()
		if !verifiedTemplate {
			maxBytes = facade4datatug.MaxGitHubCloneBytes
		}
	}
	total := 0
	for name := range s.files {
		if len(name) > 1024 || strings.Count(name, "/") > 32 {
			return nil, ErrInvalidProjectSnapshot
		}
		allowed := verifiedTemplate || name == "datatug-project.json" || name == "README.md" || name == cloneMeaningUsesFile
		for _, root := range []string{"queries/", "environments/", "dbservers/", "dbs/", "boards/", "connections/", "data/", "dbmodels/", "entities/", "fixtures/", "policies/", "recordsets/", "datasources/", "checks/", "scenarios/"} {
			allowed = allowed || strings.HasPrefix(name, root)
		}
		if publicCloud {
			allowed = allowed || name == "datatug-meanings.json"
			for _, root := range []string{"cards/", "validators/", "query-validators/", "training/", "challenges/", "graphs/", "walkthroughs/"} {
				allowed = allowed || strings.HasPrefix(name, root)
			}
		}
		ext := path.Ext(name)
		// The reviewed template also contains SQLite training fixtures and text
		// evidence. Its exact complete path/blob set is verified above; modified
		// sources retain the generic extension policy.
		safeExtension := verifiedTemplate || ext == ".json" || ext == ".sql" || ext == ".tugql" || ext == ".http" || ext == ".yaml" || ext == ".md" || ((ext == ".log" || ext == ".jsonl") && strings.HasPrefix(name, "fixtures/")) || (ext == ".sqlite" && strings.HasPrefix(name, "fixtures/")) || (path.Base(name) == ".vendored-from" && strings.HasPrefix(name, "data/"))
		if publicCloud {
			safeExtension = safeExtension || ext == ".db" || ext == ".sqlite" || ext == ".txt" || ext == ".log" || ext == ".jsonl"
		}
		if !allowed || !safeExtension {
			return nil, fmt.Errorf("clone %s: %w", name, ErrInvalidProjectSnapshot)
		}
		for _, part := range strings.Split(name, "/") {
			dataPath := strings.HasPrefix(name, "data/")
			allowedMetadata := (part == ".datatug-query-folder.json" && strings.HasPrefix(name, "queries/")) || part == ".ingitdb" || part == ".vendored-from" || (part == ".collection" && dataPath) || (strings.HasSuffix(part, ".recordset.json") && (strings.HasPrefix(name, "recordsets/") || dataPath))
			if (strings.HasPrefix(part, ".") && !allowedMetadata) || strings.Contains(part, "\\") {
				return nil, fmt.Errorf("clone %s: %w", name, ErrInvalidProjectSnapshot)
			}
		}
		content, err := s.ReadFile(ctx, name)
		if err != nil {
			return nil, err
		}
		if literalCloneCredential.Match(content) {
			return nil, fmt.Errorf("clone %s: %w", name, ErrInvalidProjectSnapshot)
		}
		if ext == ".yaml" {
			var value any
			decoder := yaml.NewDecoder(bytes.NewReader(content))
			if decoder.Decode(&value) != nil {
				return nil, ErrInvalidProjectSnapshot
			}
			var extra any
			if err := decoder.Decode(&extra); err != io.EOF {
				return nil, ErrInvalidProjectSnapshot
			}
			normalized, _ := json.Marshal(value)
			if json.Unmarshal(normalized, &value) != nil || containsCloneSecret(value) {
				return nil, ErrInvalidProjectSnapshot
			}
		}
		if ext == ".json" {
			var object any
			if json.Unmarshal(content, &object) != nil || containsCloneSecret(object) {
				return nil, fmt.Errorf("clone %s: %w", name, ErrInvalidProjectSnapshot)
			}
		}
		if ext == ".jsonl" {
			// Invalid and blank lines are useful parser diagnostics. Preserve
			// them verbatim; valid JSON values receive the same secret checks
			// as JSON documents. ReadFile already bounds the complete file.
			for _, line := range bytes.Split(content, []byte{'\n'}) {
				var value any
				if json.Unmarshal(line, &value) == nil && containsCloneSecret(value) {
					return nil, fmt.Errorf("clone %s: %w", name, ErrInvalidProjectSnapshot)
				}
			}
		}
		total += len(content) + len(name)
		if total > maxBytes {
			return nil, fmt.Errorf("clone %s: %w", name, ErrInvalidProjectSnapshot)
		}
		result[name] = content
	}
	var manifest struct{ ID, Title, Access string }
	if json.Unmarshal(result["datatug-project.json"], &manifest) != nil || manifest.ID == "" || manifest.Title == "" || manifest.Access == "" {
		return nil, ErrInvalidProjectSnapshot
	}
	previousUsesSize := len(result[cloneMeaningUsesFile])
	if err := s.rewriteCloneMeaningUses(result); err != nil {
		return nil, err
	}
	if total-previousUsesSize+len(result[cloneMeaningUsesFile]) > maxBytes {
		return nil, ErrInvalidProjectSnapshot
	}
	return result, nil
}

func containsCloneSecret(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "_", ""), "-", ""))
			if strings.Contains(normalized, "password") || strings.Contains(normalized, "secret") || strings.Contains(normalized, "token") || normalized == "apikey" || normalized == "authorization" || normalized == "connectionstring" || normalized == "privatekey" {
				if text, ok := item.(string); !ok || text != "" {
					return true
				}
			}
			if containsCloneSecret(item) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if containsCloneSecret(item) {
				return true
			}
		}
	case string:
		if literalCloneCredential.MatchString(v) || strings.Contains(v, "-----BEGIN ") || strings.Contains(v, "ghp_") || strings.Contains(v, "github_pat_") {
			return true
		}
	}
	return false
}

var literalCloneCredential = regexp.MustCompile(`(?im)(-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY|ghp_[a-zA-Z0-9]+|github_pat_[a-zA-Z0-9_]+|[a-z][a-z0-9+.-]*://[^/\s:@]+:[^/\s@]+@|authorization\s*:\s*(?:bearer|basic)\s+[^$\s{]+|(?:password|api[_-]?key|secret|token)\s*[:=]\s*["']?[^\s"'$}{,]+)`)
