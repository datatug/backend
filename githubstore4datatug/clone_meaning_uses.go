package githubstore4datatug

import (
	"bytes"
	"encoding/json"
	"io"
	"path"
	"regexp"
	"strings"

	"github.com/datatug/backend/githubauth4datatug"
)

const cloneMeaningUsesFile = "datatug-meaning-uses.json"
const maxCloneMeaningUses = 256 * 1024

var cloneMeaningID = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z][a-z0-9]*)*$`)
var cloneMeaningRepository = regexp.MustCompile(`^[a-z0-9_.-]+/[a-z0-9_.-]+$`)
var cloneMeaningURI = regexp.MustCompile(`^meaning://github\.com/([a-z0-9_.-]+/[a-z0-9_.-]+)/([a-z][a-z0-9-]*)\?ref=[a-f0-9]{40}$`)
var cloneMeaningHash = regexp.MustCompile(`^[a-f0-9]{64}$`)

type cloneMeaningUse struct {
	Query     string  `json:"query"`
	QueryHash string  `json:"queryHash"`
	Parameter *string `json:"parameter,omitempty"`
	Column    *struct {
		Recordset *int   `json:"recordset"`
		Name      string `json:"name"`
	} `json:"column,omitempty"`
	Meaning string `json:"meaning"`
}

// rewriteCloneMeaningUses runs only on the verified source export. The graph
// remains in its source repository; a bare adapter reference becomes an exact
// source dependency rather than silently changing meaning in the destination.
func (s *ProjectSnapshot) rewriteCloneMeaningUses(files map[string][]byte) error {
	body, exists := files[cloneMeaningUsesFile]
	if !exists {
		return nil
	}
	var document struct {
		Version  int               `json:"version"`
		Bindings []cloneMeaningUse `json:"bindings"`
	}
	if len(body) > maxCloneMeaningUses || !cloneMeaningJSON(body) {
		return ErrInvalidProjectSnapshot
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&document) != nil || document.Version != 1 || document.Bindings == nil || len(document.Bindings) > 1000 {
		return ErrInvalidProjectSnapshot
	}
	changed := false
	for i := range document.Bindings {
		binding := &document.Bindings[i]
		if !cloneMeaningHash.MatchString(binding.QueryHash) || !cloneMeaningTarget(files, *binding) {
			return ErrInvalidProjectSnapshot
		}
		if len(binding.Meaning) <= 80 && cloneMeaningID.MatchString(binding.Meaning) {
			client, ok := s.client.(interface {
				Scope() githubauth4datatug.RepositoryScope
			})
			if !ok || !validPublicCloneOID(s.Head) {
				return ErrInvalidProjectSnapshot
			}
			scope := client.Scope()
			repository := strings.ToLower(scope.Repository.Owner + "/" + scope.Repository.Name)
			if !validCloneMeaningRepository(repository) {
				return ErrInvalidProjectSnapshot
			}
			binding.Meaning = "meaning://github.com/" + repository + "/" + binding.Meaning + "?ref=" + strings.ToLower(s.Head)
			changed = true
		} else {
			match := cloneMeaningURI.FindStringSubmatch(binding.Meaning)
			if match == nil || !validCloneMeaningRepository(match[1]) || len(match[2]) > 80 || !cloneMeaningID.MatchString(match[2]) {
				return ErrInvalidProjectSnapshot
			}
		}
	}
	if changed {
		// All fields have JSON-native concrete types, so encoding cannot fail.
		encoded, _ := json.MarshalIndent(document, "", "  ")
		encoded = append(encoded, '\n')
		if len(encoded) > maxCloneMeaningUses {
			return ErrInvalidProjectSnapshot
		}
		files[cloneMeaningUsesFile] = encoded
	}
	return nil
}

func validCloneMeaningRepository(repository string) bool {
	if !cloneMeaningRepository.MatchString(repository) || len(repository) > 201 {
		return false
	}
	for _, part := range strings.Split(repository, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func cloneMeaningTarget(files map[string][]byte, binding cloneMeaningUse) bool {
	location := binding.Query
	if location == "" || len(location) > 1024 || strings.Count(location, "/") > 32 || path.Clean(location) != location || strings.HasPrefix(location, "/") || strings.Contains(location, "\\") || (binding.Parameter == nil) == (binding.Column == nil) {
		return false
	}
	for _, segment := range strings.Split(location, "/") {
		if strings.HasPrefix(segment, ".") {
			return false
		}
	}
	var query struct {
		Type       string `json:"type"`
		Parameters []struct {
			ID string `json:"id"`
		} `json:"parameters"`
		Recordsets []struct {
			Columns []struct {
				Name string `json:"name"`
			} `json:"columns"`
		} `json:"recordsets"`
	}
	prefix := "queries/" + location
	metadata, found := files[prefix+".query.json"]
	bodyPrefix := prefix + ".query."
	if !found {
		metadata, found = files[prefix+".sql.json"]
		bodyPrefix = prefix + "."
	}
	if !found || json.Unmarshal(metadata, &query) != nil {
		return false
	}
	if query.Type == "" && bodyPrefix == prefix+"." {
		query.Type = "SQL"
	}
	if query.Type != "SQL" && query.Type != "TugQL" && query.Type != "HTTP" {
		return false
	}
	bodyPath := bodyPrefix + strings.ToLower(query.Type)
	_, found = files[bodyPath]
	if query.Type == "TugQL" {
		if _, structured := files[bodyPath+".yaml"]; structured {
			if found {
				return false
			}
			found = true
		}
	}
	if !found {
		return false
	}
	matches := 0
	if binding.Parameter != nil {
		if *binding.Parameter == "" || len(*binding.Parameter) > 4096 {
			return false
		}
		for _, parameter := range query.Parameters {
			if parameter.ID == *binding.Parameter {
				matches++
			}
		}
	} else {
		column := binding.Column
		if column.Recordset == nil || *column.Recordset < 0 || *column.Recordset >= len(query.Recordsets) || column.Name == "" || len(column.Name) > 4096 {
			return false
		}
		for _, field := range query.Recordsets[*column.Recordset].Columns {
			if field.Name == column.Name {
				matches++
			}
		}
	}
	return matches == 1
}

// Reject duplicate members and aliases before the typed, closed-schema decode.
// The permitted keys are scoped further by DisallowUnknownFields above.
func cloneMeaningJSON(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	var value func(int) bool
	value = func(depth int) bool {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		delimiter, container := token.(json.Delim)
		if !container {
			return true
		}
		if depth > 8 {
			return false
		}
		if delimiter == '{' {
			seen := map[string]bool{}
			for decoder.More() {
				member, err := decoder.Token()
				if err != nil {
					return false
				}
				name := member.(string)
				switch name {
				case "version", "bindings", "query", "queryHash", "parameter", "column", "meaning", "recordset", "name":
				default:
					return false
				}
				if seen[name] || !value(depth+1) {
					return false
				}
				seen[name] = true
			}
		} else {
			for decoder.More() {
				if !value(depth + 1) {
					return false
				}
			}
		}
		_, err = decoder.Token()
		return err == nil
	}
	if !value(0) {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}
