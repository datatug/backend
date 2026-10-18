package githubstore4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"path"
	"regexp"
	"strings"
)

// CloneFiles exports only declarative project content from the pinned tree.
// Provider workflows, executables, credentials and arbitrary repository files
// never become part of the destination setup proof.
func (s *ProjectSnapshot) CloneFiles(ctx context.Context, tree string) (map[string][]byte, error) {
	if s == nil || tree == "" || !strings.EqualFold(s.tree, tree) {
		return nil, ErrInvalidProjectSnapshot
	}
	result := make(map[string][]byte)
	total := 0
	for name := range s.files {
		if len(name) > 1024 || strings.Count(name, "/") > 32 {
			return nil, ErrInvalidProjectSnapshot
		}
		allowed := name == "datatug-project.json" || name == "README.md"
		for _, root := range []string{"queries/", "environments/", "dbservers/", "boards/", "connections/", "data/", "dbmodels/", "entities/", "fixtures/", "policies/", "recordsets/", "datasources/", "checks/", "scenarios/"} {
			allowed = allowed || strings.HasPrefix(name, root)
		}
		ext := path.Ext(name)
		safeExtension := ext == ".json" || ext == ".sql" || ext == ".dtql" || ext == ".http" || ext == ".yaml" || ext == ".md" || (ext == ".sqlite" && strings.HasPrefix(name, "fixtures/")) || (path.Base(name) == ".vendored-from" && strings.HasPrefix(name, "data/"))
		if !allowed || !safeExtension {
			return nil, fmt.Errorf("clone %s: %w", name, ErrInvalidProjectSnapshot)
		}
		for _, part := range strings.Split(name, "/") {
			if (strings.HasPrefix(part, ".") && part != ".ingitdb" && part != ".vendored-from" && !(part == ".collection" && strings.HasPrefix(name, "data/")) && !(strings.HasSuffix(part, ".recordset.json") && (strings.HasPrefix(name, "recordsets/") || strings.HasPrefix(name, "data/")))) || strings.Contains(part, "\\") {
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
			if yaml.Unmarshal(content, &value) != nil {
				return nil, ErrInvalidProjectSnapshot
			}
			normalized, err := json.Marshal(value)
			if err != nil {
				return nil, ErrInvalidProjectSnapshot
			}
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
		total += len(content) + len(name)
		if total > 450*1024 {
			return nil, fmt.Errorf("clone %s: %w", name, ErrInvalidProjectSnapshot)
		}
		result[name] = content
	}
	if _, err := s.ProjectSummary(ctx); err != nil {
		return nil, err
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
		if strings.Contains(v, "-----BEGIN ") || strings.Contains(v, "ghp_") || strings.Contains(v, "github_pat_") {
			return true
		}
	}
	return false
}

var literalCloneCredential = regexp.MustCompile(`(?im)(-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY|ghp_[a-zA-Z0-9]+|github_pat_[a-zA-Z0-9_]+|[a-z][a-z0-9+.-]*://[^/\s:@]+:[^/\s@]+@|authorization\s*:\s*(?:bearer|basic)\s+[^$\s{]+|(?:password|api[_-]?key|secret|token)\s*[:=]\s*["']?[^\s"'$}{,]+)`)
