package api4datatug

import (
	"context"
	"encoding/json"
	"github.com/datatug/backend/githubstore4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"strings"
)

func (a quickSearchAuthority) admitGitHub(ctx context.Context, actor string, access qs.Access, d qs.Document) error {
	// Current visibility is proved independently before every operation. An
	// anonymous proof never falls back to a client public flag or cached hits.
	scope := access.Scope
	owner, name := access.GitHubOwner, access.GitHubName
	folder := scope.Project
	var read func(string) ([]byte, error)
	cache, _ := ctx.Value(quickSearchCacheKey{}).(*quickSearchRequestCache)
	if cache != nil {
		read = cache.readers[scope.Key()]
	}
	if read == nil {
		if access.Audience == "public" {
			repo, e := a.public.Resolve(ctx, owner, name, folder, scope.Branch)
			if e != nil || repo.RepositoryID != scope.RepositoryID {
				return qs.ErrDenied
			}
			read = func(file string) ([]byte, error) { return a.public.ReadFile(ctx, repo, scope.Branch, folder+"/"+file) }
		} else {
			selected, client, registered, e := authorizeRegisteredGitHubProject(ctx, a.github, actor, name, owner, folder)
			if e != nil || selected.ID != scope.RepositoryID {
				return qs.ErrDenied
			}
			snapshot, e := githubstore4datatug.OpenProjectSnapshot(ctx, client, folder, scope.Branch)
			if e != nil {
				return qs.ErrDenied
			}
			summary, e := snapshot.ProjectSummary(ctx)
			var manifest struct {
				ID string `json:"id"`
			}
			if e != nil || json.Unmarshal(summary, &manifest) != nil || manifest.ID != registered.SharedProjectID {
				return qs.ErrDenied
			}
			read = func(file string) ([]byte, error) { return snapshot.ReadFile(ctx, file) }
		}
		if cache != nil {
			sourceRead := read
			files := map[string][]byte{}
			fileErrors := map[string]error{}
			read = func(file string) ([]byte, error) {
				if body, ok := files[file]; ok {
					return body, nil
				}
				if e, ok := fileErrors[file]; ok {
					return nil, e
				}
				body, e := sourceRead(file)
				if e != nil {
					fileErrors[file] = e
					return nil, e
				}
				files[file] = body
				return body, nil
			}
			cache.readers[scope.Key()] = read
		}
	}

	r := d.Reference
	if d.Kind == "tag" {
		body, e := read("datatug-project.json")
		if e != nil {
			return qs.ErrDenied
		}
		var manifest map[string]any
		if json.Unmarshal(body, &manifest) != nil {
			return qs.ErrDenied
		}
		if currentTagExists(manifest["tags"], d.Name) && qs.EqualMetadata(d, qs.NamedDocument("tag", d.Name, d.Name, []string{d.Name}, qs.Reference{ObjectID: d.Name})) {
			return nil
		}
		return qs.ErrDenied
	}
	if d.Kind == "table" || d.Kind == "column" || d.Kind == "view" {
		return admitGitHubSchema(read, d)
	}

	var files []string
	simple := func(s string) bool { return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\") }
	if d.Kind == "query" {
		if !simple(r.ObjectID) {
			return qs.ErrDenied
		}
		prefix := "queries/"
		if r.Folder != "" && r.Folder != "~" {
			for _, segment := range strings.Split(r.Folder, "/") {
				if !simple(segment) {
					return qs.ErrDenied
				}
			}
			prefix += r.Folder + "/"
		}
		files = []string{prefix + r.ObjectID + ".query.json", prefix + r.ObjectID + ".sql.json"}
	} else {
		id := r.ObjectID
		if d.Kind == "table" || d.Kind == "column" || d.Kind == "view" {
			id = r.DBModelID
		}
		if id == "" {
			id = r.DBModelID
		}
		if !simple(id) {
			return qs.ErrDenied
		}
		switch d.Kind {
		case "dashboard":
			files = []string{"boards/" + id + ".board.json", "boards/" + id + "/board.json"}
		case "entity":
			files = []string{"entities/" + id + ".entity.json", "entities/" + id + "/entity.json"}
		case "environment":
			files = []string{"environments/" + id + ".env.json", "environments/" + id + "/" + id + ".env.json"}
		case "server":
			files = []string{"servers/" + id + ".server.json", "dbservers/" + id + ".dbserver.json"}
		case "check":
			files = []string{"checks/" + id + ".json"}
		case "table", "column", "view":
			files = []string{"dbmodels/" + id + ".dbmodel.json", "dbmodels/" + id + "/" + id + ".dbmodel.json"}
		default:
			return qs.ErrDenied
		}
	}
	for _, file := range files {
		body, e := read(file)
		if e != nil {
			continue
		}
		if githubstore4datatug.ValidateQuickSearchAsset(d.Kind, r.ObjectID, body) != nil {
			return qs.ErrDenied
		}
		ref := qs.Reference{ObjectID: r.ObjectID}
		id := r.ObjectID
		if d.Kind == "query" {
			ref.Folder = r.Folder
			if ref.Folder == "" {
				ref.Folder = "~"
			}
			if ref.Folder != "~" {
				id = ref.Folder + "/" + r.ObjectID
			}
		}
		if d.Kind == "environment" {
			ref.EnvironmentID = r.ObjectID
		}
		canonical, e := qs.NamedDocumentJSON(d.Kind, id, body, ref)
		if e == nil && qs.EqualMetadata(d, canonical) {
			return nil
		}
	}
	return qs.ErrDenied
}
func admitSchemaMetadata(model datatug.DbModel, d qs.Document) bool {
	r := d.Reference
	for _, schema := range model.Schemas {
		if schema == nil || schema.ID != r.Schema {
			continue
		}
		tables := schema.Tables
		if d.Kind == "view" {
			tables = schema.Views
		}
		for _, table := range tables {
			if table == nil || table.Name() != r.Table {
				continue
			}
			if d.Kind != "column" {
				return d.Name == table.Name()
			}
			for _, column := range table.Columns {
				if column != nil && column.Name == r.Column && d.Name == column.Name {
					return true
				}
			}
		}
	}
	return false
}

func currentTagExists(value any, name string) bool {
	switch tags := value.(type) {
	case []any:
		for _, tag := range tags {
			switch t := tag.(type) {
			case string:
				if t == name {
					return true
				}
			case map[string]any:
				if t["name"] == name || t["id"] == name {
					return true
				}
			}
		}
	case map[string]any:
		_, ok := tags[name]
		return ok
	}
	return false
}

func admitGitHubSchema(read func(string) ([]byte, error), d qs.Document) error {
	r := d.Reference
	for _, part := range []string{r.DBModelID, r.Schema, r.Table, r.Column} {
		if strings.ContainsAny(part, "/\\") || part == "." || part == ".." {
			return qs.ErrDenied
		}
	}
	if r.DBModelID == "" || r.Table == "" {
		return qs.ErrDenied
	}
	parentKind := d.Kind
	if d.Kind == "column" {
		prefix := r.DBModelID + "/" + r.Schema + "/"
		switch {
		case strings.HasPrefix(d.ID, prefix+"table/"):
			parentKind = "table"
		case strings.HasPrefix(d.ID, prefix+"view/"):
			parentKind = "view"
		default:
			return qs.ErrDenied
		}
	}
	category := "tables"
	if parentKind == "view" {
		category = "views"
	}
	file := "dbmodels/" + r.DBModelID + "/" + r.Schema + "/" + category + "/" + r.Table + "/" + r.Schema + "." + r.Table + ".columns.json"
	if body, e := read(file); e == nil {
		var raw map[string]any
		if json.Unmarshal(body, &raw) != nil {
			return qs.ErrDenied
		}
		columns, ok := raw["columns"].([]any)
		if !ok {
			return qs.ErrDenied
		}
		tags := qs.RawTags(raw["tags"])
		if d.Kind == "column" {
			found := false
			for _, item := range columns {
				column, ok := item.(map[string]any)
				if ok && column["name"] == r.Column {
					tags = qs.RawTags(column["tags"])
					found = true
					break
				}
			}
			if !found {
				return qs.ErrDenied
			}
		}
		canonical := qs.SchemaDocument(r.DBModelID, "", r.Schema, r.Table, r.Column, parentKind, tags)
		if qs.EqualMetadata(d, canonical) {
			return nil
		}
		return qs.ErrDenied
	}
	// The core's alternative flat/nested complete dbmodel layout is supported too.
	for _, file := range []string{"dbmodels/" + r.DBModelID + ".dbmodel.json", "dbmodels/" + r.DBModelID + "/" + r.DBModelID + ".dbmodel.json"} {
		body, e := read(file)
		if e != nil {
			continue
		}
		var model datatug.DbModel
		if json.Unmarshal(body, &model) != nil || !admitSchemaMetadata(model, d) {
			continue
		}
		canonical := qs.SchemaDocument(r.DBModelID, model.Title, r.Schema, r.Table, r.Column, parentKind, nil)
		if qs.EqualMetadata(d, canonical) {
			return nil
		}
	}
	return qs.ErrDenied
}
