package api4datatug

import (
	"context"
	"encoding/json"
	"github.com/datatug/backend/githubstore4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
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
		if !simple(id) {
			return qs.ErrDenied
		}
		switch d.Kind {
		case "dashboard":
			files = []string{"boards/" + id + ".board.json", "boards/" + id + "/board.json"}
		case "entity":
			files = []string{"entities/" + id + ".entity.json", "entities/" + id + "/entity.json", "entities/" + id + "/" + id + ".entity.json"}
		case "environment":
			files = []string{"environments/" + id + ".env.json", "environments/" + id + "/" + id + ".env.json"}
		case "server":
			files = []string{"servers/" + id + ".server.json", "dbservers/" + id + ".dbserver.json"}
		case "check":
			files = []string{"checks/" + id + ".json"}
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
	canonical, e := qs.SchemaDocumentFromSource(read, d)
	if e != nil || !qs.EqualMetadata(d, canonical) {
		return qs.ErrDenied
	}
	return nil
}
func schemaMetadataDocument(body []byte, d qs.Document, _ string) (qs.Document, error) {
	return qs.InlineSchemaDocument(body, d)
}
